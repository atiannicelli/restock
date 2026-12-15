package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/docks"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/stowplan"
)

// ---------- fakes ----------

type fakeAdapter struct {
	name     string
	external bool

	mu        sync.Mutex
	versions  map[string]*core.Version // by item id
	checkErr  error
	fetchErrs []error
	verifyErr error
	block     chan struct{}
	started   chan string
	checks    int
	fetches   int
	sawPart   bool
	removed   []string
}

func (a *fakeAdapter) Name() string { return a.name }

func (a *fakeAdapter) setVersion(item, id string, bytes int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.versions[item] = &core.Version{ID: id, Files: []core.RemoteFile{{Name: "data.bin", Bytes: bytes}}}
}

func (a *fakeAdapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.checks++
	if a.checkErr != nil {
		return nil, a.checkErr
	}
	v, ok := a.versions[req.Item.ID]
	if !ok {
		v = &core.Version{ID: "v1", Files: []core.RemoteFile{{Name: "data.bin", Bytes: -1}}}
	}
	c := *v
	return &c, nil
}

func (a *fakeAdapter) Fetch(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	a.mu.Lock()
	a.fetches++
	part := filepath.Join(staging, "data.bin.part")
	if _, err := os.Stat(part); err == nil {
		a.sawPart = true
	}
	var ferr error
	if len(a.fetchErrs) > 0 {
		ferr, a.fetchErrs = a.fetchErrs[0], a.fetchErrs[1:]
	}
	block, started := a.block, a.started
	a.mu.Unlock()
	if ferr != nil {
		return ferr
	}
	if !a.external {
		if err := os.WriteFile(part, []byte("partial"), 0o644); err != nil {
			return err
		}
	}
	p(10, 100, "Downloading")
	if started != nil {
		started <- req.Item.ID
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	p(100, 100, "Downloading")
	if a.external {
		return nil
	}
	_ = os.Remove(part)
	return os.WriteFile(filepath.Join(staging, "data.bin"), []byte(content(req.Item.ID, v.ID)), 0o644)
}

func content(item, version string) string { return "data for " + item + " at " + version }

func (a *fakeAdapter) Verify(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.verifyErr
}

func (a *fakeAdapter) Build(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	return nil
}

type extAdapter struct{ *fakeAdapter }

func (a extAdapter) RemoveVersion(ctx context.Context, env *core.Env, req core.Request, version string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.removed = append(a.removed, version)
	return nil
}

type fakeService struct {
	mu            sync.Mutex
	active        map[string]string // store id → version
	dirs          map[string]string // store id → served dir
	activations   []string
	deactivations int
	failHealth    string
	hold          string // HoldUpgrade's answer
	held          []string
}

func newService() *fakeService {
	return &fakeService{active: map[string]string{}, dirs: map[string]string{}}
}

func (s *fakeService) ID() string { return "fake" }

func (s *fakeService) Activate(ctx context.Context, sv core.Served) error {
	if sv.Dir != "" {
		if _, err := os.Stat(sv.Dir); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active[sv.Entry.ID] = deref(sv.Entry.Version)
	s.dirs[sv.Entry.ID] = sv.Dir
	s.activations = append(s.activations, deref(sv.Entry.Version))
	return nil
}

func (s *fakeService) Deactivate(ctx context.Context, sv core.Served) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.active, sv.Entry.ID)
	delete(s.dirs, sv.Entry.ID)
	s.deactivations++
	return nil
}

func (s *fakeService) Health(ctx context.Context, sv core.Served) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failHealth != "" && deref(sv.Entry.Version) == s.failHealth {
		return errors.New("search returned nothing")
	}
	return nil
}

func (s *fakeService) HoldUpgrade(sv core.Served, active, next string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = append(s.held, active+"→"+next)
	return s.hold
}

// counts returns how many times the service was activated and deactivated.
func (s *fakeService) counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.activations), s.deactivations
}

func (s *fakeService) get(storeID string) (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[storeID], s.dirs[storeID]
}

type fakeDocks struct {
	mu      sync.Mutex
	vols    []model.Dock
	roots   map[string]string
	offline map[string]bool
}

func (v *fakeDocks) List() []model.Dock {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]model.Dock(nil), v.vols...)
}

func (v *fakeDocks) Get(id string) (model.Dock, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, x := range v.vols {
		if x.ID == id {
			return x, true
		}
	}
	return model.Dock{}, false
}

func (v *fakeDocks) Root(id string) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	r, ok := v.roots[id]
	return r, ok && !v.offline[id]
}

type fakeAlerts struct {
	mu   sync.Mutex
	open map[string]string // code/stow → title
}

func (a *fakeAlerts) Raise(ctx context.Context, code, severity, title, message string, s model.Subject) *model.Alert {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open[code+"/"+s.StoreID] = title
	return &model.Alert{}
}

func (a *fakeAlerts) Resolve(ctx context.Context, code string, s model.Subject) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.open, code+"/"+s.StoreID)
}

func (a *fakeAlerts) isOpen(code, storeID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.open[code+"/"+storeID]
	return ok
}

type fakePre struct {
	mu    sync.Mutex
	short int64
	calls int
}

func (f *fakePre) Recheck(ctx context.Context, e *model.StoreEntry, req core.Request, v *core.Version, inflight int64) (stowplan.RecheckResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	var dl int64
	for _, x := range v.Files {
		if x.Bytes > 0 {
			dl += x.Bytes
		}
	}
	if f.short > 0 {
		return stowplan.RecheckResult{ShortBytes: f.short, DownloadBytes: dl,
			Reason: "needs " + stowplan.FormatBytes(f.short) + " more on Macintosh HD"}, nil
	}
	return stowplan.RecheckResult{OK: true, DownloadBytes: dl, NeedBytes: 2 * dl}, nil
}

// ---------- harness ----------

type harness struct {
	t        *testing.T
	ctx      context.Context
	db       *store.DB
	dir      string
	root     string
	root2    string
	vols     *fakeDocks
	ad       *fakeAdapter
	ext      extAdapter
	svc      *fakeService
	llm      *fakeService
	al       *fakeAlerts
	pre      *fakePre
	bus      *events.Bus
	cfg      Config
	p        *Pipeline
	mu       sync.Mutex
	online   bool
	settings model.Settings
	cancel   context.CancelFunc
	done     chan struct{}
}

func item(id, adapter, service, dir string, approx int64) manifest.Supply {
	return manifest.Supply{ID: id, Title: strings.ToUpper(id[:1]) + id[1:], Category: "reference",
		Source: manifest.Source{Adapter: adapter}, Variants: []manifest.Variant{{ID: "std", Title: "Standard", ApproxBytes: approx}},
		DefaultVariant: "std", Serve: manifest.Serve{Service: service}, Storage: manifest.Storage{Dir: dir},
		Licence:  manifest.Licence{SPDX: "CC-BY-SA-4.0", Name: "CC BY-SA 4.0"},
		Schedule: model.Schedule{Kind: scheduler.KindOnRelease, CheckEvery: "P1W"}}
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	dir := t.TempDir()
	h := &harness{t: t, ctx: context.Background(), db: db, dir: dir, root: filepath.Join(dir, "vol1", "Snug Harbor"),
		root2: filepath.Join(dir, "vol2", "Snug Harbor"), online: true, settings: model.DefaultSettings("")}
	for _, r := range []string{h.root, h.root2} {
		if err := os.MkdirAll(r, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.vols = &fakeDocks{roots: map[string]string{"vol1": h.root, "vol2": h.root2}, offline: map[string]bool{},
		vols: []model.Dock{
			{ID: "vol1", Name: "Macintosh HD", CapacityBytes: 1e12, FreeBytes: 5e11, ReserveBytes: 1e11},
			{ID: "vol2", Name: "Archive", CapacityBytes: 1e12, FreeBytes: 5e11, ReserveBytes: 1e11},
		}}
	h.ad = &fakeAdapter{name: "fake", versions: map[string]*core.Version{}}
	h.ext = extAdapter{&fakeAdapter{name: "ext", external: true, versions: map[string]*core.Version{}}}
	reg := core.NewRegistry()
	reg.AddAdapter(h.ad)
	reg.AddAdapter(h.ext)
	h.svc, h.llm = newService(), newService()
	h.al = &fakeAlerts{open: map[string]string{}}
	h.pre = &fakePre{}
	h.bus = events.NewBus()
	snap := manifest.NewSnapshot(manifest.File{Version: "2026.03.1", Supplies: []manifest.Supply{
		item("wiki", "fake", "kiwix", "zim", 1000),
		item("small1", "fake", "kiwix", "zim", 1000),
		item("small2", "fake", "kiwix", "zim", 1000),
		item("small3", "fake", "kiwix", "zim", 1000),
		item("big1", "fake", "kiwix", "zim", 5e9),
		item("big2", "fake", "kiwix", "zim", 5e9),
		item("llm", "ext", "ollama", "models", 4e9),
	}}, nil, "bundled")
	h.cfg = Config{DB: db, Manifest: func() *manifest.Snapshot { return snap }, Registry: reg,
		Services: core.ServiceSet{"kiwix": h.svc, "ollama": h.llm}, Docks: h.vols, Prechecker: h.pre, Alerts: h.al, Bus: h.bus,
		Settings: func() model.Settings { h.mu.Lock(); defer h.mu.Unlock(); return h.settings },
		Online:   func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.online },
		LogDir:   filepath.Join(dir, "logs"), Location: time.UTC, RetryDelay: time.Millisecond, HealthTimeout: 2 * time.Second,
		Every: 20 * time.Millisecond}
	h.p = New(h.cfg)
	t.Cleanup(h.stop)
	return h
}

func (h *harness) start() {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan struct{})
	go func(p *Pipeline, done chan struct{}) {
		p.Run(ctx)
		close(done)
	}(h.p, h.done)
}

func (h *harness) stop() {
	if h.cancel == nil {
		return
	}
	h.cancel()
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		h.t.Fatal("pipeline didn't stop")
	}
	h.cancel = nil
}

func (h *harness) restart() {
	h.stop()
	h.p = New(h.cfg)
	h.start()
}

func (h *harness) addEntry(supplyID, vol string) string {
	h.t.Helper()
	it, _ := h.cfg.Manifest().Supply(supplyID)
	e := &model.StoreEntry{ID: ids.New(ids.Stores), SupplyID: supplyID, Title: it.Title, Category: it.Category, Variant: "std",
		DockID: vol, State: model.StorePending, Freshness: scheduler.Unknown, AddedAt: time.Now().UTC()}
	e.Schedule = scheduler.Effective(e, it, h.settings)
	if err := h.db.Put(h.ctx, store.KindStore, e.ID, e); err != nil {
		h.t.Fatal(err)
	}
	return e.ID
}

func (h *harness) entry(id string) *model.StoreEntry {
	h.t.Helper()
	var e model.StoreEntry
	if err := h.db.Get(h.ctx, store.KindStore, id, &e); err != nil {
		h.t.Fatalf("entry %s: %v", id, err)
	}
	return &e
}

func (h *harness) wait(jobID string) model.Job {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var j model.Job
		if err := h.db.Get(h.ctx, store.KindJob, jobID, &j); err != nil {
			h.t.Fatal(err)
		}
		if j.State != model.JobQueued && j.State != model.JobRunning {
			// finish saves the job before it settles the entry; wait for the queue to let go of it too.
			for time.Now().Before(deadline) && h.inQueue(jobID) {
				time.Sleep(5 * time.Millisecond)
			}
			h.waitSettled(j.StoreID, jobID)
			return j
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("job %s still %s (waiting %v)", jobID, j.State, deref(j.WaitingReason))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *harness) inQueue(jobID string) bool {
	q := h.p.Queue()
	for _, j := range append(q.Running, q.Queued...) {
		if j.ID == jobID {
			return true
		}
	}
	return false
}

// waitSettled waits until the entry no longer points at the job (or is gone).
func (h *harness) waitSettled(storeID, jobID string) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var e model.StoreEntry
		err := h.db.Get(h.ctx, store.KindStore, storeID, &e)
		if err != nil || e.CurrentJobID == nil || *e.CurrentJobID != jobID {
			// Give finish a moment to publish and kick after settling.
			time.Sleep(10 * time.Millisecond)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *harness) waitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *harness) resupply(id string, force bool) model.Job {
	h.t.Helper()
	j, err := h.p.Resupply(h.ctx, id, force)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.wait(j.ID)
}

// stowed adds an entry for item and stows version v1.
func (h *harness) stowed(supplyID string) string {
	h.t.Helper()
	id := h.addEntry(supplyID, "vol1")
	if j := h.resupply(id, false); j.State != model.JobSucceeded {
		h.t.Fatalf("first stow %s: %+v", j.State, j.Error)
	}
	return id
}

func (h *harness) inventory(root string) *docks.Inventory {
	h.t.Helper()
	m, err := docks.ReadInventory(root)
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

func (h *harness) logbook(storeID, jobID string) model.LogbookEvent {
	h.t.Helper()
	var ev model.LogbookEvent
	if err := h.db.Get(h.ctx, store.KindLogbook, storeID+"/"+jobID, &ev); err != nil {
		h.t.Fatalf("logbook %s/%s: %v", storeID, jobID, err)
	}
	return ev
}

func assertExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Stat(path)
	if got := err == nil; got != want {
		t.Errorf("%s exists = %v, want %v", path, got, want)
	}
}

func problemOf(t *testing.T, err error) *problem.Error {
	t.Helper()
	var pe *problem.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error %v is not a problem", err)
	}
	return pe
}

func phaseStates(j model.Job) string {
	var s []string
	for _, ph := range j.Phases {
		s = append(s, ph.Phase+"="+ph.State)
	}
	return strings.Join(s, " ")
}

// ---------- tests ----------

func TestStowThenResupply(t *testing.T) {
	h := newHarness(t)
	h.start()
	contract := apitest.Admin(t)
	evs, _, _, cancel := h.bus.Subscribe(nil, 0)
	defer cancel()

	id := h.addEntry("wiki", "vol1")
	h.ad.setVersion("wiki", "2026-01", int64(len(content("wiki", "2026-01"))))
	j := h.resupply(id, false)
	if j.State != model.JobSucceeded || j.Kind != model.JobStow || j.Attempt != 1 {
		t.Fatalf("first stow: %s %s attempt %d: %+v", j.Kind, j.State, j.Attempt, j.Error)
	}
	if got := phaseStates(j); strings.Contains(got, "pending") || strings.Contains(got, "running") {
		t.Errorf("phases after success: %s", got)
	}
	if j.Progress.Fraction == nil || *j.Progress.Fraction != 1 || deref(j.ToVersion) != "2026-01" || j.FromVersion != nil {
		t.Errorf("job: fraction %v to %v from %v", j.Progress.Fraction, deref(j.ToVersion), j.FromVersion)
	}
	if err := contract.ValidateValue("Job", j); err != nil {
		t.Error(err)
	}
	e := h.entry(id)
	wantPath := filepath.Join("zim", id, "2026-01")
	if e.State != model.StoreReady || deref(e.Version) != "2026-01" || e.Internal.Path != wantPath || !e.Served ||
		e.CurrentJobID != nil || e.LastResuppliedAt == nil || e.NextCheckAt == nil || deref(e.LastResult) != "succeeded" {
		t.Fatalf("entry after stow: %+v", e)
	}
	if e.Bytes == nil || *e.Bytes != int64(len(content("wiki", "2026-01"))) || e.Internal.ContentHash == "" ||
		e.Internal.ManifestVersion != "2026.03.1" || len(e.Internal.Files) != 1 || e.Internal.Files[0] != "data.bin" {
		t.Errorf("entry internals: bytes %v %+v", e.Bytes, e.Internal)
	}
	b, err := os.ReadFile(filepath.Join(h.root, wantPath, "data.bin"))
	if err != nil || string(b) != content("wiki", "2026-01") {
		t.Fatalf("stowed file: %q %v", b, err)
	}
	assertExists(t, filepath.Join(h.root, "staging", j.ID), false)
	assertExists(t, filepath.Join(h.root, "staging", j.ID+".work"), false)
	me, ok := h.inventory(h.root).Entries[id]
	if !ok || me.Version != "2026-01" || me.Path != wantPath || len(me.Files) != 1 || len(me.Files[0].SHA256) != 64 ||
		me.Licence.SPDX != "CC-BY-SA-4.0" {
		t.Errorf("inventory entry: %+v", me)
	}
	if v, dir := h.svc.get(id); v != "2026-01" || dir != filepath.Join(h.root, wantPath) {
		t.Errorf("service serves %q from %q", v, dir)
	}
	if ev := h.logbook(id, j.ID); ev.Result != model.JobSucceeded || !ev.Changed || deref(ev.ToVersion) != "2026-01" {
		t.Errorf("logbook: %+v", ev)
	}
	if b, err := os.ReadFile(h.p.JobLogPath(j.ID)); err != nil || !strings.Contains(string(b), "Activated version 2026-01") {
		t.Errorf("job log: %v\n%s", err, b)
	}

	// A new release replaces the old copy, which is deleted once the new one is healthy.
	h.ad.setVersion("wiki", "2026-02", -1)
	j = h.resupply(id, false)
	if j.State != model.JobSucceeded || j.Kind != model.JobResupply || deref(j.FromVersion) != "2026-01" || deref(j.ToVersion) != "2026-02" {
		t.Fatalf("resupply: %s %s %v→%v %+v", j.Kind, j.State, deref(j.FromVersion), deref(j.ToVersion), j.Error)
	}
	e = h.entry(id)
	newPath := filepath.Join("zim", id, "2026-02")
	if deref(e.Version) != "2026-02" || e.Internal.Path != newPath || e.Internal.PreviousPath != "" || e.State != model.StoreReady {
		t.Fatalf("entry after resupply: %+v %+v", e, e.Internal)
	}
	assertExists(t, filepath.Join(h.root, newPath, "data.bin"), true)
	assertExists(t, filepath.Join(h.root, wantPath), false)
	if me := h.inventory(h.root).Entries[id]; me.Version != "2026-02" || me.Path != newPath {
		t.Errorf("inventory after resupply: %+v", me)
	}
	if v, _ := h.svc.get(id); v != "2026-02" {
		t.Errorf("service serves %q", v)
	}

	// Every event the pipeline published matches the contract.
	seen := map[string]bool{}
	for done := false; !done; {
		select {
		case ev := <-evs:
			seen[ev.Type] = true
			if err := contract.ValidateValue("Event", ev); err != nil {
				t.Errorf("%s event: %v", ev.Type, err)
			}
		default:
			done = true
		}
	}
	for _, typ := range []string{events.JobState, events.JobProgress, events.StoreUpdated, events.QueueState} {
		if !seen[typ] {
			t.Errorf("no %s event", typ)
		}
	}
}

func TestUpToDateAndForce(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	id := h.stowed("wiki")

	j := h.resupply(id, false)
	if j.State != model.JobSucceeded || deref(j.ResultMessage) != "Already up to date" {
		t.Fatalf("up to date: %s %q", j.State, deref(j.ResultMessage))
	}
	if j.Phases[0].State != "done" || j.Phases[2].State != "skipped" {
		t.Errorf("phases: %s", phaseStates(j))
	}
	if h.ad.fetches != 1 {
		t.Errorf("fetches = %d, want 1", h.ad.fetches)
	}
	if ev := h.logbook(id, j.ID); ev.Changed || ev.Result != model.JobSucceeded {
		t.Errorf("logbook: %+v", ev)
	}

	// Forcing downloads the same version again into a fresh folder and retires the old one.
	j = h.resupply(id, true)
	if j.State != model.JobSucceeded || h.ad.fetches != 2 {
		t.Fatalf("forced: %s fetches %d %+v", j.State, h.ad.fetches, j.Error)
	}
	e := h.entry(id)
	if e.Internal.Path != filepath.Join("zim", id, "v1-2") {
		t.Errorf("forced path = %s", e.Internal.Path)
	}
	assertExists(t, filepath.Join(h.root, "zim", id, "v1"), false)
	assertExists(t, filepath.Join(h.root, e.Internal.Path, "data.bin"), true)
}

func TestContentHashUpToDate(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.mu.Lock()
	h.ad.versions["wiki"] = &core.Version{ID: "2026-01-01", ContentHash: "abc"}
	h.ad.mu.Unlock()
	id := h.stowed("wiki")
	// A new ID with the same content hash (an interval download that didn't change) is up to date.
	h.ad.mu.Lock()
	h.ad.versions["wiki"] = &core.Version{ID: "2026-01-08", ContentHash: "abc"}
	h.ad.mu.Unlock()
	if j := h.resupply(id, false); j.State != model.JobSucceeded || deref(j.ResultMessage) != "Already up to date" {
		t.Fatalf("same content: %s %q", j.State, deref(j.ResultMessage))
	}
	if e := h.entry(id); deref(e.Version) != "2026-01-01" || e.Internal.SourceVersion != "2026-01-08" {
		t.Errorf("entry: version %s source %s", deref(e.Version), e.Internal.SourceVersion)
	}
	// Without a hash from the source, an unchanged download is detected after it is sealed.
	h.ad.mu.Lock()
	h.ad.versions["wiki"] = &core.Version{ID: "2026-01-15"}
	h.ad.mu.Unlock()
	j := h.resupply(id, false)
	if j.State != model.JobSucceeded || deref(j.ResultMessage) == "Already up to date" {
		t.Fatalf("new content: %s %q", j.State, deref(j.ResultMessage))
	}
}

func TestChecksumFailureKeepsOldVersion(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	id := h.stowed("wiki")
	oldDir := filepath.Join(h.root, h.entry(id).Internal.Path)

	h.ad.setVersion("wiki", "v2", -1)
	h.ad.mu.Lock()
	h.ad.verifyErr = fmt.Errorf("%w: data.bin", core.ErrChecksum)
	h.ad.mu.Unlock()
	j := h.resupply(id, false)
	if j.State != model.JobFailed || j.Error == nil || j.Error.Code != "source_unreachable" {
		t.Fatalf("checksum failure: %s %+v", j.State, j.Error)
	}
	e := h.entry(id)
	if deref(e.Version) != "v1" || e.State != model.StoreReady || deref(e.LastResult) != "failed" || e.LastError == nil || !e.Served {
		t.Fatalf("entry: %+v", e)
	}
	assertExists(t, filepath.Join(oldDir, "data.bin"), true)
	assertExists(t, filepath.Join(h.root, "staging", j.ID), false)
	assertExists(t, filepath.Join(h.root, "zim", id, "v2"), false)
	if v, _ := h.svc.get(id); v != "v1" {
		t.Errorf("service serves %q", v)
	}
	if !h.al.isOpen(alerts.ResupplyFailed, id) {
		t.Error("no resupply_failed alert")
	}

	h.ad.mu.Lock()
	h.ad.verifyErr = nil
	h.ad.mu.Unlock()
	if j := h.resupply(id, false); j.State != model.JobSucceeded {
		t.Fatalf("retry: %s %+v", j.State, j.Error)
	}
	if h.al.isOpen(alerts.ResupplyFailed, id) {
		t.Error("resupply_failed not resolved after a success")
	}
}

func TestHealthFailureRollsBack(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	id := h.stowed("wiki")
	old := h.entry(id)

	h.ad.setVersion("wiki", "v2", -1)
	h.svc.mu.Lock()
	h.svc.failHealth = "v2"
	h.svc.mu.Unlock()
	j := h.resupply(id, false)
	if j.State != model.JobFailed || j.Error == nil || !strings.Contains(j.Error.Detail, "health check") {
		t.Fatalf("health failure: %s %+v", j.State, j.Error)
	}
	e := h.entry(id)
	if deref(e.Version) != "v1" || e.Internal.Path != old.Internal.Path || e.Internal.PreviousPath != "" ||
		e.Internal.ContentHash != old.Internal.ContentHash || *e.Bytes != *old.Bytes {
		t.Fatalf("entry not rolled back: %+v %+v", e, e.Internal)
	}
	assertExists(t, filepath.Join(h.root, old.Internal.Path, "data.bin"), true)
	assertExists(t, filepath.Join(h.root, "zim", id, "v2"), false)
	if me := h.inventory(h.root).Entries[id]; me.Version != "v1" || me.Path != old.Internal.Path {
		t.Errorf("inventory not rolled back: %+v", me)
	}
	h.svc.mu.Lock()
	acts := strings.Join(h.svc.activations, ",")
	h.svc.mu.Unlock()
	if acts != "v1,v2,v1" {
		t.Errorf("activations = %s, want v1,v2,v1", acts)
	}
	if ev := h.logbook(id, j.ID); ev.Changed || ev.Result != model.JobFailed {
		t.Errorf("logbook: %+v", ev)
	}
}

func TestUpgradeGateHoldsNewVersion(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	id := h.stowed("wiki")
	old := h.entry(id)

	h.ad.setVersion("wiki", "v2", -1)
	h.svc.mu.Lock()
	h.svc.hold = "Waiting for the admin to approve v2."
	h.svc.mu.Unlock()
	j := h.resupply(id, false)
	if j.State != model.JobSkipped || !strings.Contains(deref(j.ResultMessage), "approve v2") {
		t.Fatalf("held resupply: %s %v %+v", j.State, deref(j.ResultMessage), j.Error)
	}
	e := h.entry(id)
	if deref(e.Version) != "v1" || e.Internal.Path != old.Internal.Path || e.State != model.StoreReady || e.CurrentJobID != nil {
		t.Fatalf("entry after held resupply: %+v", e)
	}
	assertExists(t, filepath.Join(h.root, "zim", id, "v2"), false)

	h.svc.mu.Lock()
	h.svc.hold = ""
	h.svc.mu.Unlock()
	if j = h.resupply(id, false); j.State != model.JobSucceeded || deref(h.entry(id).Version) != "v2" {
		t.Fatalf("approved resupply: %s %+v", j.State, j.Error)
	}
	h.svc.mu.Lock()
	held := strings.Join(h.svc.held, ",")
	h.svc.mu.Unlock()
	if held != "v1→v2,v1→v2" {
		t.Errorf("gate asked %q", held)
	}
}

func TestFirstStowHealthFailureDeactivates(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	h.svc.failHealth = "v1"
	id := h.addEntry("wiki", "vol1")
	j := h.resupply(id, false)
	if j.State != model.JobFailed {
		t.Fatalf("state %s", j.State)
	}
	e := h.entry(id)
	if e.Version != nil || e.State != model.StoreFailed || e.Internal.Path != "" || e.Served {
		t.Fatalf("entry: %+v", e)
	}
	if _, ok := h.inventory(h.root).Entries[id]; ok {
		t.Error("inventory still lists the failed first stow")
	}
	assertExists(t, filepath.Join(h.root, "zim", id, "v1"), false)
	if v, _ := h.svc.get(id); v != "" {
		t.Errorf("service still serves %q", v)
	}
}

func TestCancelMidDownload(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	id := h.stowed("wiki")

	h.ad.setVersion("wiki", "v2", -1)
	h.ad.mu.Lock()
	h.ad.block, h.ad.started = make(chan struct{}), make(chan string, 1)
	h.ad.mu.Unlock()
	job, err := h.p.Resupply(h.ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	<-h.ad.started
	if e := h.entry(id); e.State != model.StoreUpdating || deref(e.CurrentJobID) != job.ID {
		t.Errorf("entry while running: %s %v", e.State, deref(e.CurrentJobID))
	}
	assertExists(t, filepath.Join(h.root, "staging", job.ID, "data.bin.part"), true)
	if _, err := h.p.CancelJob(h.ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	j := h.wait(job.ID)
	if j.State != model.JobCancelled {
		t.Fatalf("state %s %+v", j.State, j.Error)
	}
	assertExists(t, filepath.Join(h.root, "staging", job.ID), false)
	e := h.entry(id)
	if deref(e.Version) != "v1" || e.State != model.StoreReady || e.CurrentJobID != nil {
		t.Errorf("entry after cancel: %+v", e)
	}
	assertExists(t, filepath.Join(h.root, e.Internal.Path, "data.bin"), true)
	if _, err := h.p.CancelJob(h.ctx, job.ID); problemOf(t, err).Code != "job_finished" {
		t.Errorf("second cancel: %v", err)
	}
	if ev := h.logbook(id, job.ID); ev.Result != model.JobCancelled {
		t.Errorf("logbook: %+v", ev)
	}
}

func TestResumeAfterRestart(t *testing.T) {
	h := newHarness(t)
	orphan := filepath.Join(h.root, "staging", "job_orphan")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	h.ad.mu.Lock()
	h.ad.block, h.ad.started = make(chan struct{}), make(chan string, 1)
	h.ad.mu.Unlock()
	id := h.addEntry("wiki", "vol1")
	job, err := h.p.Resupply(h.ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	<-h.ad.started
	assertExists(t, orphan, false)

	// The daemon stops mid-download: the job stays running in the store with its staging folder.
	h.stop()
	var d model.Job
	if err := h.db.Get(h.ctx, store.KindJob, job.ID, &d); err != nil || d.State != model.JobRunning {
		t.Fatalf("stored job after shutdown: %s %v", d.State, err)
	}
	assertExists(t, filepath.Join(h.root, "staging", job.ID, "data.bin.part"), true)

	h.ad.mu.Lock()
	h.ad.block, h.ad.started = nil, nil
	h.ad.mu.Unlock()
	h.p = New(h.cfg)
	h.start()
	j := h.wait(job.ID)
	if j.State != model.JobSucceeded {
		t.Fatalf("resumed job: %s %+v", j.State, j.Error)
	}
	h.ad.mu.Lock()
	checks, fetches, sawPart := h.ad.checks, h.ad.fetches, h.ad.sawPart
	h.ad.mu.Unlock()
	if checks != 1 || fetches != 2 || !sawPart {
		t.Errorf("checks %d fetches %d sawPart %v; want 1, 2, true", checks, fetches, sawPart)
	}
	if e := h.entry(id); deref(e.Version) != "v1" || e.State != model.StoreReady {
		t.Errorf("entry: %+v", e)
	}
}

func TestQueueLimitsAndPriority(t *testing.T) {
	h := newHarness(t)
	h.settings.Downloads.MaxSmallDownloads = 2
	contract := apitest.Admin(t)
	if _, err := h.p.Pause(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.start()
	for _, it := range []string{"big1", "big2"} {
		h.ad.setVersion(it, "v1", 5e9)
	}
	block := make(chan struct{})
	h.ad.mu.Lock()
	h.ad.block = block
	h.ad.mu.Unlock()

	ids := map[string]string{}
	var jobs []string
	for _, it := range []string{"big1", "big2", "small1", "small2"} {
		ids[it] = h.addEntry(it, "vol1")
		j, err := h.p.EnqueueScheduled(h.ctx, ids[it], model.TriggerSchedule)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, j.ID)
	}
	ids["small3"] = h.addEntry("small3", "vol1")
	manual, err := h.p.Resupply(h.ctx, ids["small3"], false)
	if err != nil {
		t.Fatal(err)
	}
	jobs = append(jobs, manual.ID)

	q := h.p.Queue()
	if !q.Paused || len(q.Queued) != 5 || len(q.Running) != 0 || q.Queued[0].ID != manual.ID {
		t.Fatalf("paused queue: paused %v queued %d running %d first %s", q.Paused, len(q.Queued), len(q.Running), q.Queued[0].SupplyID)
	}
	h.waitFor("waiting reason queue_paused", func() bool {
		return deref(h.entry(ids["big1"]).WaitingReason) == WaitQueuePaused
	})

	if _, err := h.p.Resume(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.waitFor("three running jobs", func() bool { return len(h.p.Queue().Running) == 3 })
	time.Sleep(100 * time.Millisecond)
	q = h.p.Queue()
	if err := contract.ValidateValue("Queue", q); err != nil {
		t.Error(err)
	}
	running := map[string]bool{}
	for _, j := range q.Running {
		running[j.SupplyID] = true
	}
	if len(q.Running) != 3 || !running["small3"] || !running["big1"] || running["big2"] {
		t.Fatalf("running = %v, want small3, big1 and one other small", running)
	}
	h.waitFor("big2 waiting on concurrency", func() bool {
		return deref(h.entry(ids["big2"]).WaitingReason) == WaitConcurrency
	})
	close(block)
	for _, id := range jobs {
		if j := h.wait(id); j.State != model.JobSucceeded {
			t.Errorf("%s: %s %+v", j.SupplyID, j.State, j.Error)
		}
	}
	if e := h.entry(ids["big2"]); e.WaitingReason != nil {
		t.Errorf("big2 still waiting: %v", deref(e.WaitingReason))
	}
}

func TestWaitsWhileOffline(t *testing.T) {
	h := newHarness(t)
	h.online = false
	h.start()
	id := h.addEntry("wiki", "vol1")
	job, err := h.p.Resupply(h.ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor("waiting offline", func() bool {
		q := h.p.Queue()
		return len(q.Queued) == 1 && deref(q.Queued[0].WaitingReason) == WaitOffline
	})
	h.mu.Lock()
	h.online = true
	h.mu.Unlock()
	if j := h.wait(job.ID); j.State != model.JobSucceeded || j.WaitingReason != nil {
		t.Fatalf("after reconnect: %s %v", j.State, deref(j.WaitingReason))
	}
}

func TestDownloadRetries(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.fetchErrs = []error{errors.New("connection reset by peer"), errors.New("timeout")}
	id := h.addEntry("wiki", "vol1")
	j := h.resupply(id, false)
	if j.State != model.JobSucceeded || j.Attempt != 3 {
		t.Fatalf("state %s attempt %d %+v", j.State, j.Attempt, j.Error)
	}

	// A permanent error isn't retried.
	h.ad.setVersion("wiki", "v2", -1)
	h.ad.fetchErrs = []error{fmt.Errorf("%w: gone", core.ErrNotFound)}
	j = h.resupply(id, false)
	if j.State != model.JobFailed || j.Attempt != 1 || j.Error.Code != "source_unreachable" {
		t.Fatalf("permanent: %s attempt %d %+v", j.State, j.Attempt, j.Error)
	}
}

func TestSkippedForSpace(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	id := h.stowed("wiki")

	h.ad.setVersion("wiki", "v2", 3e9)
	h.pre.short = 2e9
	j := h.resupply(id, false)
	if j.State != model.JobSkipped || !strings.HasPrefix(deref(j.ResultMessage), "Skipped: needs 2") {
		t.Fatalf("skip: %s %q", j.State, deref(j.ResultMessage))
	}
	if h.ad.fetches != 1 {
		t.Errorf("fetched %d times", h.ad.fetches)
	}
	if !h.al.isOpen(alerts.ResupplySkippedSpace, id) {
		t.Error("no resupply_skipped_space alert")
	}
	e := h.entry(id)
	if deref(e.Version) != "v1" || e.State != model.StoreReady || deref(e.LastResult) != "skipped" {
		t.Errorf("entry: %+v", e)
	}
	if ev := h.logbook(id, j.ID); ev.Result != model.JobSkipped {
		t.Errorf("logbook %+v", ev)
	}

	h.pre.mu.Lock()
	h.pre.short = 0
	h.pre.mu.Unlock()
	h.ad.setVersion("wiki", "v2", -1)
	if j := h.resupply(id, false); j.State != model.JobSucceeded {
		t.Fatalf("after freeing space: %s %+v", j.State, j.Error)
	}
	if h.al.isOpen(alerts.ResupplySkippedSpace, id) {
		t.Error("resupply_skipped_space not resolved")
	}
}

func TestExternalStore(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ext.setVersion("llm", "sha-1", 4e9)
	id := h.addEntry("llm", "vol1")
	if j := h.resupply(id, false); j.State != model.JobSucceeded {
		t.Fatalf("pull: %s %+v", j.State, j.Error)
	}
	e := h.entry(id)
	if deref(e.Version) != "sha-1" || e.Internal.Path != "" || e.Bytes == nil || *e.Bytes != 4e9 {
		t.Fatalf("entry: %+v %+v", e, e.Internal)
	}
	if me := h.inventory(h.root).Entries[id]; me.Path != "models" || me.Version != "sha-1" {
		t.Errorf("inventory: %+v", me)
	}
	if v, dir := h.llm.get(id); v != "sha-1" || dir != "" {
		t.Errorf("ollama serves %q from %q", v, dir)
	}

	h.ext.setVersion("llm", "sha-2", 4e9)
	if j := h.resupply(id, false); j.State != model.JobSucceeded {
		t.Fatalf("update: %s %+v", j.State, j.Error)
	}
	h.ext.mu.Lock()
	removed := strings.Join(h.ext.removed, ",")
	h.ext.mu.Unlock()
	if removed != "sha-1" {
		t.Errorf("removed = %q, want sha-1", removed)
	}

	j, err := h.p.Remove(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if j := h.wait(j.ID); j.State != model.JobSucceeded {
		t.Fatalf("remove: %s %+v", j.State, j.Error)
	}
	h.ext.mu.Lock()
	removed = strings.Join(h.ext.removed, ",")
	h.ext.mu.Unlock()
	if removed != "sha-1,sha-2" {
		t.Errorf("removed = %q", removed)
	}
	if v, _ := h.llm.get(id); v != "" {
		t.Errorf("still served: %q", v)
	}
}

func TestStowsSmallSourceCode(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/src/1.2.3.tar.gz":
			fmt.Fprint(w, "source for 1.2.3")
		case "/huge/1.2.3.tar.gz":
			w.Header().Set("Content-Length", fmt.Sprint(manifest.MaxStowedSourceBytes+1))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gpl := func(id, path string, approx int64) manifest.Supply {
		it := item(id, "fake", "kiwix", "runtimes", 1000)
		it.Licence = manifest.Licence{SPDX: "GPL-3.0-or-later", Name: "GPL 3.0"}
		it.SourceCode = &manifest.SourceCode{URL: srv.URL + path + "/{version}.tar.gz", ApproxBytes: approx}
		return it
	}
	snap := manifest.NewSnapshot(manifest.File{Version: "2026.03.1", Supplies: []manifest.Supply{
		gpl("gpl", "/src", 100), gpl("gone", "/missing", 100), gpl("huge", "/huge", 100), gpl("linked", "/src", 60e6),
	}}, nil, "bundled")
	h.cfg.Manifest = func() *manifest.Snapshot { return snap }
	h.cfg.Env = func() *core.Env { return &core.Env{HTTP: srv.Client()} }
	h.p = New(h.cfg)
	h.start()

	stores := func(supplyID string) *model.StoreEntry {
		t.Helper()
		h.ad.setVersion(supplyID, "1.2.3", int64(len(content(supplyID, "1.2.3"))))
		id := h.addEntry(supplyID, "vol1")
		if j := h.resupply(id, false); j.State != model.JobSucceeded {
			t.Fatalf("%s: %s %+v", supplyID, j.State, j.Error)
		}
		return h.entry(id)
	}

	e := stores("gpl")
	name := "source/gpl-1.2.3-source.tar.gz"
	if strings.Join(e.Internal.Files, ",") != "data.bin,"+name {
		t.Fatalf("files = %v", e.Internal.Files)
	}
	if b, err := os.ReadFile(filepath.Join(h.root, e.Internal.Path, filepath.FromSlash(name))); err != nil ||
		string(b) != "source for 1.2.3" {
		t.Fatalf("source archive: %q %v", b, err)
	}
	if want := int64(len(content("gpl", "1.2.3")) + len("source for 1.2.3")); e.Bytes == nil || *e.Bytes != want {
		t.Errorf("bytes = %v, want %d", e.Bytes, want)
	}

	// A missing or oversized archive is only linked, and the item still stows.
	for _, supplyID := range []string{"gone", "huge"} {
		if e := stores(supplyID); strings.Join(e.Internal.Files, ",") != "data.bin" {
			t.Errorf("%s files = %v", supplyID, e.Internal.Files)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(h.root, "runtimes", "*", "*", "source", "*.part"))
	if len(matches) > 0 {
		t.Errorf("left partial downloads: %v", matches)
	}

	// Archives over the threshold aren't fetched at all.
	if e := stores("linked"); len(e.Internal.Files) != 1 {
		t.Errorf("linked files = %v", e.Internal.Files)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits["/src/1.2.3.tar.gz"] != 1 || hits["/missing/1.2.3.tar.gz"] != 1 || hits["/huge/1.2.3.tar.gz"] != 1 {
		t.Errorf("source requests: %v", hits)
	}
}

func TestConflictsAndNotFound(t *testing.T) {
	h := newHarness(t)
	if _, err := h.p.Pause(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.start()
	id := h.addEntry("wiki", "vol1")
	first, err := h.p.Resupply(h.ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func() error{
		"resupply": func() error { _, err := h.p.Resupply(h.ctx, id, true); return err },
		"verify":   func() error { _, err := h.p.Verify(h.ctx, id); return err },
	} {
		pe := problemOf(t, f())
		if pe.Status != 409 || pe.Code != "job_already_running" || pe.Extra["job_id"] != first.ID {
			t.Errorf("%s: %+v", name, pe)
		}
	}
	j, err := h.p.CancelJob(h.ctx, first.ID)
	if err != nil || j.State != model.JobCancelled {
		t.Fatalf("cancel queued: %v %+v", err, j)
	}
	if e := h.entry(id); e.CurrentJobID != nil || e.State != model.StorePending {
		t.Errorf("entry after cancel: %+v", e)
	}
	if _, err := h.p.CancelJob(h.ctx, first.ID); problemOf(t, err).Code != "job_finished" {
		t.Errorf("cancel ended job: %v", err)
	}
	if _, err := h.p.CancelJob(h.ctx, "job_nope"); problemOf(t, err).Status != 404 {
		t.Errorf("cancel unknown job: %v", err)
	}
	_, err = h.p.Resupply(h.ctx, "stk_nope", false)
	if !errors.Is(err, store.ErrNotFound) || problem.From(err).Status != 404 {
		t.Errorf("resupply unknown entry: %v", err)
	}
	if _, err := h.p.UpdateEntry(h.ctx, "stk_nope", func(*model.StoreEntry) error { return nil }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update unknown entry: %v", err)
	}
	if !h.p.Paused() {
		t.Error("not paused")
	}
	// The paused flag survives a restart.
	h.restart()
	if !h.p.Paused() {
		t.Error("pause not persisted")
	}
}

func TestVerifyJob(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	id := h.stowed("wiki")

	j, err := h.p.Verify(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if j := h.wait(j.ID); j.State != model.JobSucceeded || deref(j.ResultMessage) != "All 1 files verified." ||
		len(j.Phases) != 1 || j.Kind != model.JobVerify {
		t.Fatalf("verify: %s %q %+v", j.State, deref(j.ResultMessage), j.Error)
	}
	// Same size, different bytes: only the checksum catches it.
	path := filepath.Join(h.root, h.entry(id).Internal.Path, "data.bin")
	b, _ := os.ReadFile(path)
	b[0] ^= 0xff
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	j, err = h.p.Verify(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if j := h.wait(j.ID); j.State != model.JobFailed || j.Error == nil || !strings.Contains(j.Error.Detail, "checksum") {
		t.Fatalf("corrupt verify: %s %+v", j.State, j.Error)
	}
	if e := h.entry(id); deref(e.Version) != "v1" || e.State != model.StoreReady {
		t.Errorf("entry: %+v", e)
	}
	if !h.al.isOpen(alerts.ResupplyFailed, id) {
		t.Error("no alert for a failed verification")
	}
}

func TestApplyStowPlanAddMoveRemove(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	stowPlan := &model.StowPlan{ID: "pln_1", Changes: []model.PlannedChange{{
		Change: model.StowPlanChange{Op: "add", SupplyID: "wiki"}, SupplyID: "wiki", Variant: "std", DockID: "vol1",
		Resolution: model.Resolution{DownloadBytes: 100, StoredBytes: 100},
	}}}
	jobs, err := h.p.ApplyStowPlan(h.ctx, stowPlan)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("apply add: %v %d jobs", err, len(jobs))
	}
	if jobs[0].Kind != model.JobStow || jobs[0].Trigger != model.TriggerStowPlan || deref(jobs[0].StowPlanID) != "pln_1" {
		t.Errorf("job: %+v", jobs[0])
	}
	if j := h.wait(jobs[0].ID); j.State != model.JobSucceeded {
		t.Fatalf("add: %s %+v", j.State, j.Error)
	}
	id := jobs[0].StoreID
	e := h.entry(id)
	if e.SupplyID != "wiki" || e.Variant != "std" || e.DockID != "vol1" || deref(e.Version) != "v1" || e.Schedule.Kind == "" {
		t.Fatalf("added entry: %+v", e)
	}
	oldPath := e.Internal.Path

	stowPlan = &model.StowPlan{ID: "pln_2", Changes: []model.PlannedChange{{Change: model.StowPlanChange{Op: "move", StoreID: id, DockID: "vol2"}}}}
	jobs, err = h.p.ApplyStowPlan(h.ctx, stowPlan)
	if err != nil || len(jobs) != 1 || jobs[0].Kind != model.JobMove {
		t.Fatalf("apply move: %v %+v", err, jobs)
	}
	if j := h.wait(jobs[0].ID); j.State != model.JobSucceeded {
		t.Fatalf("move: %s %+v", j.State, j.Error)
	}
	e = h.entry(id)
	if e.DockID != "vol2" || deref(e.Version) != "v1" {
		t.Fatalf("moved entry: %+v", e)
	}
	b, err := os.ReadFile(filepath.Join(h.root2, e.Internal.Path, "data.bin"))
	if err != nil || string(b) != content("wiki", "v1") {
		t.Fatalf("moved file: %q %v", b, err)
	}
	assertExists(t, filepath.Join(h.root, oldPath), false)
	assertExists(t, filepath.Join(h.root, "zim", id), false)
	if _, ok := h.inventory(h.root).Entries[id]; ok {
		t.Error("old dock's inventory still lists the entry")
	}
	if me := h.inventory(h.root2).Entries[id]; me.Path != e.Internal.Path || len(me.Files) != 1 || len(me.Files[0].SHA256) != 64 {
		t.Errorf("new inventory: %+v", me)
	}
	if _, dir := h.svc.get(id); dir != filepath.Join(h.root2, e.Internal.Path) {
		t.Errorf("served from %s", dir)
	}

	stowPlan = &model.StowPlan{ID: "pln_3", Changes: []model.PlannedChange{{Change: model.StowPlanChange{Op: "remove", StoreID: id}}}}
	jobs, err = h.p.ApplyStowPlan(h.ctx, stowPlan)
	if err != nil || len(jobs) != 1 || jobs[0].Kind != model.JobRemove {
		t.Fatalf("apply remove: %v %+v", err, jobs)
	}
	if j := h.wait(jobs[0].ID); j.State != model.JobSucceeded {
		t.Fatalf("remove: %s %+v", j.State, j.Error)
	}
	if err := h.db.Get(h.ctx, store.KindStore, id, &model.StoreEntry{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("entry still stored: %v", err)
	}
	assertExists(t, filepath.Join(h.root2, "zim", id), false)
	if _, ok := h.inventory(h.root2).Entries[id]; ok {
		t.Error("inventory still lists the removed entry")
	}
	if v, _ := h.svc.get(id); v != "" {
		t.Errorf("still served: %q", v)
	}
	hist, err := store.List[model.LogbookEvent](h.ctx, h.db, store.KindLogbook, store.Query{Prefix: id + "/"})
	if err != nil || len(hist) != 0 {
		t.Errorf("logbook left: %d %v", len(hist), err)
	}
}

func TestRemoveCancelsRunningJob(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	id := h.stowed("wiki")
	h.ad.setVersion("wiki", "v2", -1)
	h.ad.mu.Lock()
	h.ad.block, h.ad.started = make(chan struct{}), make(chan string, 1)
	h.ad.mu.Unlock()
	run, err := h.p.Resupply(h.ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	<-h.ad.started
	rm, err := h.p.Remove(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if j := h.wait(run.ID); j.State != model.JobCancelled {
		t.Errorf("resupply: %s", j.State)
	}
	if j := h.wait(rm.ID); j.State != model.JobSucceeded {
		t.Fatalf("remove: %s %+v", j.State, j.Error)
	}
	if err := h.db.Get(h.ctx, store.KindStore, id, &model.StoreEntry{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("entry still stored: %v", err)
	}
	assertExists(t, filepath.Join(h.root, "zim", id), false)
	assertExists(t, filepath.Join(h.root, "staging", run.ID), false)
}

func (h *harness) setOffline(vol string, offline bool) {
	h.vols.mu.Lock()
	h.vols.offline[vol] = offline
	h.vols.mu.Unlock()
}

func TestReconcileFollowsDocks(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.ad.setVersion("wiki", "v1", -1)
	id := h.stowed("wiki")
	h.stop()

	// A fresh daemon serves what is stowed before Run starts; a second pass changes nothing.
	svc := newService()
	h.cfg.Services["kiwix"] = svc
	h.p = New(h.cfg)
	h.p.Reconcile(h.ctx)
	h.p.Reconcile(h.ctx)
	dir := filepath.Join(h.root, h.entry(id).Internal.Path)
	if v, d := svc.get(id); v != "v1" || d != dir {
		t.Fatalf("boot: serving %q from %q, want v1 from %s", v, d, dir)
	}
	if a, d := svc.counts(); a != 1 || d != 0 {
		t.Errorf("boot: %d activations, %d deactivations", a, d)
	}
	if e := h.entry(id); e.State != model.StoreReady || !e.Served {
		t.Errorf("boot: state %s served %v", e.State, e.Served)
	}

	// The dock goes away: stop serving, mark offline.
	h.setOffline("vol1", true)
	h.p.Reconcile(h.ctx)
	h.p.Reconcile(h.ctx)
	if v, _ := svc.get(id); v != "" {
		t.Errorf("still serving %q from an offline dock", v)
	}
	if a, d := svc.counts(); a != 1 || d != 1 {
		t.Errorf("offline: %d activations, %d deactivations", a, d)
	}
	if e := h.entry(id); e.State != model.StoreOffline || e.Served {
		t.Errorf("offline: state %s served %v", e.State, e.Served)
	}

	// Back online: serve again.
	h.setOffline("vol1", false)
	h.p.Reconcile(h.ctx)
	if v, d := svc.get(id); v != "v1" || d != dir {
		t.Errorf("online: serving %q from %q", v, d)
	}
	if e := h.entry(id); e.State != model.StoreReady || !e.Served {
		t.Errorf("online: state %s served %v", e.State, e.Served)
	}

	// Run follows dock.changed events.
	h.start()
	h.setOffline("vol1", true)
	h.bus.Publish(events.DockChanged, model.Dock{ID: "vol1", State: "offline"})
	h.waitFor("entry offline", func() bool { return h.entry(id).State == model.StoreOffline })
	h.setOffline("vol1", false)
	h.bus.Publish(events.DockChanged, model.Dock{ID: "vol1", State: "online"})
	h.waitFor("entry ready", func() bool { e := h.entry(id); return e.State == model.StoreReady && e.Served })
	if a, d := svc.counts(); a != 3 || d != 2 {
		t.Errorf("events: %d activations, %d deactivations", a, d)
	}
	h.stop()

	// A service that can't serve the entry raises an alert and leaves the state alone; the next pass retries.
	svc = newService()
	h.cfg.Services["kiwix"] = svc
	if err := os.Rename(dir, dir+".gone"); err != nil {
		t.Fatal(err)
	}
	h.p = New(h.cfg)
	h.p.Reconcile(h.ctx)
	if !h.al.isOpen(alerts.ServiceFailed, id) {
		t.Error("no service_failed alert")
	}
	if e := h.entry(id); e.State != model.StoreReady || e.Served {
		t.Errorf("failed activation: state %s served %v", e.State, e.Served)
	}
	if err := os.Rename(dir+".gone", dir); err != nil {
		t.Fatal(err)
	}
	h.p.Reconcile(h.ctx)
	if v, _ := svc.get(id); v != "v1" || h.al.isOpen(alerts.ServiceFailed, id) || !h.entry(id).Served {
		t.Errorf("retry: serving %q, alert open %v", v, h.al.isOpen(alerts.ServiceFailed, id))
	}
}

func TestImportInventory(t *testing.T) {
	h := newHarness(t)
	old := item("oldwiki", "fake", "kiwix", "zim", 1000)
	h.cfg.RetiredItem = func(id string) (*manifest.Supply, bool) {
		if id == "oldwiki" {
			return &old, true
		}
		return nil, false
	}
	h.p = New(h.cfg)
	h.start()
	contract := apitest.Admin(t)
	existing := h.addEntry("wiki", "vol1")

	write := func(storeID, supplyID string) docks.InventoryEntry {
		rel := filepath.Join("zim", storeID, "2026-01")
		data := []byte("adopted " + supplyID)
		if err := os.MkdirAll(filepath.Join(h.root2, rel), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(h.root2, rel, "data.zim"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		return docks.InventoryEntry{StoreID: storeID, SupplyID: supplyID, Variant: "std", Version: "2026-01", Path: rel,
			Bytes: int64(len(data)), Files: []docks.InventoryFile{{Name: "data.zim", Bytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}}}
	}
	newID, retiredID, unknownID := ids.New(ids.Stores), ids.New(ids.Stores), ids.New(ids.Stores)
	m := &docks.Inventory{SchemaVersion: 1, DockID: "vol2", Entries: map[string]docks.InventoryEntry{
		newID: write(newID, "wiki"), retiredID: write(retiredID, "oldwiki"), unknownID: write(unknownID, "nope"),
		existing: write(existing, "wiki"),
	}}

	entries, jobs, err := h.p.ImportInventory(h.ctx, "vol2", m)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || len(jobs) != 2 {
		t.Fatalf("adopted %d entries and %d jobs, want 2 and 2", len(entries), len(jobs))
	}
	if err := contract.ValidateValue("StoreEntry", entries[0]); err != nil {
		t.Error(err)
	}
	if err := contract.ValidateValue("Job", jobs[0]); err != nil {
		t.Error(err)
	}
	for _, j := range jobs {
		if j.Kind != model.JobVerify || j.Trigger != model.TriggerAdopt {
			t.Errorf("job %s/%s, want verify/adopt", j.Kind, j.Trigger)
		}
		if j := h.wait(j.ID); j.State != model.JobSucceeded {
			t.Errorf("verify of %s: %s %+v", j.StoreID, j.State, j.Error)
		}
	}
	for _, id := range []string{newID, retiredID} {
		e := h.entry(id)
		if e.DockID != "vol2" || deref(e.Version) != "2026-01" || e.State != model.StoreReady || !e.Served || e.Params == nil ||
			e.Bytes == nil || e.Schedule.Kind != scheduler.KindOnRelease || e.Title == "" || len(e.Internal.Files) != 1 {
			t.Errorf("adopted entry %s: %+v", id, e)
		}
		if v, d := h.svc.get(id); v != "2026-01" || d != filepath.Join(h.root2, e.Internal.Path) {
			t.Errorf("%s: serving %q from %q", id, v, d)
		}
	}
	if !h.entry(retiredID).Retired || h.entry(newID).Retired {
		t.Error("retired flag")
	}
	if e := h.entry(existing); e.DockID != "vol1" || e.Version != nil {
		t.Errorf("existing entry changed: %+v", e)
	}
	if err := h.db.Get(h.ctx, store.KindStore, unknownID, &model.StoreEntry{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown item adopted: %v", err)
	}

	// Adopting again changes nothing, and returns empty lists rather than nil.
	entries, jobs, err = h.p.ImportInventory(h.ctx, "vol2", m)
	if err != nil || entries == nil || jobs == nil || len(entries)+len(jobs) != 0 {
		t.Errorf("second adopt: %v %v %v", entries, jobs, err)
	}
}

func TestFilesHelpers(t *testing.T) {
	dir := t.TempDir()
	it := &manifest.Supply{Storage: manifest.Storage{Dir: "zim"}}
	if got := versionPath(dir, it, "stk_1", "wikipedia_en_all_maxi_2026-01", ""); got != filepath.Join("zim", "stk_1", "wikipedia_en_all_maxi_2026-01") {
		t.Errorf("versionPath = %s", got)
	}
	if got := versionPath(dir, it, "stk_1", "sha256:ab/cd", ""); got != filepath.Join("zim", "stk_1", "sha256-ab-cd") {
		t.Errorf("sanitized versionPath = %s", got)
	}
	if got := versionPath(dir, &manifest.Supply{}, "stk_1", "", ""); got != filepath.Join("library", "stk_1", "v") {
		t.Errorf("default versionPath = %s", got)
	}
	taken := filepath.Join("zim", "stk_1", "v1")
	if err := os.MkdirAll(filepath.Join(dir, taken+"-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := versionPath(dir, it, "stk_1", "v1", taken); got != taken+"-3" {
		t.Errorf("versionPath next to live and taken = %s", got)
	}

	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"a.txt": "alpha", "sub/b.txt": "bravo", ".DS_Store": "x", "c.part": "partial"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := sealDir(context.Background(), src, map[string]string{"a.txt": "known"}, nil)
	bravo := sha256.Sum256([]byte("bravo"))
	if err != nil || len(files) != 2 || files[0].Name != "a.txt" || files[0].SHA256 != "known" || files[1].Name != "sub/b.txt" ||
		files[1].Bytes != 5 || files[1].SHA256 != hex.EncodeToString(bravo[:]) {
		t.Fatalf("sealDir: %+v %v", files, err)
	}
	if filesHash(files) == filesHash(files[:1]) {
		t.Error("filesHash ignores files")
	}
	dst := filepath.Join(dir, "dst")
	if err := copyTree(context.Background(), src, dst, nil); err != nil {
		t.Fatal(err)
	}
	if dirSize(dst) != dirSize(src) {
		t.Errorf("copy size %d != %d", dirSize(dst), dirSize(src))
	}
	moved := filepath.Join(dir, "a", "b", "moved")
	if err := moveInto(dst, moved); err != nil {
		t.Fatal(err)
	}
	if err := moveInto(dst, moved); err != nil {
		t.Errorf("repeated move: %v", err)
	}
	if err := moveInto(src, moved); err == nil {
		t.Error("move onto an existing folder succeeded")
	}
}
