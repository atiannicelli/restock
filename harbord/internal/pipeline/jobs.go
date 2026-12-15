package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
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

// jobDoc is a job as stored: the API object plus daemon-only state under "_internal", so reading the document as a
// model.Job works.
type jobDoc struct {
	model.Job
	Internal jobState `json:"_internal"`
}

// jobState is what an interrupted job needs to resume.
type jobState struct {
	Priority int  `json:"priority"`
	Force    bool `json:"force,omitempty"`
	// Target of the job: the variant, parameters and dock the new version is stowed with.
	Variant    string       `json:"variant,omitempty"`
	Params     model.Params `json:"params,omitempty"`
	DockID     string       `json:"dock_id,omitempty"`
	FromDockID string       `json:"from_dock_id,omitempty"`
	// ExpectBytes is the expected download size, for the large/small download slot.
	ExpectBytes int64 `json:"expect_bytes,omitempty"`
	// Version is what check found; persisted so a resumed job doesn't check again.
	Version *core.Version `json:"version,omitempty"`
	// NeedBytes is the space stow plan reserved on the dock (download plus work space and the stored copy).
	NeedBytes   int64                 `json:"need_bytes,omitempty"`
	Downloaded  int64                 `json:"downloaded,omitempty"`
	ContentHash string                `json:"content_hash,omitempty"`
	Files       []docks.InventoryFile `json:"files,omitempty"`
	Built       bool                  `json:"built,omitempty"`
	Changed     bool                  `json:"changed,omitempty"`
	// NoSpace marks a job skipped because the dock couldn't hold the new version.
	NoSpace bool `json:"no_space,omitempty"`
	// Swap is the activation record, written before anything moves so a crash or a failed health check can be
	// rolled back and a resumed job can finish the swap.
	Swap *swap `json:"swap,omitempty"`
}

// served is everything activation changes on an entry, before or after the swap.
type served struct {
	DockID          string                `json:"dock_id"`
	Path            string                `json:"path,omitempty"`
	Files           []string              `json:"files,omitempty"`
	Meta            map[string]string     `json:"meta,omitempty"`
	Version         *string               `json:"version"`
	Bytes           *int64                `json:"bytes"`
	ManifestVersion string                `json:"manifest_version,omitempty"`
	ContentHash     string                `json:"content_hash,omitempty"`
	Variant         string                `json:"variant"`
	Params          model.Params          `json:"params,omitempty"`
	Title           string                `json:"title"`
	Inventory       *docks.InventoryEntry `json:"inventory,omitempty"`
}

type swap struct {
	Prev served `json:"prev"`
	Next served `json:"next"`
	// Staged is the absolute path the new version is renamed from ("" for external stores and moves done).
	Staged string `json:"staged,omitempty"`
}

var errUnchanged = scheduler.ErrUnchanged

// notFound is returned for unknown store entries; it matches both problem.From (404) and store.ErrNotFound.
type notFound struct{ p *problem.Error }

func (e notFound) Error() string   { return e.p.Error() }
func (e notFound) Unwrap() []error { return []error{e.p, store.ErrNotFound} }

func errNoEntry() error { return notFound{problem.NotFound("No such store entry.")} }

func cloneJob(j model.Job) model.Job {
	j.Phases = append([]model.JobPhaseState(nil), j.Phases...)
	return j
}

func cloneDoc(d jobDoc) jobDoc {
	d.Job = cloneJob(d.Job)
	if d.Internal.Files != nil {
		d.Internal.Files = append([]docks.InventoryFile(nil), d.Internal.Files...)
	}
	if d.Internal.Swap != nil {
		s := *d.Internal.Swap
		d.Internal.Swap = &s
	}
	return d
}

// save persists the job and, when typ is set, publishes it.
func (p *Pipeline) save(ctx context.Context, h *handle, typ string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p.mu.Lock()
	d := cloneDoc(h.doc)
	p.mu.Unlock()
	if err := p.cfg.DB.Put(context.WithoutCancel(ctx), store.KindJob, d.ID, d); err != nil {
		p.cfg.Log.Error("pipeline: save job", "job", d.ID, "err", err)
	}
	if typ != "" {
		p.publish(typ, d.Job)
	}
}

// update mutates the job under the lock, then saves and publishes it as job.state.
func (p *Pipeline) update(h *handle, fn func(d *jobDoc)) {
	p.mu.Lock()
	fn(&h.doc)
	p.mu.Unlock()
	p.save(context.Background(), h, events.JobState)
}

func (p *Pipeline) getEntry(ctx context.Context, id string) (*model.StoreEntry, error) {
	var e model.StoreEntry
	if err := p.cfg.DB.Get(ctx, store.KindStore, id, &e); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errNoEntry()
		}
		return nil, err
	}
	return &e, nil
}

// UpdateEntry applies fn to the stored entry and saves it, publishing stow.updated. Updates are serialised, so fn
// sees the latest copy. fn may return scheduler.ErrUnchanged to skip the write.
func (p *Pipeline) UpdateEntry(ctx context.Context, storeID string, fn func(*model.StoreEntry) error) (*model.StoreEntry, error) {
	p.entryMu.Lock()
	defer p.entryMu.Unlock()
	e, err := p.getEntry(ctx, storeID)
	if err != nil {
		return nil, err
	}
	if err := fn(e); err != nil {
		if errors.Is(err, errUnchanged) {
			return e, nil
		}
		return nil, err
	}
	if e.Params == nil {
		e.Params = model.Params{}
	}
	if err := p.cfg.DB.Put(context.WithoutCancel(ctx), store.KindStore, e.ID, e); err != nil {
		return nil, err
	}
	p.publish(events.StoreUpdated, *e)
	return e, nil
}

func phasesFor(kind string) []string {
	switch kind {
	case model.JobVerify:
		return []string{model.PhaseVerify}
	case model.JobRemove:
		return []string{model.PhaseCleanup}
	case model.JobMove:
		return []string{model.PhaseStowPlan, model.PhaseDownload, model.PhaseVerify, model.PhaseActivate, model.PhaseHealth, model.PhaseCleanup}
	}
	return model.AllPhases
}

type enqueueOpts struct {
	kind, trigger string
	priority      int
	force         bool
	stowPlanID    *string
	variant       string
	params        model.Params
	dockID        string
	expect        int64
	// replace cancels the entry's queued or running jobs instead of refusing.
	replace bool
}

func (p *Pipeline) conflict(jobID string) error {
	return problem.Conflict("job_already_running", "This store entry already has a queued or running job.").With("job_id", jobID)
}

// activeFor returns the entry's queued or running job.
func (p *Pipeline) activeForLocked(storeID string) *handle {
	var found *handle
	for _, h := range p.jobs {
		if h.doc.StoreID == storeID && (found == nil || h.doc.ID < found.doc.ID) {
			if h.doc.State == model.JobRunning {
				return h
			}
			found = h
		}
	}
	return found
}

// enqueue creates a queued job for an existing entry and points the entry at it.
func (p *Pipeline) enqueue(ctx context.Context, e *model.StoreEntry, o enqueueOpts) (*model.Job, error) {
	now := p.now()
	if o.variant == "" {
		o.variant = e.Variant
	}
	if o.params == nil {
		o.params = e.Params
	}
	if o.dockID == "" {
		o.dockID = e.DockID
	}
	if o.expect <= 0 {
		o.expect = p.expectBytes(e, o.variant)
	}
	d := jobDoc{Job: model.Job{
		ID: ids.New(ids.Job), StoreID: e.ID, SupplyID: e.SupplyID, Title: e.Title, Kind: o.kind, Trigger: o.trigger,
		State: model.JobQueued, Attempt: 1, FromVersion: e.Version, StowPlanID: o.stowPlanID, CreatedAt: now,
	}, Internal: jobState{Priority: o.priority, Force: o.force, Variant: o.variant, Params: o.params, DockID: o.dockID,
		ExpectBytes: o.expect}}
	if o.kind == model.JobMove {
		d.Internal.FromDockID = e.DockID
	}
	if o.kind == model.JobVerify || o.kind == model.JobMove || o.kind == model.JobRemove {
		d.ToVersion = e.Version
	}
	for _, ph := range phasesFor(o.kind) {
		d.Phases = append(d.Phases, model.JobPhaseState{Phase: ph, State: "pending"})
	}
	h := &handle{doc: d}

	p.mu.Lock()
	if cur := p.activeForLocked(e.ID); cur != nil && !o.replace {
		id := cur.doc.ID
		p.mu.Unlock()
		return nil, p.conflict(id)
	}
	p.jobs[d.ID] = h
	p.mu.Unlock()
	if o.replace {
		p.cancelOthers(ctx, e.ID, d.ID)
	}
	p.save(ctx, h, events.JobState)
	jobID := d.ID
	_, err := p.UpdateEntry(ctx, e.ID, func(x *model.StoreEntry) error {
		x.CurrentJobID = &jobID
		if o.kind == model.JobRemove {
			x.State = model.StoreRemoving
		}
		return nil
	})
	if err != nil {
		p.mu.Lock()
		delete(p.jobs, d.ID)
		p.mu.Unlock()
		p.update(h, func(d *jobDoc) {
			d.State, d.FinishedAt, d.Error = model.JobFailed, model.Ptr(p.now()), model.ProblemFrom(err)
		})
		return nil, err
	}
	p.logf(d.ID, "info", "Queued %s of %s (%s).", o.kind, e.Title, o.trigger)
	p.dispatch(context.WithoutCancel(ctx))
	p.kick()
	p.publishQueue()
	p.mu.Lock()
	j := cloneJob(h.doc.Job)
	p.mu.Unlock()
	return &j, nil
}

// cancelOthers cancels the entry's other jobs (a stow plan replacing what an entry is doing).
func (p *Pipeline) cancelOthers(ctx context.Context, storeID, keep string) {
	p.mu.Lock()
	var ids []string
	for id, h := range p.jobs {
		if h.doc.StoreID == storeID && id != keep {
			ids = append(ids, id)
		}
	}
	p.mu.Unlock()
	for _, id := range ids {
		_, _ = p.CancelJob(ctx, id)
	}
}

// expectBytes guesses a job's download size before check, for the download slot.
func (p *Pipeline) expectBytes(e *model.StoreEntry, variant string) int64 {
	if it := p.item(e.SupplyID); it != nil {
		if v, err := it.Variant(variant); err == nil && v.ApproxBytes > 0 {
			return v.ApproxBytes
		}
	}
	if e.Bytes != nil {
		return *e.Bytes
	}
	return 0
}

func (p *Pipeline) resupplyKind(e *model.StoreEntry) string {
	if e.Version == nil {
		return model.JobStow
	}
	return model.JobResupply
}

func (p *Pipeline) needItem(e *model.StoreEntry) error {
	if p.item(e.SupplyID) == nil {
		return problem.New(422, "item_not_available", "The manifest no longer has this item.")
	}
	return nil
}

// Snug Harbor queues a manual resupply (or first stow) at the front of the queue, ignoring the schedule window. With
// force, it downloads even when the source version hasn't changed.
func (p *Pipeline) Resupply(ctx context.Context, storeID string, force bool) (*model.Job, error) {
	e, err := p.getEntry(ctx, storeID)
	if err != nil {
		return nil, err
	}
	if e.CurrentJobID != nil {
		if err := p.checkActive(e); err != nil {
			return nil, err
		}
	}
	if err := p.needItem(e); err != nil {
		return nil, err
	}
	return p.enqueue(ctx, e, enqueueOpts{kind: p.resupplyKind(e), trigger: model.TriggerManual, priority: prioManual, force: force})
}

// checkActive returns job_already_running when the entry's current job is still queued or running.
func (p *Pipeline) checkActive(e *model.StoreEntry) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h := p.activeForLocked(e.ID); h != nil {
		return p.conflict(h.doc.ID)
	}
	return nil
}

// EnqueueScheduled queues a resupply for an entry the scheduler found due (trigger schedule or catch_up).
func (p *Pipeline) EnqueueScheduled(ctx context.Context, storeID, trigger string) (*model.Job, error) {
	e, err := p.getEntry(ctx, storeID)
	if err != nil {
		return nil, err
	}
	if err := p.needItem(e); err != nil {
		return nil, err
	}
	return p.enqueue(ctx, e, enqueueOpts{kind: p.resupplyKind(e), trigger: trigger, priority: prioSchedule})
}

// Verify queues a re-check of the active version's files, without downloading.
func (p *Pipeline) Verify(ctx context.Context, storeID string) (*model.Job, error) {
	e, err := p.getEntry(ctx, storeID)
	if err != nil {
		return nil, err
	}
	return p.enqueue(ctx, e, enqueueOpts{kind: model.JobVerify, trigger: model.TriggerManual, priority: prioManual})
}

// Remove queues the removal of an entry: stop serving it, delete its files and forget it. A queued or running job
// for the entry is cancelled first.
func (p *Pipeline) Remove(ctx context.Context, storeID string) (*model.Job, error) {
	e, err := p.getEntry(ctx, storeID)
	if err != nil {
		return nil, err
	}
	return p.enqueue(ctx, e, enqueueOpts{kind: model.JobRemove, trigger: model.TriggerManual, priority: prioManual, replace: true})
}

// CancelJob cancels a queued or running job. A queued job ends at once; a running one stops at its next
// cancellation point, deletes its staging folder and leaves the previous version live. Removals that have started
// can't be cancelled and are returned unchanged.
func (p *Pipeline) CancelJob(ctx context.Context, jobID string) (*model.Job, error) {
	p.mu.Lock()
	h, ok := p.jobs[jobID]
	if !ok {
		p.mu.Unlock()
		var d jobDoc
		if err := p.cfg.DB.Get(ctx, store.KindJob, jobID, &d); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, problem.NotFound("No such job.")
			}
			return nil, err
		}
		if d.State == model.JobQueued || d.State == model.JobRunning {
			// Loaded from an earlier run but not yet picked up by Run.
			return nil, problem.Conflict("job_finished", "The job isn't active in this daemon yet; try again shortly.")
		}
		return nil, problem.Conflict("job_finished", "The job has already ended.")
	}
	if h.doc.State == model.JobQueued {
		delete(p.jobs, jobID)
		h.doc.ResultMessage = model.Ptr("Cancelled before it started.")
		p.mu.Unlock()
		p.finish(h, model.JobCancelled, nil)
		j := h.snapshot(p)
		return &j, nil
	}
	if h.doc.Kind != model.JobRemove {
		h.cancelReq = true
		if !h.activating && h.cancel != nil {
			h.cancel()
		}
	}
	p.signalLocked()
	j := cloneJob(h.doc.Job)
	p.mu.Unlock()
	p.logf(jobID, "info", "Cancel requested.")
	return &j, nil
}

func (h *handle) snapshot(p *Pipeline) model.Job {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneJob(h.doc.Job)
}

// ApplyStowPlan carries out an applied stow plan: removals first, then changes and moves, then additions. It returns the
// queued jobs. It satisfies stowplan.Applier.
func (p *Pipeline) ApplyStowPlan(ctx context.Context, stowPlan *model.StowPlan) ([]model.Job, error) {
	var jobs []model.Job
	order := []string{"remove", "change", "move", "add"}
	stowPlanID := stowPlan.ID
	for _, op := range order {
		for _, c := range stowPlan.Changes {
			if c.Change.Op != op {
				continue
			}
			j, err := p.applyChange(ctx, &stowPlanID, c)
			if err != nil {
				return jobs, fmt.Errorf("apply %s %s: %w", c.Change.Op, firstNonEmpty(c.Change.StoreID, c.SupplyID), err)
			}
			if j != nil {
				jobs = append(jobs, *j)
			}
		}
	}
	return jobs, nil
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func (p *Pipeline) applyChange(ctx context.Context, stowPlanID *string, c model.PlannedChange) (*model.Job, error) {
	ch := c.Change
	switch ch.Op {
	case "remove":
		return p.Remove(ctx, ch.StoreID)
	case "move":
		e, err := p.getEntry(ctx, ch.StoreID)
		if err != nil {
			return nil, err
		}
		vol := firstNonEmpty(ch.DockID, c.DockID)
		if vol == "" || vol == e.DockID {
			return nil, nil
		}
		return p.enqueue(ctx, e, enqueueOpts{kind: model.JobMove, trigger: model.TriggerStowPlan, priority: prioStowPlan, stowPlanID: stowPlanID,
			dockID: vol, replace: true})
	case "change":
		it := (*manifest.Supply)(nil)
		e, err := p.UpdateEntry(ctx, ch.StoreID, func(e *model.StoreEntry) error {
			it = p.item(e.SupplyID)
			if ch.Schedule == nil {
				return errUnchanged
			}
			sc := *ch.Schedule
			e.Internal.UserSchedule = &sc
			scheduler.Reschedule(e, it, p.cfg.Settings(), p.now(), p.cfg.Location, false)
			return nil
		})
		if err != nil {
			return nil, err
		}
		variant := firstNonEmpty(ch.Variant, c.Variant, e.Variant)
		params := e.Params
		if ch.Params != nil {
			params = withDefaults(it, ch.Params)
		}
		if variant == e.Variant && sameParams(params, e.Params) {
			return nil, nil
		}
		return p.enqueue(ctx, e, enqueueOpts{kind: p.resupplyKind(e), trigger: model.TriggerStowPlan, priority: prioStowPlan, stowPlanID: stowPlanID,
			variant: variant, params: params, expect: c.Resolution.DownloadBytes, replace: true})
	case "add":
		it := p.item(c.SupplyID)
		if it == nil {
			return nil, problem.New(422, "item_not_available", "The manifest has no item "+c.SupplyID+".")
		}
		e := p.newEntry(it, c)
		if err := p.cfg.DB.Put(ctx, store.KindStore, e.ID, e); err != nil {
			return nil, err
		}
		p.publish(events.StoreUpdated, *e)
		return p.enqueue(ctx, e, enqueueOpts{kind: model.JobStow, trigger: model.TriggerStowPlan, priority: prioStowPlan, stowPlanID: stowPlanID,
			expect: c.Resolution.DownloadBytes})
	}
	return nil, problem.BadRequest("Unknown stow plan change " + ch.Op + ".")
}

// newEntry builds the pending entry for a planned addition.
func (p *Pipeline) newEntry(it *manifest.Supply, c model.PlannedChange) *model.StoreEntry {
	params := withDefaults(it, c.Change.Params)
	variant := firstNonEmpty(c.Variant, c.Change.Variant, it.DefaultVariant)
	e := &model.StoreEntry{
		ID: ids.New(ids.Stores), SupplyID: it.ID, Title: stowplan.EntryTitle(it, params), Category: it.Category,
		Variant: variant, Params: params, DockID: firstNonEmpty(c.DockID, c.Change.DockID), State: model.StorePending,
		Freshness: scheduler.Unknown, LicenceReview: it.Licence.Review, AddedAt: p.now(),
	}
	if c.Change.Schedule != nil {
		sc := *c.Change.Schedule
		e.Internal.UserSchedule = &sc
	}
	if c.Resolution.StoredBytes > 0 {
		e.Internal.Meta = map[string]string{stowplan.PlannedBytesKey: fmt.Sprint(c.Resolution.StoredBytes)}
	}
	e.Schedule = scheduler.Effective(e, it, p.cfg.Settings())
	return e
}

// withDefaults fills in the manifest defaults of parameters the user left out.
func withDefaults(it *manifest.Supply, params model.Params) model.Params {
	out := model.Params{}
	for k, v := range params {
		out[k] = v
	}
	if it != nil {
		for _, prm := range it.Params {
			if _, ok := out[prm.Name]; !ok && prm.Default != nil {
				out[prm.Name] = prm.Default
			}
		}
	}
	return out
}

func sameParams(a, b model.Params) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || fmt.Sprint(v) != fmt.Sprint(w) {
			return false
		}
	}
	return true
}

// finish ends a job: it records the result, logbook and entry state, reschedules the entry and raises or resolves
// alerts. The handle must already be out of p.jobs or still in it; finish removes it.
func (p *Pipeline) finish(h *handle, state string, cause error) {
	now := p.now()
	p.mu.Lock()
	delete(p.jobs, h.doc.ID)
	p.releaseAllLocked(h)
	d := &h.doc
	d.State, d.FinishedAt, d.WaitingReason = state, &now, nil
	if cause != nil {
		d.Error = model.ProblemFrom(cause)
		if d.ResultMessage == nil {
			d.ResultMessage = model.Ptr(d.Error.Title + ": " + d.Error.Detail)
			if d.Error.Detail == "" {
				d.ResultMessage = model.Ptr(d.Error.Title)
			}
		}
	}
	for i := range d.Phases {
		switch {
		case d.Phases[i].State == "running" && state == model.JobSucceeded:
			d.Phases[i].State, d.Phases[i].FinishedAt = "done", &now
		case d.Phases[i].State == "running" && state == model.JobSkipped:
			d.Phases[i].State, d.Phases[i].FinishedAt = "done", &now
		case d.Phases[i].State == "running":
			d.Phases[i].State, d.Phases[i].FinishedAt = "failed", &now
		case d.Phases[i].State == "pending" && (state == model.JobSucceeded || state == model.JobSkipped):
			d.Phases[i].State = "skipped"
		}
	}
	if state == model.JobSucceeded {
		f := 1.0
		d.Progress.Fraction = &f
		d.Progress.RateBps, d.Progress.EtaSeconds = nil, nil
	}
	doc := cloneDoc(*d)
	p.signalLocked()
	p.mu.Unlock()
	p.save(context.Background(), h, events.JobState)

	msg := ""
	if doc.ResultMessage != nil {
		msg = *doc.ResultMessage
	}
	p.logf(doc.ID, levelFor(state), "Job %s. %s", state, msg)
	ctx := context.Background()
	if doc.Kind != model.JobRemove || state != model.JobSucceeded {
		p.writeLogbook(ctx, doc)
		p.settleEntry(ctx, doc, cause)
	}
	// Serving was left alone while the job ran; catch up with dock changes and versions it didn't activate.
	p.reconcileEntry(ctx, doc.StoreID)
	p.alertsFor(ctx, doc, cause)
	p.publishQueue()
	p.kick()
}

func levelFor(state string) string {
	switch state {
	case model.JobFailed:
		return "error"
	case model.JobSkipped, model.JobCancelled:
		return "warn"
	}
	return "info"
}

func (p *Pipeline) writeLogbook(ctx context.Context, d jobDoc) {
	started := d.CreatedAt
	if d.StartedAt != nil {
		started = *d.StartedAt
	}
	ev := model.LogbookEvent{JobID: d.ID, Kind: d.Kind, Trigger: d.Trigger, Result: d.State, Changed: d.Internal.Changed,
		FromVersion: d.FromVersion, ToVersion: d.ToVersion, DownloadedBytes: d.Internal.Downloaded, StartedAt: started,
		FinishedAt: *d.FinishedAt, Message: d.ResultMessage}
	if err := p.cfg.DB.Put(ctx, store.KindLogbook, d.StoreID+"/"+d.ID, ev); err != nil {
		p.cfg.Log.Error("pipeline: logbook", "job", d.ID, "err", err)
	}
}

// settleEntry updates the entry after its job ended.
func (p *Pipeline) settleEntry(ctx context.Context, d jobDoc, cause error) {
	_, err := p.UpdateEntry(ctx, d.StoreID, func(e *model.StoreEntry) error {
		if e.CurrentJobID != nil && *e.CurrentJobID == d.ID {
			e.CurrentJobID, e.WaitingReason = nil, nil
		} else if e.CurrentJobID != nil {
			// A newer job owns the entry now (a stow plan replaced this one).
			return errUnchanged
		}
		now := p.now()
		resupply := d.Kind == model.JobStow || d.Kind == model.JobResupply
		switch d.State {
		case model.JobSucceeded:
			e.State, e.LastResult, e.LastError = model.StoreReady, model.Ptr("succeeded"), nil
			e.Served = e.Version != nil
			if d.Internal.Changed && resupply {
				e.LastResuppliedAt = &now
			}
		case model.JobFailed:
			e.LastResult, e.LastError = model.Ptr("failed"), model.ProblemFrom(cause)
			if e.LastError == nil {
				e.LastError = d.Error
			}
			if e.Version != nil {
				e.State = model.StoreReady
			} else {
				e.State = model.StoreFailed
			}
		case model.JobSkipped:
			e.LastResult = model.Ptr("skipped")
			e.State = settledState(e)
		case model.JobCancelled:
			e.State = settledState(e)
			if e.State == model.StoreFailed && e.Version == nil {
				e.State = model.StorePending
			}
		}
		if resupply && d.State != model.JobCancelled {
			scheduler.Reschedule(e, p.item(e.SupplyID), p.cfg.Settings(), p.now(), p.cfg.Location, d.State == model.JobFailed)
		}
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		p.cfg.Log.Error("pipeline: settle entry", "stores", d.StoreID, "err", err)
	}
}

func (p *Pipeline) alertsFor(ctx context.Context, d jobDoc, cause error) {
	if p.cfg.Alerts == nil {
		return
	}
	subj := model.Subject{StoreID: d.StoreID, SupplyID: d.SupplyID}
	switch d.State {
	case model.JobSucceeded:
		p.cfg.Alerts.Resolve(ctx, alerts.ResupplyFailed, subj)
		if d.Kind == model.JobStow || d.Kind == model.JobResupply || d.Kind == model.JobRemove {
			p.cfg.Alerts.Resolve(ctx, alerts.ResupplySkippedSpace, subj)
		}
	case model.JobFailed:
		title := "Snug Harbor failed: " + d.Title
		switch d.Kind {
		case model.JobStow:
			title = "Couldn't stow " + d.Title
		case model.JobVerify:
			title = "Verification failed: " + d.Title
		case model.JobMove:
			title = "Couldn't move " + d.Title
		case model.JobRemove:
			title = "Couldn't remove " + d.Title
		}
		msg := "The previous version is still being served."
		if d.FromVersion == nil {
			msg = "Nothing is being served for it yet."
		}
		if d.Error != nil {
			msg = strings.TrimSpace(d.Error.Detail + " " + msg)
		}
		p.cfg.Alerts.Raise(ctx, alerts.ResupplyFailed, alerts.Warning, title, msg, subj)
	case model.JobSkipped:
		if d.Internal.NoSpace {
			msg := ""
			if d.ResultMessage != nil {
				msg = *d.ResultMessage
			}
			p.cfg.Alerts.Raise(ctx, alerts.ResupplySkippedSpace, alerts.Warning, "Not enough space to resupply "+d.Title, msg, subj)
		}
	}
}
