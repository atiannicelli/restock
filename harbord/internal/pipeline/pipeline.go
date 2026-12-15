// Package pipeline runs stow jobs: it queues them with the documented concurrency limits and moves each one
// through check → stow plan → download → verify → build → activate → health → cleanup, keeping the previous
// working copy live until the new one passes its health check.
package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/docks"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/stowplan"
)

// Docks is what the pipeline needs from the dock manager; *docks.Manager satisfies it.
type Docks interface {
	List() []model.Dock
	Get(id string) (model.Dock, bool)
	// Root returns the SnugHarbor/ folder of an online dock.
	Root(id string) (string, bool)
}

// Prechecker re-checks space before a resupply downloads; *stowplan.Stow planner satisfies it.
type Prechecker interface {
	Recheck(ctx context.Context, e *model.StoreEntry, req core.Request, v *core.Version, inflight int64) (stowplan.RecheckResult, error)
}

// Config wires the pipeline. DB, Manifest, Registry and Docks are required.
type Config struct {
	DB       *store.DB
	Manifest func() *manifest.Snapshot
	// RetiredItem returns the last manifest definition of an item that left the manifest, so its store entry stays served
	// and can be adopted. Optional.
	RetiredItem func(supplyID string) (*manifest.Supply, bool)
	Registry    *core.Registry
	Services    core.ServiceSet
	Docks       Docks
	// Prechecker runs the stow plan phase; nil lets every job through.
	Prechecker Prechecker
	Alerts     alerts.Raiser
	Bus        *events.Bus
	Settings   func() model.Settings
	// Env is the base adapter environment; each job gets a copy with its own WorkDir and bandwidth cap.
	Env         func() *core.Env
	Credentials func(supplyID string) *core.Credentials
	// Online reports whether jobs that need the internet may run (connectivity is online).
	Online func() bool
	// LogDir holds job logs at <LogDir>/jobs/<job_id>.log; empty keeps logs in the store only.
	LogDir   string
	Log      *slog.Logger
	Now      func() time.Time
	Location *time.Location
	// RetryDelay is the first backoff between download attempts; it doubles up to MaxRetryDelay.
	RetryDelay time.Duration
	// HealthTimeout bounds a service health check (default two minutes).
	HealthTimeout time.Duration
	// Every is how often the dispatcher re-evaluates waiting jobs (default 15 seconds).
	Every time.Duration
}

const (
	// LargeThreshold is the download size from which a job takes the single large-download slot.
	LargeThreshold int64 = 1_000_000_000
	// MaxAttempts is how many times a download is tried.
	MaxAttempts   = 5
	MaxRetryDelay = 10 * time.Minute

	// Waiting reasons from the admin contract.
	WaitOffline     = "offline"
	WaitQueuePaused = "queue_paused"
	WaitConcurrency = "concurrency"
	WaitDockOffline = "dock_offline"
)

// Queue priorities: lower runs first.
const (
	prioManual = iota
	prioStowPlan
	prioSchedule
)

const (
	slotLarge = "large"
	slotSmall = "small"
)

// handle is a queued or running job. doc is read and written under Pipeline.mu; saves of one job are serialised by
// handle.mu so the stored copy is never older than an earlier save.
type handle struct {
	mu  sync.Mutex
	doc jobDoc

	ctx        context.Context
	cancel     context.CancelFunc
	cancelReq  bool
	activating bool
	slot       string
	building   bool

	lastPub  time.Time
	lastSave time.Time
	rate     float64
	rateAt   time.Time
	rateDone int64
}

// Pipeline queues and runs jobs.
type Pipeline struct {
	cfg Config

	mu      sync.Mutex
	jobs    map[string]*handle
	paused  bool
	large   int
	small   int
	builds  int
	changed chan struct{}
	bg      context.Context
	loaded  bool
	bwBytes float64

	entryMu sync.Mutex
	logMu   sync.Mutex
	// servMu serialises telling services what to serve; active maps the store ids served in this process to their
	// served directory ("" for external stores).
	servMu sync.Mutex
	active map[string]string
	wake   chan struct{}
	wg     sync.WaitGroup
}

const (
	kvPaused    = "pipeline.paused"
	kvBandwidth = "pipeline.bandwidth_bytes_per_second"
)

var (
	_ Docks            = (*docks.Manager)(nil)
	_ Prechecker       = (*stowplan.StowPlanner)(nil)
	_ stowplan.Applier = (*Pipeline)(nil)
	_ scheduler.Stores = (*Pipeline)(nil)
)

// New makes a pipeline; zero optional fields get defaults. Call Run to start processing.
func New(cfg Config) *Pipeline {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	if cfg.Settings == nil {
		cfg.Settings = func() model.Settings { return model.DefaultSettings("") }
	}
	if cfg.Env == nil {
		cfg.Env = func() *core.Env { return &core.Env{Log: cfg.Log} }
	}
	if cfg.Credentials == nil {
		cfg.Credentials = func(string) *core.Credentials { return nil }
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = 30 * time.Second
	}
	if cfg.HealthTimeout <= 0 {
		cfg.HealthTimeout = 2 * time.Minute
	}
	if cfg.Every <= 0 {
		cfg.Every = 15 * time.Second
	}
	if cfg.Registry == nil {
		cfg.Registry = core.NewRegistry()
	}
	p := &Pipeline{cfg: cfg, jobs: map[string]*handle{}, active: map[string]string{}, changed: make(chan struct{}), wake: make(chan struct{}, 1)}
	if cfg.DB != nil {
		var paused bool
		if ok, _ := cfg.DB.GetKV(context.Background(), kvPaused, &paused); ok {
			p.paused = paused
		}
		var bw float64
		if ok, _ := cfg.DB.GetKV(context.Background(), kvBandwidth, &bw); ok {
			p.bwBytes = bw
		}
	}
	return p
}

func (p *Pipeline) now() time.Time { return p.cfg.Now().UTC().Truncate(time.Millisecond) }

func (p *Pipeline) snapshot() *manifest.Snapshot {
	if p.cfg.Manifest == nil {
		return nil
	}
	return p.cfg.Manifest()
}

func (p *Pipeline) item(id string) *manifest.Supply {
	if s := p.snapshot(); s != nil {
		if it, ok := s.Supply(id); ok {
			return it
		}
	}
	return nil
}

func (p *Pipeline) online() bool { return p.cfg.Online == nil || p.cfg.Online() }

func (p *Pipeline) dockOnline(id string) bool {
	if p.cfg.Docks == nil {
		return false
	}
	_, ok := p.cfg.Docks.Root(id)
	return ok
}

// dockBlocked reports whether a known dock is offline. Docks the manager no longer knows don't block removal.
func (p *Pipeline) dockBlocked(id string, removal bool) bool {
	if p.dockOnline(id) {
		return false
	}
	if removal && p.cfg.Docks != nil {
		if _, known := p.cfg.Docks.Get(id); !known {
			return false
		}
	}
	return true
}

func (p *Pipeline) maxSmall() int {
	n := p.cfg.Settings().Downloads.MaxSmallDownloads
	if n <= 0 {
		n = 3
	}
	return n
}

// signalLocked wakes everything waiting for a state change (slots, pause, connectivity).
func (p *Pipeline) signalLocked() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *Pipeline) signal() {
	p.mu.Lock()
	p.signalLocked()
	p.mu.Unlock()
}

// kick asks the dispatcher to run soon.
func (p *Pipeline) kick() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *Pipeline) publish(typ string, data any) {
	if p.cfg.Bus != nil {
		p.cfg.Bus.Publish(typ, data)
	}
}

// Run loads unfinished jobs (running ones go back to the queue and resume), clears orphaned staging folders, has
// services serve the stowed entries (see Reconcile) and dispatches jobs until ctx ends. Running jobs are interrupted
// on shutdown and resume on the next start.
func (p *Pipeline) Run(ctx context.Context) {
	p.mu.Lock()
	p.bg = ctx
	p.mu.Unlock()
	if err := p.load(ctx); err != nil && ctx.Err() == nil {
		p.cfg.Log.Error("pipeline: load jobs", "err", err)
	}
	p.sweepStaging()
	p.Reconcile(ctx)
	var ch <-chan events.Event
	if p.cfg.Bus != nil {
		c, _, _, cancel := p.cfg.Bus.Subscribe([]string{events.Connectivity, events.DockChanged}, 0)
		defer cancel()
		ch = c
	}
	t := time.NewTicker(p.cfg.Every)
	defer t.Stop()
	for {
		p.dispatch(ctx)
		select {
		case <-ctx.Done():
			p.wg.Wait()
			return
		case <-p.wake:
		case <-t.C:
			p.signal()
		case ev := <-ch:
			if ev.Type == events.DockChanged {
				p.sweepStaging()
				p.Reconcile(ctx)
			}
			p.signal()
		}
	}
}

// load reads queued and running jobs from the store. Jobs that were running when the daemon stopped go back to the
// queue; their persisted version and staging folder let the download resume.
func (p *Pipeline) load(ctx context.Context) error {
	docs, err := store.List[jobDoc](ctx, p.cfg.DB, store.KindJob, store.Query{
		Where: "json_extract(data,'$.state') IN ('queued','running')",
	})
	if err != nil {
		return err
	}
	var resumed []*handle
	p.mu.Lock()
	for i := range docs {
		d := docs[i]
		if _, ok := p.jobs[d.ID]; ok {
			continue
		}
		if d.State == model.JobRunning {
			d.State = model.JobQueued
			d.Phase = nil
			for j := range d.Phases {
				if d.Phases[j].State == "running" {
					d.Phases[j].State = "pending"
				}
			}
			d.WaitingReason = nil
		}
		h := &handle{doc: d}
		p.jobs[d.ID] = h
		resumed = append(resumed, h)
	}
	p.loaded = true
	active := map[string]string{}
	for id, h := range p.jobs {
		active[h.doc.StoreID] = id
	}
	p.mu.Unlock()
	for _, h := range resumed {
		p.save(ctx, h, "")
	}
	// Entries pointing at jobs that no longer exist get their state back.
	entries, err := store.List[model.StoreEntry](ctx, p.cfg.DB, store.KindStore, store.Query{})
	if err != nil {
		return err
	}
	for i := range entries {
		e := &entries[i]
		if e.CurrentJobID == nil && e.State != model.StoreStowing && e.State != model.StoreUpdating && e.State != model.StoreRemoving {
			continue
		}
		jobID, busy := active[e.ID]
		_, _ = p.UpdateEntry(ctx, e.ID, func(x *model.StoreEntry) error {
			if busy {
				if x.CurrentJobID != nil && *x.CurrentJobID == jobID {
					return errUnchanged
				}
				x.CurrentJobID = &jobID
				return nil
			}
			x.CurrentJobID = nil
			x.WaitingReason = nil
			x.State = settledState(x)
			return nil
		})
	}
	return nil
}

// settledState is an entry's state when no job runs for it.
func settledState(e *model.StoreEntry) string {
	switch {
	case e.State == model.StoreOffline:
		return model.StoreOffline
	case e.Version != nil:
		return model.StoreReady
	case e.State == model.StoreFailed:
		return model.StoreFailed
	default:
		return model.StorePending
	}
}

// sweepStaging removes staging folders on online docks that no queued or running job owns.
func (p *Pipeline) sweepStaging() {
	if p.cfg.Docks == nil {
		return
	}
	p.mu.Lock()
	if !p.loaded {
		p.mu.Unlock()
		return
	}
	owned := map[string]bool{}
	for id := range p.jobs {
		owned[id] = true
	}
	p.mu.Unlock()
	for _, v := range p.cfg.Docks.List() {
		root, ok := p.cfg.Docks.Root(v.ID)
		if !ok {
			continue
		}
		dir := filepath.Join(root, "staging")
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, de := range ents {
			name := de.Name()
			id := name
			if ext := filepath.Ext(name); ext == ".work" {
				id = name[:len(name)-len(ext)]
			}
			if owned[id] {
				continue
			}
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				p.cfg.Log.Warn("pipeline: remove orphaned staging", "path", filepath.Join(dir, name), "err", err)
			}
		}
	}
}

// order sorts jobs the way they start: priority, then age.
func order(hs []*handle) {
	sort.Slice(hs, func(i, j int) bool {
		a, b := hs[i].doc, hs[j].doc
		if a.Internal.Priority != b.Internal.Priority {
			return a.Internal.Priority < b.Internal.Priority
		}
		return a.ID < b.ID
	})
}

func (p *Pipeline) queuedLocked() []*handle {
	var out []*handle
	for _, h := range p.jobs {
		if h.doc.State == model.JobQueued && !h.cancelReq {
			out = append(out, h)
		}
	}
	order(out)
	return out
}

func needsNetwork(kind string) bool { return kind == model.JobStow || kind == model.JobResupply }

func needsSlot(kind string) bool { return kind == model.JobStow || kind == model.JobResupply }

func (p *Pipeline) classOf(h *handle) string {
	if h.doc.Internal.ExpectBytes >= LargeThreshold {
		return slotLarge
	}
	return slotSmall
}

func (p *Pipeline) slotFreeLocked(class string) bool {
	if class == slotLarge {
		return p.large < 1
	}
	return p.small < p.maxSmall()
}

func (p *Pipeline) takeSlotLocked(h *handle, class string) {
	h.slot = class
	if class == slotLarge {
		p.large++
	} else {
		p.small++
	}
}

func (p *Pipeline) releaseSlotLocked(h *handle) {
	switch h.slot {
	case slotLarge:
		p.large--
	case slotSmall:
		p.small--
	}
	h.slot = ""
	p.signalLocked()
}

// releaseAllLocked frees the job's download and build slots.
func (p *Pipeline) releaseAllLocked(h *handle) {
	if h.slot != "" {
		p.releaseSlotLocked(h)
	}
	if h.building {
		h.building = false
		p.builds--
		p.signalLocked()
	}
}

// blockerLocked returns why a queued job can't start now, or "".
func (p *Pipeline) blockerLocked(h *handle, busy map[string]bool) string {
	d := &h.doc
	switch {
	case p.paused:
		return WaitQueuePaused
	case busy[d.StoreID]:
		return WaitConcurrency
	case p.dockBlocked(d.Internal.DockID, d.Kind == model.JobRemove):
		return WaitDockOffline
	case d.Kind == model.JobMove && p.dockBlocked(d.Internal.FromDockID, false):
		return WaitDockOffline
	case needsNetwork(d.Kind) && !p.online():
		return WaitOffline
	case needsSlot(d.Kind) && !p.slotFreeLocked(p.classOf(h)):
		return WaitConcurrency
	}
	return ""
}

// dispatch starts every queued job that can run and records why the others wait.
func (p *Pipeline) dispatch(ctx context.Context) {
	type waitChange struct {
		h      *handle
		reason *string
	}
	var start []*handle
	var waits []waitChange
	p.mu.Lock()
	if p.bg == nil || p.bg.Err() != nil {
		p.mu.Unlock()
		return
	}
	busy := map[string]bool{}
	for _, h := range p.jobs {
		if h.doc.State == model.JobRunning {
			busy[h.doc.StoreID] = true
		}
	}
	for _, h := range p.queuedLocked() {
		reason := p.blockerLocked(h, busy)
		if reason == "" {
			if needsSlot(h.doc.Kind) {
				p.takeSlotLocked(h, p.classOf(h))
			}
			busy[h.doc.StoreID] = true
			h.doc.State = model.JobRunning
			h.doc.WaitingReason = nil
			h.ctx, h.cancel = context.WithCancel(p.bg)
			start = append(start, h)
			continue
		}
		if h.doc.WaitingReason == nil || *h.doc.WaitingReason != reason {
			r := reason
			h.doc.WaitingReason = &r
			waits = append(waits, waitChange{h, &r})
		}
	}
	p.mu.Unlock()
	for _, w := range waits {
		p.save(ctx, w.h, events.JobState)
		p.mirrorWaiting(ctx, w.h.doc.StoreID, w.h.doc.ID, w.reason)
	}
	for _, h := range start {
		p.wg.Add(1)
		go func(h *handle) {
			defer p.wg.Done()
			p.execute(h)
		}(h)
	}
	if len(start) > 0 {
		p.publishQueue()
	}
}

// mirrorWaiting copies a queued job's waiting reason to its entry, for the store list.
func (p *Pipeline) mirrorWaiting(ctx context.Context, storeID, jobID string, reason *string) {
	_, _ = p.UpdateEntry(ctx, storeID, func(e *model.StoreEntry) error {
		if e.CurrentJobID == nil || *e.CurrentJobID != jobID || sameStr(e.WaitingReason, reason) {
			return errUnchanged
		}
		e.WaitingReason = reason
		return nil
	})
}

func sameStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Queue returns running and queued jobs, in the order queued ones will start.
func (p *Pipeline) Queue() model.Queue {
	p.mu.Lock()
	defer p.mu.Unlock()
	q := model.Queue{Paused: p.paused, Running: []model.Job{}, Queued: []model.Job{},
		Limits: model.QueueLimits{LargeDownloads: 1, SmallDownloads: p.maxSmall(), Builds: 1, LargeThresholdBytes: LargeThreshold}}
	var running []*handle
	for _, h := range p.jobs {
		if h.doc.State == model.JobRunning {
			running = append(running, h)
		}
	}
	order(running)
	for _, h := range running {
		q.Running = append(q.Running, cloneJob(h.doc.Job))
	}
	for _, h := range p.queuedLocked() {
		q.Queued = append(q.Queued, cloneJob(h.doc.Job))
	}
	return q
}

func (p *Pipeline) publishQueue() { p.publish(events.QueueState, p.Queue()) }

// Paused reports whether the queue is paused.
func (p *Pipeline) Paused() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.paused
}

func (p *Pipeline) setPaused(ctx context.Context, paused bool) (model.Queue, error) {
	p.mu.Lock()
	changed := p.paused != paused
	p.paused = paused
	p.signalLocked()
	p.mu.Unlock()
	if changed {
		if err := p.cfg.DB.PutKV(ctx, kvPaused, paused); err != nil {
			return p.Queue(), err
		}
	}
	p.dispatch(context.WithoutCancel(ctx))
	p.kick()
	q := p.Queue()
	if changed {
		p.publish(events.QueueState, q)
	}
	return q, nil
}

// Pause stops new jobs from starting; running jobs finish their current phase and wait.
func (p *Pipeline) Pause(ctx context.Context) (model.Queue, error) { return p.setPaused(ctx, true) }

// Resume lets the queue run again.
func (p *Pipeline) Resume(ctx context.Context) (model.Queue, error) { return p.setPaused(ctx, false) }

// JobLogPath is the job's log file, or "" when logs are kept in the store only.
func (p *Pipeline) JobLogPath(jobID string) string {
	if p.cfg.LogDir == "" {
		return ""
	}
	return filepath.Join(p.cfg.LogDir, "jobs", jobID+".log")
}

// logf writes a line to the job's log in the store and, when configured, its log file.
func (p *Pipeline) logf(jobID, level, format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	ctx := context.Background()
	if err := p.cfg.DB.AppendLog(ctx, store.KindJob, jobID, level, msg); err != nil {
		p.cfg.Log.Warn("pipeline: job log", "job", jobID, "err", err)
	}
	if path := p.JobLogPath(jobID); path != "" {
		p.logMu.Lock()
		defer p.logMu.Unlock()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
			if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
				fmt.Fprintf(f, "%s %-5s %s\n", p.now().Format(time.RFC3339), level, msg)
				f.Close()
			}
		}
	}
	p.cfg.Log.Debug("job: "+msg, "job", jobID)
}

// Bandwidth returns the measured download speed in bytes per second (a rolling average of recent downloads), or 0
// before anything has been measured. Use it for stowplan.Config.Bandwidth.
func (p *Pipeline) Bandwidth() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return int64(p.bwBytes)
}

// measure folds a finished download into the rolling bandwidth average.
func (p *Pipeline) measure(bytes int64, d time.Duration) {
	if bytes < 10_000_000 || d < time.Second {
		return
	}
	rate := float64(bytes) / d.Seconds()
	p.mu.Lock()
	if p.bwBytes == 0 {
		p.bwBytes = rate
	} else {
		p.bwBytes = 0.7*p.bwBytes + 0.3*rate
	}
	bw := p.bwBytes
	p.mu.Unlock()
	_ = p.cfg.DB.PutKV(context.Background(), kvBandwidth, bw)
}
