package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/preflight"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/volumes"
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
	// Target of the job: the variant, parameters and volume the new version is stocked with.
	Variant      string       `json:"variant,omitempty"`
	Params       model.Params `json:"params,omitempty"`
	VolumeID     string       `json:"volume_id,omitempty"`
	FromVolumeID string       `json:"from_volume_id,omitempty"`
	// ExpectBytes is the expected download size, for the large/small download slot.
	ExpectBytes int64 `json:"expect_bytes,omitempty"`
	// Version is what check found; persisted so a resumed job doesn't check again.
	Version *core.Version `json:"version,omitempty"`
	// NeedBytes is the space preflight reserved on the volume (download plus work space and the stored copy).
	NeedBytes   int64                   `json:"need_bytes,omitempty"`
	Downloaded  int64                   `json:"downloaded,omitempty"`
	ContentHash string                  `json:"content_hash,omitempty"`
	Files       []volumes.InventoryFile `json:"files,omitempty"`
	Built       bool                    `json:"built,omitempty"`
	Changed     bool                    `json:"changed,omitempty"`
	// NoSpace marks a job skipped because the volume couldn't hold the new version.
	NoSpace bool `json:"no_space,omitempty"`
	// Swap is the activation record, written before anything moves so a crash or a failed health check can be
	// rolled back and a resumed job can finish the swap.
	Swap *swap `json:"swap,omitempty"`
}

// served is everything activation changes on an entry, before or after the swap.
type served struct {
	VolumeID       string                  `json:"volume_id"`
	Path           string                  `json:"path,omitempty"`
	Files          []string                `json:"files,omitempty"`
	Meta           map[string]string       `json:"meta,omitempty"`
	Version        *string                 `json:"version"`
	Bytes          *int64                  `json:"bytes"`
	CatalogVersion string                  `json:"catalog_version,omitempty"`
	ContentHash    string                  `json:"content_hash,omitempty"`
	Variant        string                  `json:"variant"`
	Params         model.Params            `json:"params,omitempty"`
	Title          string                  `json:"title"`
	Inventory      *volumes.InventoryEntry `json:"inventory,omitempty"`
}

type swap struct {
	Prev served `json:"prev"`
	Next served `json:"next"`
	// Staged is the absolute path the new version is renamed from ("" for external stores and moves done).
	Staged string `json:"staged,omitempty"`
}

var errUnchanged = scheduler.ErrUnchanged

// notFound is returned for unknown stock entries; it matches both problem.From (404) and store.ErrNotFound.
type notFound struct{ p *problem.Error }

func (e notFound) Error() string   { return e.p.Error() }
func (e notFound) Unwrap() []error { return []error{e.p, store.ErrNotFound} }

func errNoEntry() error { return notFound{problem.NotFound("No such stock entry.")} }

func cloneJob(j model.Job) model.Job {
	j.Phases = append([]model.JobPhaseState(nil), j.Phases...)
	return j
}

func cloneDoc(d jobDoc) jobDoc {
	d.Job = cloneJob(d.Job)
	if d.Internal.Files != nil {
		d.Internal.Files = append([]volumes.InventoryFile(nil), d.Internal.Files...)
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

func (p *Pipeline) getEntry(ctx context.Context, id string) (*model.StockEntry, error) {
	var e model.StockEntry
	if err := p.cfg.DB.Get(ctx, store.KindStock, id, &e); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errNoEntry()
		}
		return nil, err
	}
	return &e, nil
}

// UpdateEntry applies fn to the stored entry and saves it, publishing stock.updated. Updates are serialised, so fn
// sees the latest copy. fn may return scheduler.ErrUnchanged to skip the write.
func (p *Pipeline) UpdateEntry(ctx context.Context, stockID string, fn func(*model.StockEntry) error) (*model.StockEntry, error) {
	p.entryMu.Lock()
	defer p.entryMu.Unlock()
	e, err := p.getEntry(ctx, stockID)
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
	if err := p.cfg.DB.Put(context.WithoutCancel(ctx), store.KindStock, e.ID, e); err != nil {
		return nil, err
	}
	p.publish(events.StockUpdated, *e)
	return e, nil
}

func phasesFor(kind string) []string {
	switch kind {
	case model.JobVerify:
		return []string{model.PhaseVerify}
	case model.JobRemove:
		return []string{model.PhaseCleanup}
	case model.JobMove:
		return []string{model.PhasePreflight, model.PhaseDownload, model.PhaseVerify, model.PhaseActivate, model.PhaseHealth, model.PhaseCleanup}
	}
	return model.AllPhases
}

type enqueueOpts struct {
	kind, trigger string
	priority      int
	force         bool
	planID        *string
	variant       string
	params        model.Params
	volumeID      string
	expect        int64
	// replace cancels the entry's queued or running jobs instead of refusing.
	replace bool
}

func (p *Pipeline) conflict(jobID string) error {
	return problem.Conflict("job_already_running", "This stock entry already has a queued or running job.").With("job_id", jobID)
}

// activeFor returns the entry's queued or running job.
func (p *Pipeline) activeForLocked(stockID string) *handle {
	var found *handle
	for _, h := range p.jobs {
		if h.doc.StockID == stockID && (found == nil || h.doc.ID < found.doc.ID) {
			if h.doc.State == model.JobRunning {
				return h
			}
			found = h
		}
	}
	return found
}

// enqueue creates a queued job for an existing entry and points the entry at it.
func (p *Pipeline) enqueue(ctx context.Context, e *model.StockEntry, o enqueueOpts) (*model.Job, error) {
	now := p.now()
	if o.variant == "" {
		o.variant = e.Variant
	}
	if o.params == nil {
		o.params = e.Params
	}
	if o.volumeID == "" {
		o.volumeID = e.VolumeID
	}
	if o.expect <= 0 {
		o.expect = p.expectBytes(e, o.variant)
	}
	d := jobDoc{Job: model.Job{
		ID: ids.New(ids.Job), StockID: e.ID, ItemID: e.ItemID, Title: e.Title, Kind: o.kind, Trigger: o.trigger,
		State: model.JobQueued, Attempt: 1, FromVersion: e.Version, PlanID: o.planID, CreatedAt: now,
	}, Internal: jobState{Priority: o.priority, Force: o.force, Variant: o.variant, Params: o.params, VolumeID: o.volumeID,
		ExpectBytes: o.expect}}
	if o.kind == model.JobMove {
		d.Internal.FromVolumeID = e.VolumeID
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
	_, err := p.UpdateEntry(ctx, e.ID, func(x *model.StockEntry) error {
		x.CurrentJobID = &jobID
		if o.kind == model.JobRemove {
			x.State = model.StockRemoving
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

// cancelOthers cancels the entry's other jobs (a plan replacing what an entry is doing).
func (p *Pipeline) cancelOthers(ctx context.Context, stockID, keep string) {
	p.mu.Lock()
	var ids []string
	for id, h := range p.jobs {
		if h.doc.StockID == stockID && id != keep {
			ids = append(ids, id)
		}
	}
	p.mu.Unlock()
	for _, id := range ids {
		_, _ = p.CancelJob(ctx, id)
	}
}

// expectBytes guesses a job's download size before check, for the download slot.
func (p *Pipeline) expectBytes(e *model.StockEntry, variant string) int64 {
	if it := p.item(e.ItemID); it != nil {
		if v, err := it.Variant(variant); err == nil && v.ApproxBytes > 0 {
			return v.ApproxBytes
		}
	}
	if e.Bytes != nil {
		return *e.Bytes
	}
	return 0
}

func (p *Pipeline) restockKind(e *model.StockEntry) string {
	if e.Version == nil {
		return model.JobStock
	}
	return model.JobRestock
}

func (p *Pipeline) needItem(e *model.StockEntry) error {
	if p.item(e.ItemID) == nil {
		return problem.New(422, "item_not_available", "The catalog no longer has this item.")
	}
	return nil
}

// Snug Harbor queues a manual restock (or first stock) at the front of the queue, ignoring the schedule window. With
// force, it downloads even when the source version hasn't changed.
func (p *Pipeline) Restock(ctx context.Context, stockID string, force bool) (*model.Job, error) {
	e, err := p.getEntry(ctx, stockID)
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
	return p.enqueue(ctx, e, enqueueOpts{kind: p.restockKind(e), trigger: model.TriggerManual, priority: prioManual, force: force})
}

// checkActive returns job_already_running when the entry's current job is still queued or running.
func (p *Pipeline) checkActive(e *model.StockEntry) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h := p.activeForLocked(e.ID); h != nil {
		return p.conflict(h.doc.ID)
	}
	return nil
}

// EnqueueScheduled queues a restock for an entry the scheduler found due (trigger schedule or catch_up).
func (p *Pipeline) EnqueueScheduled(ctx context.Context, stockID, trigger string) (*model.Job, error) {
	e, err := p.getEntry(ctx, stockID)
	if err != nil {
		return nil, err
	}
	if err := p.needItem(e); err != nil {
		return nil, err
	}
	return p.enqueue(ctx, e, enqueueOpts{kind: p.restockKind(e), trigger: trigger, priority: prioSchedule})
}

// Verify queues a re-check of the active version's files, without downloading.
func (p *Pipeline) Verify(ctx context.Context, stockID string) (*model.Job, error) {
	e, err := p.getEntry(ctx, stockID)
	if err != nil {
		return nil, err
	}
	return p.enqueue(ctx, e, enqueueOpts{kind: model.JobVerify, trigger: model.TriggerManual, priority: prioManual})
}

// Remove queues the removal of an entry: stop serving it, delete its files and forget it. A queued or running job
// for the entry is cancelled first.
func (p *Pipeline) Remove(ctx context.Context, stockID string) (*model.Job, error) {
	e, err := p.getEntry(ctx, stockID)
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

// ApplyPlan carries out an applied plan: removals first, then changes and moves, then additions. It returns the
// queued jobs. It satisfies preflight.Applier.
func (p *Pipeline) ApplyPlan(ctx context.Context, plan *model.Plan) ([]model.Job, error) {
	var jobs []model.Job
	order := []string{"remove", "change", "move", "add"}
	planID := plan.ID
	for _, op := range order {
		for _, c := range plan.Changes {
			if c.Change.Op != op {
				continue
			}
			j, err := p.applyChange(ctx, &planID, c)
			if err != nil {
				return jobs, fmt.Errorf("apply %s %s: %w", c.Change.Op, firstNonEmpty(c.Change.StockID, c.ItemID), err)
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

func (p *Pipeline) applyChange(ctx context.Context, planID *string, c model.PlannedChange) (*model.Job, error) {
	ch := c.Change
	switch ch.Op {
	case "remove":
		return p.Remove(ctx, ch.StockID)
	case "move":
		e, err := p.getEntry(ctx, ch.StockID)
		if err != nil {
			return nil, err
		}
		vol := firstNonEmpty(ch.VolumeID, c.VolumeID)
		if vol == "" || vol == e.VolumeID {
			return nil, nil
		}
		return p.enqueue(ctx, e, enqueueOpts{kind: model.JobMove, trigger: model.TriggerPlan, priority: prioPlan, planID: planID,
			volumeID: vol, replace: true})
	case "change":
		it := (*catalog.Item)(nil)
		e, err := p.UpdateEntry(ctx, ch.StockID, func(e *model.StockEntry) error {
			it = p.item(e.ItemID)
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
		return p.enqueue(ctx, e, enqueueOpts{kind: p.restockKind(e), trigger: model.TriggerPlan, priority: prioPlan, planID: planID,
			variant: variant, params: params, expect: c.Resolution.DownloadBytes, replace: true})
	case "add":
		it := p.item(c.ItemID)
		if it == nil {
			return nil, problem.New(422, "item_not_available", "The catalog has no item "+c.ItemID+".")
		}
		e := p.newEntry(it, c)
		if err := p.cfg.DB.Put(ctx, store.KindStock, e.ID, e); err != nil {
			return nil, err
		}
		p.publish(events.StockUpdated, *e)
		return p.enqueue(ctx, e, enqueueOpts{kind: model.JobStock, trigger: model.TriggerPlan, priority: prioPlan, planID: planID,
			expect: c.Resolution.DownloadBytes})
	}
	return nil, problem.BadRequest("Unknown plan change " + ch.Op + ".")
}

// newEntry builds the pending entry for a planned addition.
func (p *Pipeline) newEntry(it *catalog.Item, c model.PlannedChange) *model.StockEntry {
	params := withDefaults(it, c.Change.Params)
	variant := firstNonEmpty(c.Variant, c.Change.Variant, it.DefaultVariant)
	e := &model.StockEntry{
		ID: ids.New(ids.Stock), ItemID: it.ID, Title: preflight.EntryTitle(it, params), Category: it.Category,
		Variant: variant, Params: params, VolumeID: firstNonEmpty(c.VolumeID, c.Change.VolumeID), State: model.StockPending,
		Freshness: scheduler.Unknown, LicenceReview: it.Licence.Review, AddedAt: p.now(),
	}
	if c.Change.Schedule != nil {
		sc := *c.Change.Schedule
		e.Internal.UserSchedule = &sc
	}
	if c.Resolution.StoredBytes > 0 {
		e.Internal.Meta = map[string]string{preflight.PlannedBytesKey: fmt.Sprint(c.Resolution.StoredBytes)}
	}
	e.Schedule = scheduler.Effective(e, it, p.cfg.Settings())
	return e
}

// withDefaults fills in the catalog defaults of parameters the user left out.
func withDefaults(it *catalog.Item, params model.Params) model.Params {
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

// finish ends a job: it records the result, history and entry state, reschedules the entry and raises or resolves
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
		p.writeHistory(ctx, doc)
		p.settleEntry(ctx, doc, cause)
	}
	// Serving was left alone while the job ran; catch up with volume changes and versions it didn't activate.
	p.reconcileEntry(ctx, doc.StockID)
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

func (p *Pipeline) writeHistory(ctx context.Context, d jobDoc) {
	started := d.CreatedAt
	if d.StartedAt != nil {
		started = *d.StartedAt
	}
	ev := model.HistoryEvent{JobID: d.ID, Kind: d.Kind, Trigger: d.Trigger, Result: d.State, Changed: d.Internal.Changed,
		FromVersion: d.FromVersion, ToVersion: d.ToVersion, DownloadedBytes: d.Internal.Downloaded, StartedAt: started,
		FinishedAt: *d.FinishedAt, Message: d.ResultMessage}
	if err := p.cfg.DB.Put(ctx, store.KindHistory, d.StockID+"/"+d.ID, ev); err != nil {
		p.cfg.Log.Error("pipeline: history", "job", d.ID, "err", err)
	}
}

// settleEntry updates the entry after its job ended.
func (p *Pipeline) settleEntry(ctx context.Context, d jobDoc, cause error) {
	_, err := p.UpdateEntry(ctx, d.StockID, func(e *model.StockEntry) error {
		if e.CurrentJobID != nil && *e.CurrentJobID == d.ID {
			e.CurrentJobID, e.WaitingReason = nil, nil
		} else if e.CurrentJobID != nil {
			// A newer job owns the entry now (a plan replaced this one).
			return errUnchanged
		}
		now := p.now()
		restock := d.Kind == model.JobStock || d.Kind == model.JobRestock
		switch d.State {
		case model.JobSucceeded:
			e.State, e.LastResult, e.LastError = model.StockReady, model.Ptr("succeeded"), nil
			e.Served = e.Version != nil
			if d.Internal.Changed && restock {
				e.LastRestockedAt = &now
			}
		case model.JobFailed:
			e.LastResult, e.LastError = model.Ptr("failed"), model.ProblemFrom(cause)
			if e.LastError == nil {
				e.LastError = d.Error
			}
			if e.Version != nil {
				e.State = model.StockReady
			} else {
				e.State = model.StockFailed
			}
		case model.JobSkipped:
			e.LastResult = model.Ptr("skipped")
			e.State = settledState(e)
		case model.JobCancelled:
			e.State = settledState(e)
			if e.State == model.StockFailed && e.Version == nil {
				e.State = model.StockPending
			}
		}
		if restock && d.State != model.JobCancelled {
			scheduler.Reschedule(e, p.item(e.ItemID), p.cfg.Settings(), p.now(), p.cfg.Location, d.State == model.JobFailed)
		}
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		p.cfg.Log.Error("pipeline: settle entry", "stock", d.StockID, "err", err)
	}
}

func (p *Pipeline) alertsFor(ctx context.Context, d jobDoc, cause error) {
	if p.cfg.Alerts == nil {
		return
	}
	subj := model.Subject{StockID: d.StockID, ItemID: d.ItemID}
	switch d.State {
	case model.JobSucceeded:
		p.cfg.Alerts.Resolve(ctx, alerts.RestockFailed, subj)
		if d.Kind == model.JobStock || d.Kind == model.JobRestock || d.Kind == model.JobRemove {
			p.cfg.Alerts.Resolve(ctx, alerts.RestockSkippedSpace, subj)
		}
	case model.JobFailed:
		title := "Snug Harbor failed: " + d.Title
		switch d.Kind {
		case model.JobStock:
			title = "Couldn't stock " + d.Title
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
		p.cfg.Alerts.Raise(ctx, alerts.RestockFailed, alerts.Warning, title, msg, subj)
	case model.JobSkipped:
		if d.Internal.NoSpace {
			msg := ""
			if d.ResultMessage != nil {
				msg = *d.ResultMessage
			}
			p.cfg.Alerts.Raise(ctx, alerts.RestockSkippedSpace, alerts.Warning, "Not enough space to restock "+d.Title, msg, subj)
		}
	}
}
