package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/preflight"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/volumes"
)

// outcome is how a job ended. An empty state means the daemon is shutting down and the job stays resumable.
type outcome struct {
	state string
	msg   string
	err   error
}

var errUpToDate = errors.New("up to date")

// skip ends a job as skipped with a message.
type skip struct{ msg string }

func (s skip) Error() string { return s.msg }

// execute runs a started job to its end.
func (p *Pipeline) execute(h *handle) {
	now := p.now()
	p.update(h, func(d *jobDoc) {
		if d.StartedAt == nil {
			d.StartedAt = &now
		}
		d.WaitingReason = nil
	})
	var out outcome
	func() {
		defer func() {
			if r := recover(); r != nil {
				p.cfg.Log.Error("pipeline: job panicked", "job", h.doc.ID, "panic", r)
				out = outcome{state: model.JobFailed, err: problem.Internal(fmt.Sprint("job panicked: ", r))}
			}
		}()
		var err error
		switch h.doc.Kind {
		case model.JobStock, model.JobRestock:
			err = p.runRestock(h)
		case model.JobVerify:
			err = p.runVerify(h)
		case model.JobMove:
			err = p.runMove(h)
		case model.JobRemove:
			err = p.runRemove(h)
		default:
			err = problem.NotImplemented()
		}
		out = p.classify(h, err)
	}()
	if out.state == "" {
		// Shutting down: keep the staging folder and the stored job so the next start resumes it.
		p.mu.Lock()
		delete(p.jobs, h.doc.ID)
		p.releaseAllLocked(h)
		p.mu.Unlock()
		return
	}
	p.removeStaging(h)
	if out.msg != "" {
		p.mu.Lock()
		h.doc.ResultMessage = &out.msg
		p.mu.Unlock()
	}
	p.finish(h, out.state, out.err)
}

// classify turns a job's error into its end state.
func (p *Pipeline) classify(h *handle, err error) outcome {
	p.mu.Lock()
	cancelled := h.cancelReq
	p.mu.Unlock()
	var sk skip
	switch {
	case err == nil:
		return outcome{state: model.JobSucceeded}
	case errors.Is(err, errUpToDate):
		return outcome{state: model.JobSucceeded, msg: "Already up to date"}
	case errors.As(err, &sk):
		return outcome{state: model.JobSkipped, msg: sk.msg}
	case cancelled && (errors.Is(err, context.Canceled) || errors.Is(err, errCancelled)):
		return outcome{state: model.JobCancelled, msg: "Cancelled."}
	case errors.Is(err, context.Canceled) && p.shuttingDown():
		return outcome{}
	}
	return outcome{state: model.JobFailed, err: jobError(err)}
}

var errCancelled = errors.New("cancelled")

func (p *Pipeline) shuttingDown() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bg != nil && p.bg.Err() != nil
}

// jobError maps adapter and service errors to the contract's problem codes.
func jobError(err error) error {
	var pe *problem.Error
	switch {
	case errors.As(err, &pe):
		return pe
	case errors.Is(err, core.ErrOffline):
		return problem.Offline("The Mac went offline: " + err.Error())
	case errors.Is(err, core.ErrNotFound):
		return problem.Unreachable("The source no longer has this version: " + err.Error())
	case errors.Is(err, core.ErrChecksum):
		return problem.Unreachable("The download didn't match the publisher's checksum: " + err.Error())
	case errors.Is(err, core.ErrFormat):
		return problem.Unreachable("The download failed its format check: " + err.Error())
	case errors.Is(err, core.ErrCredentials):
		return problem.New(422, "item_not_available", "This item needs credentials: "+err.Error())
	case errors.Is(err, core.ErrUnknownAdapter):
		e := problem.NotImplemented()
		e.Detail = "No adapter for this item yet: " + err.Error()
		return e
	}
	return problem.Internal(err.Error())
}

// transient reports whether a failed download is worth retrying.
func transient(err error) bool {
	for _, e := range []error{core.ErrNotFound, core.ErrChecksum, core.ErrFormat, core.ErrCredentials, core.ErrUnknownAdapter, context.Canceled} {
		if errors.Is(err, e) {
			return false
		}
	}
	var pe *problem.Error
	return !errors.As(err, &pe) || pe.Status >= 500
}

func (p *Pipeline) phaseState(h *handle, name string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ph := range h.doc.Phases {
		if ph.Phase == name {
			return ph.State
		}
	}
	return ""
}

func (p *Pipeline) setPhase(h *handle, name, state string) {
	now := p.now()
	p.update(h, func(d *jobDoc) {
		for i := range d.Phases {
			if d.Phases[i].Phase != name {
				continue
			}
			d.Phases[i].State = state
			switch state {
			case "running":
				d.Phases[i].StartedAt, d.Phases[i].FinishedAt = &now, nil
				n := name
				d.Phase = &n
				f := phaseBase(d.Phases, name)
				d.Progress = model.JobProgress{Fraction: &f}
			case "done", "skipped":
				d.Phases[i].FinishedAt = &now
				if d.Phases[i].StartedAt == nil && state == "done" {
					d.Phases[i].StartedAt = &now
				}
			}
		}
	})
}

type gateKind int

const (
	// gateNone runs the phase straight away (phases after activation, which must not be left half done).
	gateNone gateKind = iota
	// gateLocal waits while the queue is paused.
	gateLocal
	// gateNetwork also waits while offline.
	gateNetwork
)

// phase runs fn as the named phase, after the gate. A phase already done (a resumed job) is not run again.
func (p *Pipeline) phase(h *handle, name string, g gateKind, fn func() error) error {
	if s := p.phaseState(h, name); s == "done" || s == "skipped" {
		return nil
	}
	if g != gateNone {
		if err := p.gate(h, g == gateNetwork); err != nil {
			return err
		}
	}
	p.setPhase(h, name, "running")
	p.logf(h.doc.ID, "info", "Phase %s started.", name)
	if err := fn(); err != nil {
		return err
	}
	if s := p.phaseState(h, name); s == "running" {
		p.setPhase(h, name, "done")
	}
	return nil
}

// gate waits while the queue is paused or, for phases that need the internet, while offline.
func (p *Pipeline) gate(h *handle, network bool) error {
	return p.waitFor(h, func() string {
		if p.paused {
			return WaitQueuePaused
		}
		if network && !p.online() {
			return WaitOffline
		}
		return ""
	})
}

// waitFor blocks until cond (called under p.mu) returns "", showing its result as the job's waiting reason.
func (p *Pipeline) waitFor(h *handle, cond func() string) error {
	for {
		if err := h.ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		reason := cond()
		changed := !sameStr(h.doc.WaitingReason, strPtr(reason))
		if changed {
			h.doc.WaitingReason = strPtr(reason)
		}
		ch := p.changed
		p.mu.Unlock()
		if changed {
			p.save(context.Background(), h, events.JobState)
			if reason != "" {
				p.logf(h.doc.ID, "info", "Waiting: %s.", reason)
			}
			p.mirrorWaiting(context.Background(), h.doc.StockID, h.doc.ID, strPtr(reason))
		}
		if reason == "" {
			return nil
		}
		t := time.NewTimer(5 * time.Second)
		select {
		case <-h.ctx.Done():
			t.Stop()
			return h.ctx.Err()
		case <-ch:
		case <-t.C:
		}
		t.Stop()
	}
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (p *Pipeline) state(h *handle) jobState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneDoc(h.doc).Internal
}

func (p *Pipeline) setState(h *handle, fn func(st *jobState)) {
	p.update(h, func(d *jobDoc) { fn(&d.Internal) })
}

func (p *Pipeline) request(it *catalog.Item, variant string, params model.Params) (core.Request, error) {
	cfg, err := it.ResolvedSource(variant)
	if err != nil {
		return core.Request{}, problem.New(422, "item_not_available", err.Error())
	}
	return core.Request{Item: it, Variant: variant, Config: cfg, Params: p.snapshot().RegionParams(params),
		Credentials: p.cfg.Credentials(it.ID)}, nil
}

func (p *Pipeline) env(work string) *core.Env {
	e := *p.cfg.Env()
	e.WorkDir = work
	return &e
}

func (p *Pipeline) stagingDir(root, jobID string) string {
	return filepath.Join(root, "staging", jobID)
}

// removeStaging deletes the job's staging and work folders.
func (p *Pipeline) removeStaging(h *handle) {
	st := p.state(h)
	for _, vol := range []string{st.VolumeID, st.FromVolumeID} {
		if vol == "" {
			continue
		}
		root, ok := p.cfg.Volumes.Root(vol)
		if !ok {
			continue
		}
		dir := p.stagingDir(root, h.doc.ID)
		for _, d := range []string{dir, dir + ".work"} {
			if err := os.RemoveAll(d); err != nil {
				p.cfg.Log.Warn("pipeline: remove staging", "path", d, "err", err)
			}
		}
	}
}

// runRestock runs a stock or restock job.
func (p *Pipeline) runRestock(h *handle) error {
	ctx := h.ctx
	st := p.state(h)
	e, err := p.getEntry(ctx, h.doc.StockID)
	if err != nil {
		return err
	}
	it := p.item(e.ItemID)
	if it == nil {
		return problem.New(422, "item_not_available", "The catalog no longer has this item.")
	}
	adapter, err := p.cfg.Registry.Adapter(it.Source.Adapter)
	if err != nil {
		return err
	}
	_, external := adapter.(core.ExternalStore)
	req, err := p.request(it, st.Variant, st.Params)
	if err != nil {
		return err
	}
	root, ok := p.cfg.Volumes.Root(st.VolumeID)
	if !ok {
		return problem.Conflict("volume_offline", "The volume for this entry is not mounted.")
	}
	staging := p.stagingDir(root, h.doc.ID)
	env := p.env(staging + ".work")

	jobID := h.doc.ID
	if _, err := p.UpdateEntry(ctx, e.ID, func(x *model.StockEntry) error {
		x.CurrentJobID, x.WaitingReason = &jobID, nil
		if x.Version == nil {
			x.State = model.StockStocking
		} else {
			x.State = model.StockUpdating
		}
		return nil
	}); err != nil {
		return err
	}

	// check
	v := st.Version
	err = p.phase(h, model.PhaseCheck, gateNetwork, func() error {
		nv, err := p.check(h, adapter, env, req)
		if err != nil {
			return err
		}
		v = nv
		now := p.now()
		if _, err := p.UpdateEntry(ctx, e.ID, func(x *model.StockEntry) error {
			x.LastCheckedAt, x.Internal.SourceVersion = &now, nv.ID
			return nil
		}); err != nil {
			return err
		}
		id := nv.ID
		p.update(h, func(d *jobDoc) { d.Internal.Version, d.ToVersion = nv, &id })
		p.logf(h.doc.ID, "info", "Source has version %s.", nv.ID)
		if p.upToDate(e, st, nv) {
			return errUpToDate
		}
		return nil
	})
	if err != nil {
		return err
	}
	if v == nil {
		return problem.Internal("resumed job lost its version; restock it again")
	}
	if e.Version != nil && *e.Version != v.ID {
		if g, ok := p.cfg.Services.For(it).(core.UpgradeGate); ok {
			if why := g.HoldUpgrade(p.servedFor(e, it, p.servedOf(e)), *e.Version, v.ID); why != "" {
				return skip{why}
			}
		}
	}

	// preflight
	err = p.phase(h, model.PhasePreflight, gateLocal, func() error { return p.preflight(h, e, req, v) })
	if err != nil {
		return err
	}
	if p.classOf(h) == slotLarge && h.slot == slotSmall {
		if err := p.upgradeSlot(h); err != nil {
			return err
		}
	}

	// download
	err = p.phase(h, model.PhaseDownload, gateNetwork, func() error {
		if err := os.MkdirAll(staging, 0o755); err != nil {
			return err
		}
		if err := os.MkdirAll(env.WorkDir, 0o755); err != nil {
			return err
		}
		if err := p.download(h, adapter, env, req, v, staging); err != nil {
			return err
		}
		if external {
			return nil
		}
		return p.fetchSource(h, env, it, v)
	})
	p.releaseDownloadSlot(h)
	if err != nil {
		return err
	}

	// verify
	err = p.phase(h, model.PhaseVerify, gateLocal, func() error {
		if err := adapter.Verify(ctx, env, req, v, staging); err != nil {
			p.logf(h.doc.ID, "error", "Verification failed: %v", err)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}

	// build and seal
	err = p.phase(h, model.PhaseBuild, gateLocal, func() error {
		if it.Size.WorkRatio != nil && *it.Size.WorkRatio > 0 {
			if err := p.takeBuildSlot(h); err != nil {
				return err
			}
			defer p.releaseBuildSlot(h)
		}
		if err := adapter.Build(ctx, env, req, v, staging, p.progress(h, model.PhaseBuild)); err != nil {
			return err
		}
		if !external {
			if err := placeSource(env.WorkDir, staging); err != nil {
				p.logf(h.doc.ID, "warn", "Couldn't keep the source code with the item (%v).", err)
			}
		}
		return p.seal(h, e, v, staging, external)
	})
	if err != nil {
		return err
	}
	if !st.Force && p.sameTarget(e, st) && e.Version != nil && v.ContentHash == "" && e.Internal.ContentHash != "" &&
		p.state(h).ContentHash == e.Internal.ContentHash {
		p.logf(h.doc.ID, "info", "The download has the same content as the active version.")
		return errUpToDate
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// activate, health, cleanup
	cur := p.state(h)
	next := func(prev served) served {
		n := served{VolumeID: cur.VolumeID, Version: &v.ID, CatalogVersion: p.catalogVersion(), ContentHash: cur.ContentHash,
			Variant: cur.Variant, Params: cur.Params, Title: preflight.EntryTitle(it, cur.Params), Meta: stringMeta(v.Meta)}
		var total int64
		for _, f := range cur.Files {
			n.Files = append(n.Files, f.Name)
			total += f.Bytes
		}
		if external {
			total = 0
			for _, f := range v.Files {
				if f.Bytes > 0 {
					total += f.Bytes
				}
			}
		} else {
			n.Path = versionPath(root, it, e.ID, v.ID, prev.Path)
		}
		n.Bytes = &total
		n.Inventory = inventoryEntry(e.ID, it, n, cur.Files, p.now())
		return n
	}
	staged := ""
	if !external {
		staged = staging
		if _, err := os.Stat(filepath.Join(staging, "out")); err == nil {
			staged = filepath.Join(staging, "out")
		}
	}
	return p.swapIn(h, it, adapter, env, req, staged, next)
}

func (p *Pipeline) catalogVersion() string {
	if s := p.snapshot(); s != nil {
		return s.Version()
	}
	return ""
}

func (p *Pipeline) sameTarget(e *model.StockEntry, st jobState) bool {
	return st.Variant == e.Variant && sameParams(st.Params, e.Params) && st.VolumeID == e.VolumeID
}

// upToDate reports whether the version check found nothing new for the entry.
func (p *Pipeline) upToDate(e *model.StockEntry, st jobState, v *core.Version) bool {
	if st.Force || e.Version == nil || !p.sameTarget(e, st) {
		return false
	}
	if v.ContentHash != "" {
		// The content hash identifies the content whatever the ID says.
		return v.ContentHash == e.Internal.ContentHash
	}
	return *e.Version == v.ID
}

// check asks the adapter for the latest version, retrying transient failures a few times.
func (p *Pipeline) check(h *handle, a core.Adapter, env *core.Env, req core.Request) (*core.Version, error) {
	var err error
	for i := 0; i < 3; i++ {
		var v *core.Version
		v, err = a.Check(h.ctx, env, req)
		if err == nil {
			return v, nil
		}
		if h.ctx.Err() != nil || !transient(err) {
			return nil, err
		}
		p.logf(h.doc.ID, "warn", "Check failed (%v); retrying.", err)
		if err := p.sleep(h, p.cfg.RetryDelay); err != nil {
			return nil, err
		}
		if err := p.gate(h, true); err != nil {
			return nil, err
		}
	}
	return nil, err
}

func (p *Pipeline) sleep(h *handle, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-h.ctx.Done():
		return h.ctx.Err()
	case <-t.C:
		return nil
	}
}

// inflight is the space other running jobs still need on a volume.
func (p *Pipeline) inflight(h *handle, volumeID string) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var n int64
	for _, o := range p.jobs {
		if o != h && o.doc.State == model.JobRunning && o.doc.Internal.VolumeID == volumeID {
			n += o.doc.Internal.NeedBytes
		}
	}
	return n
}

// preflight re-checks that the volume can hold the version check found, next to the live copy.
func (p *Pipeline) preflight(h *handle, e *model.StockEntry, req core.Request, v *core.Version) error {
	st := p.state(h)
	var expect int64 = -1
	for _, f := range v.Files {
		if f.Bytes < 0 {
			expect = -1
			break
		}
		if expect < 0 {
			expect = 0
		}
		expect += f.Bytes
	}
	if p.cfg.Prechecker == nil {
		if expect > 0 {
			p.setState(h, func(s *jobState) { s.ExpectBytes = expect })
		}
		return nil
	}
	ec := *e
	ec.VolumeID, ec.Variant, ec.Params = st.VolumeID, st.Variant, st.Params
	res, err := p.cfg.Prechecker.Recheck(h.ctx, &ec, req, v, p.inflight(h, st.VolumeID))
	if err != nil {
		if h.ctx.Err() != nil {
			return err
		}
		p.logf(h.doc.ID, "warn", "Pre-flight couldn't size the download (%v); continuing.", err)
		return nil
	}
	if !res.OK {
		p.setState(h, func(s *jobState) { s.NoSpace = res.ShortBytes > 0 })
		p.logf(h.doc.ID, "warn", "Not enough space: %s.", res.Reason)
		return skip{"Skipped: " + res.Reason}
	}
	p.setState(h, func(s *jobState) {
		s.NeedBytes = res.NeedBytes
		if res.DownloadBytes > 0 {
			s.ExpectBytes = res.DownloadBytes
		}
	})
	p.logf(h.doc.ID, "info", "Pre-flight: about %s to download, fits.", preflight.FormatBytes(res.DownloadBytes))
	return nil
}

// upgradeSlot moves a job whose download turned out large from a small slot to the large one.
func (p *Pipeline) upgradeSlot(h *handle) error {
	p.mu.Lock()
	p.releaseSlotLocked(h)
	p.mu.Unlock()
	return p.waitFor(h, func() string {
		if !p.slotFreeLocked(slotLarge) {
			return WaitConcurrency
		}
		p.takeSlotLocked(h, slotLarge)
		return ""
	})
}

func (p *Pipeline) releaseDownloadSlot(h *handle) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h.slot != "" {
		p.releaseSlotLocked(h)
	}
}

func (p *Pipeline) takeBuildSlot(h *handle) error {
	return p.waitFor(h, func() string {
		if h.building {
			return ""
		}
		if p.builds >= 1 {
			return WaitConcurrency
		}
		p.builds++
		h.building = true
		return ""
	})
}

func (p *Pipeline) releaseBuildSlot(h *handle) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h.building {
		h.building = false
		p.builds--
		p.signalLocked()
	}
}

// download fetches into staging, retrying transient failures with backoff up to MaxAttempts.
func (p *Pipeline) download(h *handle, a core.Adapter, env *core.Env, req core.Request, v *core.Version, staging string) error {
	for {
		denv := *env
		denv.BandwidthLimit = p.bandwidthLimit()
		prog := p.progress(h, model.PhaseDownload)
		var first, last int64 = -1, 0
		start := time.Now()
		err := a.Fetch(h.ctx, &denv, req, v, staging, func(done, total int64, msg string) {
			if first < 0 {
				first = done
			}
			last = done
			prog(done, total, msg)
		})
		if err == nil {
			if last == 0 {
				last = dirSize(staging)
			}
			p.setState(h, func(s *jobState) { s.Downloaded = last })
			if first >= 0 {
				p.measure(last-first, time.Since(start))
			}
			return nil
		}
		if h.ctx.Err() != nil {
			return h.ctx.Err()
		}
		p.mu.Lock()
		attempt := h.doc.Attempt
		p.mu.Unlock()
		if !transient(err) || attempt >= MaxAttempts {
			p.logf(h.doc.ID, "error", "Download failed on attempt %d: %v", attempt, err)
			return err
		}
		delay := p.cfg.RetryDelay << (attempt - 1)
		if delay > MaxRetryDelay || delay <= 0 {
			delay = MaxRetryDelay
		}
		p.logf(h.doc.ID, "warn", "Download attempt %d failed (%v); retrying in %s.", attempt, err, delay)
		if err := p.sleep(h, delay); err != nil {
			return err
		}
		if err := p.gate(h, true); err != nil {
			return err
		}
		p.update(h, func(d *jobDoc) { d.Attempt++ })
	}
}

// bandwidthLimit is the user's cap on total download speed in bytes per second; running downloads share one limiter.
func (p *Pipeline) bandwidthLimit() int64 {
	lim := p.cfg.Settings().Downloads.BandwidthLimitBps
	if lim == nil || *lim <= 0 {
		return 0
	}
	return *lim
}

// seal lists the version's files with sizes and SHA-256 digests (the publisher's when the files weren't rebuilt) and
// records the content hash.
func (p *Pipeline) seal(h *handle, e *model.StockEntry, v *core.Version, staging string, external bool) error {
	if external {
		hash := v.ContentHash
		if hash == "" {
			hash = v.ID
		}
		p.setState(h, func(s *jobState) { s.ContentHash, s.Files, s.Built = hash, nil, false })
		return nil
	}
	dir, built := staging, false
	if fi, err := os.Stat(filepath.Join(staging, "out")); err == nil && fi.IsDir() {
		dir, built = filepath.Join(staging, "out"), true
	}
	known := map[string]string{}
	if !built {
		for _, f := range v.Files {
			if f.Checksum != nil && f.Checksum.Algorithm == "sha256" {
				known[filepath.ToSlash(f.Name)] = f.Checksum.Value
			}
		}
	}
	files, err := sealDir(h.ctx, dir, known, p.progress(h, model.PhaseBuild))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return problem.Internal("The download produced no files.")
	}
	hash := v.ContentHash
	if hash == "" {
		hash = filesHash(files)
	}
	p.setState(h, func(s *jobState) { s.Files, s.ContentHash, s.Built = files, hash, built })
	return nil
}

func stringMeta(m map[string]any) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		} else {
			out[k] = fmt.Sprint(v)
		}
	}
	return out
}

func inventoryEntry(stockID string, it *catalog.Item, n served, files []volumes.InventoryFile, now time.Time) *volumes.InventoryEntry {
	if files == nil {
		files = []volumes.InventoryFile{}
	}
	m := &volumes.InventoryEntry{StockID: stockID, ItemID: it.ID, Variant: n.Variant, Params: n.Params, Path: n.Path, Files: files,
		Licence: volumes.InventoryLicence{SPDX: it.Licence.SPDX, Name: it.Licence.Name, URL: it.Licence.URL}, ActivatedAt: now}
	if n.Version != nil {
		m.Version = *n.Version
	}
	if n.Bytes != nil {
		m.Bytes = *n.Bytes
	}
	if m.Path == "" {
		m.Path = "models"
	}
	return m
}
