package scheduler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func win(s, e string) *model.TimeWindow { return &model.TimeWindow{Start: s, End: e} }

func TestInWindow(t *testing.T) {
	cases := []struct {
		w    *model.TimeWindow
		hhmm string
		in   bool
	}{
		{nil, "12:00", true},
		{win("01:00", "06:00"), "00:59", false},
		{win("01:00", "06:00"), "01:00", true},
		{win("01:00", "06:00"), "05:59", true},
		{win("01:00", "06:00"), "06:00", false},
		{win("22:00", "04:00"), "23:30", true},
		{win("22:00", "04:00"), "03:59", true},
		{win("22:00", "04:00"), "04:00", false},
		{win("22:00", "04:00"), "12:00", false},
		{win("05:00", "05:00"), "12:00", true}, // zero length means any time
		{win("bad", "05:00"), "12:00", true},
	}
	for _, c := range cases {
		tm := at("2026-03-01T" + c.hhmm + ":00Z")
		if got := InWindow(tm, c.w); got != c.in {
			t.Errorf("InWindow(%s, %+v) = %v", c.hhmm, c.w, got)
		}
	}
}

func TestNextWindowStart(t *testing.T) {
	w := win("22:00", "04:00")
	if got := NextWindowStart(at("2026-03-01T12:00:00Z"), w); !got.Equal(at("2026-03-01T22:00:00Z")) {
		t.Errorf("midday: %v", got)
	}
	if got := NextWindowStart(at("2026-03-01T23:00:00Z"), w); !got.Equal(at("2026-03-01T23:00:00Z")) {
		t.Errorf("inside: %v", got)
	}
	w = win("01:00", "06:00")
	if got := NextWindowStart(at("2026-03-01T07:00:00Z"), w); !got.Equal(at("2026-03-02T01:00:00Z")) {
		t.Errorf("after window: %v", got)
	}
}

func TestJitter(t *testing.T) {
	iv := 7 * 24 * time.Hour
	seen := map[time.Duration]bool{}
	for _, id := range []string{"stk_a", "stk_b", "stk_c", "stk_d"} {
		j := Jitter(id, iv)
		if j < 0 || j >= time.Duration(JitterFraction*float64(iv)) {
			t.Errorf("%s: jitter %v out of range", id, j)
		}
		if Jitter(id, iv) != j {
			t.Errorf("%s: jitter not stable", id)
		}
		seen[j] = true
	}
	if len(seen) < 3 {
		t.Errorf("jitter doesn't spread entries: %v", seen)
	}
}

func TestEffective(t *testing.T) {
	it := &manifest.Supply{ID: "wiki", Schedule: model.Schedule{Kind: KindOnRelease, CheckEvery: "P1W"}}
	s := model.DefaultSettings("")
	e := &model.StoreEntry{ID: "stk_1", SupplyID: "wiki", Schedule: model.EffectiveSchedule{Paused: true}}

	eff := Effective(e, it, s)
	if eff.Kind != KindOnRelease || eff.CheckEvery != "P1W" || eff.Source != SourceManifest || !eff.Paused || eff.Window != nil {
		t.Errorf("manifest default: %+v", eff)
	}
	s.Downloads.DefaultWindow = win("01:00", "05:00")
	if eff := Effective(e, it, s); eff.Window == nil || eff.Window.Start != "01:00" {
		t.Errorf("default window not applied: %+v", eff)
	}
	e.Internal.UserSchedule = &model.Schedule{Kind: KindInterval, Every: "P1D", Window: win("02:00", "03:00")}
	if eff := Effective(e, it, s); eff.Kind != KindInterval || eff.Every != "P1D" || eff.CheckEvery != "" ||
		eff.Source != SourceUser || eff.Window.Start != "02:00" {
		t.Errorf("user override: %+v", eff)
	}
	e.Internal.UserSchedule = &model.Schedule{Kind: KindManual}
	if eff := Effective(e, it, s); eff.Kind != KindManual || eff.Window != nil {
		t.Errorf("manual: %+v", eff)
	}
	// An entry whose item left the manifest keeps its stored schedule.
	e = &model.StoreEntry{ID: "stk_2", Schedule: model.EffectiveSchedule{Kind: KindOnRelease, CheckEvery: "P1M", Source: SourceManifest}}
	if eff := Effective(e, nil, model.DefaultSettings("")); eff.Kind != KindOnRelease || eff.CheckEvery != "P1M" {
		t.Errorf("retired: %+v", eff)
	}
}

func TestNextAndFreshness(t *testing.T) {
	utc := time.UTC
	eff := model.EffectiveSchedule{Kind: KindOnRelease, CheckEvery: "P1W"}
	from := at("2026-03-01T12:00:00Z")
	next, ok := Next("stk_a", eff, from, utc)
	if !ok {
		t.Fatal("no next")
	}
	lo, hi := from.Add(7*24*time.Hour), from.Add(7*24*time.Hour+time.Duration(0.1*float64(7*24*time.Hour)))
	if next.Before(lo) || !next.Before(hi) {
		t.Errorf("next %v not in [%v, %v)", next, lo, hi)
	}

	eff.Window = win("01:00", "06:00")
	next, _ = Next("stk_a", eff, from, utc)
	if !InWindow(next, eff.Window) {
		t.Errorf("next %v outside window", next)
	}
	if next.Before(lo) || next.After(lo.Add(2*24*time.Hour)) {
		t.Errorf("aligned next %v too far from %v", next, lo)
	}

	if _, ok := Next("stk_a", model.EffectiveSchedule{Kind: KindManual}, from, utc); ok {
		t.Error("manual has a next check")
	}

	month := model.EffectiveSchedule{Kind: KindInterval, Every: "P1M"}
	n, _ := Next("stk_a", month, at("2026-01-31T00:00:00Z"), utc)
	if n.Before(at("2026-03-03T00:00:00Z")) {
		t.Errorf("calendar month: %v", n)
	}

	e := &model.StoreEntry{ID: "stk_a"}
	now := at("2026-03-10T00:00:00Z")
	if f := Freshness(e, eff, now); f != Unknown {
		t.Errorf("never checked: %s", f)
	}
	checked := at("2026-03-05T00:00:00Z")
	nextAt := at("2026-03-12T00:00:00Z")
	e.LastCheckedAt, e.NextCheckAt = &checked, &nextAt
	if f := Freshness(e, eff, now); f != Fresh {
		t.Errorf("fresh: %s", f)
	}
	if f := Freshness(e, eff, at("2026-03-13T00:00:00Z")); f != Due {
		t.Errorf("due: %s", f)
	}
	if f := Freshness(e, eff, at("2026-03-20T00:00:00Z")); f != Overdue {
		t.Errorf("overdue: %s", f)
	}
	if f := Freshness(e, model.EffectiveSchedule{Kind: KindManual}, now); f != Unknown {
		t.Errorf("manual: %s", f)
	}
}

func TestRescheduleRetry(t *testing.T) {
	now := at("2026-03-01T12:00:00Z")
	daily := &manifest.Supply{ID: "rt", Schedule: model.Schedule{Kind: KindOnRelease, CheckEvery: "P1D"}}
	e := &model.StoreEntry{ID: "stk_r", SupplyID: "rt", LastCheckedAt: &now}
	Reschedule(e, daily, model.DefaultSettings(""), now, time.UTC, true)
	if want := now.Add(MaxRetry); !e.NextCheckAt.Equal(want) {
		t.Errorf("daily retry at %v, want %v", e.NextCheckAt, want)
	}
	hourly := &manifest.Supply{ID: "rt", Schedule: model.Schedule{Kind: KindInterval, Every: "PT2H"}}
	Reschedule(e, hourly, model.DefaultSettings(""), now, time.UTC, true)
	if want := now.Add(2 * time.Hour); !e.NextCheckAt.Equal(want) {
		t.Errorf("2h retry at %v, want %v", e.NextCheckAt, want)
	}
	Reschedule(e, daily, model.DefaultSettings(""), now, time.UTC, false)
	if !e.NextCheckAt.After(now.Add(24*time.Hour-time.Second)) || e.Freshness != Fresh {
		t.Errorf("success: next %v freshness %s", e.NextCheckAt, e.Freshness)
	}
	Reschedule(e, &manifest.Supply{Schedule: model.Schedule{Kind: KindManual}}, model.DefaultSettings(""), now, time.UTC, false)
	if e.NextCheckAt != nil || e.Freshness != Unknown {
		t.Errorf("manual: %v %s", e.NextCheckAt, e.Freshness)
	}
}

func TestValidate(t *testing.T) {
	ok := []model.Schedule{
		{Kind: KindOnRelease, CheckEvery: "P1W"},
		{Kind: KindInterval, Every: "PT6H", Window: win("22:00", "04:00")},
		{Kind: KindManual},
	}
	for _, s := range ok {
		if errs := Validate(s, "/schedule"); len(errs) != 0 {
			t.Errorf("%+v: %v", s, errs)
		}
	}
	bad := map[string]model.Schedule{
		"/schedule/check_every":  {Kind: KindOnRelease},
		"/schedule/every":        {Kind: KindInterval, Every: "weekly"},
		"/schedule/kind":         {Kind: "sometimes"},
		"/schedule/window/start": {Kind: KindManual, Window: win("25:00", "01:00")},
	}
	for ptr, s := range bad {
		errs := Validate(s, "/schedule")
		if len(errs) == 0 || errs[0].Pointer != ptr {
			t.Errorf("%+v: want error at %s, got %v", s, ptr, errs)
		}
	}
	if errs := Validate(model.Schedule{Kind: KindInterval, Every: "PT5M"}, ""); len(errs) != 1 {
		t.Errorf("too frequent: %v", errs)
	}
}

// fakeStore stands in for the pipeline: it updates entries in the store and records queued jobs.
type fakeStore struct {
	db     *store.DB
	mu     sync.Mutex
	queued []string
	trig   []string
	busy   error
}

func (f *fakeStore) UpdateEntry(ctx context.Context, id string, fn func(*model.StoreEntry) error) (*model.StoreEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var e model.StoreEntry
	if err := f.db.Get(ctx, store.KindStore, id, &e); err != nil {
		return nil, err
	}
	if err := fn(&e); err != nil {
		return &e, err
	}
	return &e, f.db.Put(ctx, store.KindStore, id, &e)
}

func (f *fakeStore) EnqueueScheduled(ctx context.Context, id, trigger string) (*model.Job, error) {
	if f.busy != nil {
		return nil, f.busy
	}
	job := "job_" + id
	if _, err := f.UpdateEntry(ctx, id, func(e *model.StoreEntry) error { e.CurrentJobID = &job; return nil }); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.queued = append(f.queued, id)
	f.trig = append(f.trig, trigger)
	f.mu.Unlock()
	return &model.Job{ID: job, StoreID: id, Trigger: trigger}, nil
}

type harness struct {
	t        *testing.T
	db       *store.DB
	stores   *fakeStore
	s        *Scheduler
	mu       sync.Mutex
	now      time.Time
	online   bool
	volOn    bool
	settings model.Settings
	snap     *manifest.Snapshot
}

func newHarness(t *testing.T) *harness {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h := &harness{t: t, db: db, stores: &fakeStore{db: db}, now: at("2026-03-01T12:00:00Z"), online: true, volOn: true,
		settings: model.DefaultSettings("")}
	h.snap = manifest.NewSnapshot(manifest.File{Version: "1", Supplies: []manifest.Supply{
		{ID: "wiki", Title: "Wikipedia", Schedule: model.Schedule{Kind: KindOnRelease, CheckEvery: "P1W"}},
		{ID: "night", Title: "Nightly", Schedule: model.Schedule{Kind: KindOnRelease, CheckEvery: "P1D", Window: win("01:00", "06:00")}},
		{ID: "hand", Title: "By hand", Schedule: model.Schedule{Kind: KindManual}},
	}}, nil, "bundled")
	h.s = New(Config{DB: db, Stores: h.stores, Location: time.UTC,
		Manifest:    func() *manifest.Snapshot { return h.snap },
		Settings:    func() model.Settings { h.mu.Lock(); defer h.mu.Unlock(); return h.settings },
		Online:      func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.online },
		DockOnline:  func(string) bool { h.mu.Lock(); defer h.mu.Unlock(); return h.volOn },
		QueuePaused: func() bool { return true },
		Now:         func() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.now }})
	return h
}

func (h *harness) set(f func(h *harness)) {
	h.mu.Lock()
	f(h)
	h.mu.Unlock()
}

func (h *harness) advance(d time.Duration) { h.set(func(h *harness) { h.now = h.now.Add(d) }) }

func (h *harness) add(id, item string, lastChecked *time.Time) {
	h.t.Helper()
	e := &model.StoreEntry{ID: id, SupplyID: item, Title: item, State: model.StoreReady, DockID: "v1", LastCheckedAt: lastChecked}
	if err := h.db.Put(context.Background(), store.KindStore, id, e); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) get(id string) *model.StoreEntry {
	h.t.Helper()
	var e model.StoreEntry
	if err := h.db.Get(context.Background(), store.KindStore, id, &e); err != nil {
		h.t.Fatal(err)
	}
	return &e
}

func (h *harness) tick() []string {
	h.t.Helper()
	q, err := h.s.Tick(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return q
}

// finish simulates the pipeline finishing the entry's job: a successful check now, rescheduled.
func (h *harness) finish(id string, failed bool) {
	h.t.Helper()
	_, err := h.stores.UpdateEntry(context.Background(), id, func(e *model.StoreEntry) error {
		e.CurrentJobID = nil
		if !failed {
			now := h.s.cfg.Now()
			e.LastCheckedAt = &now
		}
		h.s.AfterJob(e, failed)
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

func waiting(e *model.StoreEntry) string {
	if e.WaitingReason == nil {
		return ""
	}
	return *e.WaitingReason
}

func TestTickSchedulesAndQueuesWhenDue(t *testing.T) {
	h := newHarness(t)
	h.add("stk_w", "wiki", nil)
	h.add("stk_m", "hand", nil)

	if q := h.tick(); len(q) != 0 {
		t.Fatalf("queued before due: %v", q)
	}
	e := h.get("stk_w")
	if e.NextCheckAt == nil || e.Schedule.Kind != KindOnRelease || e.Schedule.Source != SourceManifest {
		t.Fatalf("not scheduled: %+v", e.Schedule)
	}
	if m := h.get("stk_m"); m.NextCheckAt != nil || m.Freshness != Unknown || m.Schedule.Kind != KindManual {
		t.Errorf("manual entry: next %v freshness %s", m.NextCheckAt, m.Freshness)
	}

	h.advance(e.NextCheckAt.Sub(h.s.cfg.Now()) - time.Minute)
	if q := h.tick(); len(q) != 0 {
		t.Fatalf("queued a minute early: %v", q)
	}
	h.advance(time.Minute)
	if q := h.tick(); len(q) != 1 || q[0] != "stk_w" || h.stores.trig[0] != model.TriggerSchedule {
		t.Fatalf("queued %v (%v)", q, h.stores.trig)
	}
	// While its job runs the entry is left alone.
	h.advance(time.Hour)
	if q := h.tick(); len(q) != 0 {
		t.Fatalf("queued twice: %v", q)
	}
	h.finish("stk_w", false)
	e = h.get("stk_w")
	if e.Freshness != Fresh || !e.NextCheckAt.After(h.s.cfg.Now().Add(7*24*time.Hour-time.Second)) {
		t.Errorf("after the job: freshness %s next %v", e.Freshness, e.NextCheckAt)
	}
}

func TestTickCatchUpRunsOnce(t *testing.T) {
	h := newHarness(t)
	long := h.s.cfg.Now().Add(-30 * 24 * time.Hour)
	h.add("stk_w", "wiki", &long)

	q := h.tick()
	if len(q) != 1 || h.stores.trig[0] != model.TriggerCatchUp {
		t.Fatalf("catch-up: %v %v", q, h.stores.trig)
	}
	if e := h.get("stk_w"); e.Freshness != Overdue {
		t.Errorf("freshness %s, want overdue", e.Freshness)
	}
	h.finish("stk_w", false)
	for i := 0; i < 5; i++ {
		h.advance(time.Minute)
		if q := h.tick(); len(q) != 0 {
			t.Fatalf("ran again after catch-up: %v", q)
		}
	}
	if e := h.get("stk_w"); e.Freshness != Fresh {
		t.Errorf("freshness after catch-up %s", e.Freshness)
	}
}

func TestTickHoldsWhileOfflineAndOutsideWindow(t *testing.T) {
	h := newHarness(t)
	past := h.s.cfg.Now().Add(-25 * time.Hour) // noon; the nightly item's window is 01:00-06:00
	h.add("stk_n", "night", &past)
	h.add("stk_w", "wiki", nil)
	_, _ = h.stores.UpdateEntry(context.Background(), "stk_w", func(e *model.StoreEntry) error {
		d := h.s.cfg.Now().Add(-time.Minute)
		e.NextCheckAt = &d
		e.Schedule = model.EffectiveSchedule{Kind: KindOnRelease, CheckEvery: "P1W", Source: SourceManifest}
		return nil
	})

	h.set(func(h *harness) { h.online = false })
	if q := h.tick(); len(q) != 0 {
		t.Fatalf("queued while offline: %v", q)
	}
	if w := waiting(h.get("stk_w")); w != WaitOffline {
		t.Errorf("wiki waiting %q", w)
	}
	h.set(func(h *harness) { h.online = true })
	q := h.tick()
	if len(q) != 1 || q[0] != "stk_w" {
		t.Fatalf("after reconnecting queued %v", q)
	}
	n := h.get("stk_n")
	if !InWindow(*n.NextCheckAt, n.Schedule.Window) {
		t.Errorf("nightly next check %v outside its window", n.NextCheckAt)
	}

	// Due outside the window: waits for it.
	_, _ = h.stores.UpdateEntry(context.Background(), "stk_n", func(e *model.StoreEntry) error {
		d := h.s.cfg.Now().Add(-time.Minute)
		e.NextCheckAt = &d
		return nil
	})
	h.tick()
	if w := waiting(h.get("stk_n")); w != WaitWindow {
		t.Errorf("nightly waiting %q", w)
	}
	h.advance(13*time.Hour + 30*time.Minute) // 01:30 next day
	q = h.tick()
	if len(q) != 1 || q[0] != "stk_n" {
		t.Fatalf("in window queued %v", q)
	}
}

func TestTickSkipsPausedBusyAndOfflineDock(t *testing.T) {
	h := newHarness(t)
	long := h.s.cfg.Now().Add(-30 * 24 * time.Hour)
	h.add("stk_p", "wiki", &long)
	h.add("stk_b", "wiki", &long)
	h.add("stk_v", "wiki", &long)
	h.add("stk_r", "wiki", &long)
	ctx := context.Background()
	_, _ = h.stores.UpdateEntry(ctx, "stk_p", func(e *model.StoreEntry) error { e.Schedule.Paused = true; return nil })
	_, _ = h.stores.UpdateEntry(ctx, "stk_b", func(e *model.StoreEntry) error { j := "job_x"; e.CurrentJobID = &j; return nil })
	_, _ = h.stores.UpdateEntry(ctx, "stk_r", func(e *model.StoreEntry) error { e.Retired = true; return nil })

	h.set(func(h *harness) { h.volOn = false })
	if q := h.tick(); len(q) != 0 {
		t.Fatalf("queued %v", q)
	}
	if w := waiting(h.get("stk_v")); w != WaitDockOffline {
		t.Errorf("dock offline waiting %q", w)
	}
	if p := h.get("stk_p"); waiting(p) != "" || !p.Schedule.Paused || p.NextCheckAt == nil {
		t.Errorf("paused entry: %+v waiting %q", p.Schedule, waiting(p))
	}
	if b := h.get("stk_b"); b.NextCheckAt != nil {
		t.Errorf("busy entry was touched")
	}

	h.set(func(h *harness) { h.volOn = true })
	if q := h.tick(); len(q) != 1 || q[0] != "stk_v" {
		t.Fatalf("queued %v", q)
	}
	h.stores.busy = errors.New("job_already_running")
	h.finish("stk_v", true)
	h.advance(MaxRetry)
	if q := h.tick(); len(q) != 0 {
		t.Fatalf("queued while the pipeline refuses: %v", q)
	}
}

func TestRefreshAppliesUserOverride(t *testing.T) {
	h := newHarness(t)
	h.add("stk_w", "wiki", nil)
	h.tick()
	before := *h.get("stk_w").NextCheckAt
	e, err := h.stores.UpdateEntry(context.Background(), "stk_w", func(e *model.StoreEntry) error {
		e.Internal.UserSchedule = &model.Schedule{Kind: KindInterval, Every: "P1D"}
		h.s.Refresh(e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if e.Schedule.Source != SourceUser || e.Schedule.Kind != KindInterval || !e.NextCheckAt.Before(before) {
		t.Errorf("override: %+v next %v (was %v)", e.Schedule, e.NextCheckAt, before)
	}
	// The default window from the settings applies on the next pass.
	h.set(func(h *harness) { h.settings.Downloads.DefaultWindow = win("02:00", "04:00") })
	h.tick()
	if e := h.get("stk_w"); e.Schedule.Window == nil || !InWindow(*e.NextCheckAt, e.Schedule.Window) {
		t.Errorf("default window not applied: %+v next %v", e.Schedule.Window, e.NextCheckAt)
	}
}

func TestUpcoming(t *testing.T) {
	h := newHarness(t)
	recent := h.s.cfg.Now().Add(-6 * 24 * time.Hour)
	h.add("stk_00000000000000000000000001", "wiki", &recent)
	h.add("stk_00000000000000000000000002", "night", nil)
	h.add("stk_00000000000000000000000003", "hand", nil)
	h.add("stk_00000000000000000000000004", "wiki", nil)
	h.tick()
	_, _ = h.stores.UpdateEntry(context.Background(), "stk_00000000000000000000000004", func(e *model.StoreEntry) error {
		d := h.s.cfg.Now().Add(30 * 24 * time.Hour)
		e.NextCheckAt = &d
		return nil
	})
	h.set(func(h *harness) { h.online = false })

	o, err := h.s.Upcoming(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Upcoming) != 2 || o.Upcoming[0].StoreID != "stk_00000000000000000000000001" || o.Upcoming[1].StoreID != "stk_00000000000000000000000002" {
		t.Fatalf("upcoming %+v", o.Upcoming)
	}
	if !o.QueuePaused || !o.WaitingForInternet || o.Upcoming[1].Window == nil {
		t.Errorf("overview %+v", o)
	}
	if err := apitest.Admin(t).ValidateValue("ScheduleOverview", o); err != nil {
		t.Error(err)
	}
	if o, _ := h.s.Upcoming(context.Background(), 60); len(o.Upcoming) != 3 {
		t.Errorf("60 days: %d", len(o.Upcoming))
	}
}
