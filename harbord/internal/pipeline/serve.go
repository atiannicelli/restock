package pipeline

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/preflight"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/volumes"
)

// anyItem returns an item from the catalog or, failing that, the retired definition of one that left it.
func (p *Pipeline) anyItem(id string) (*catalog.Item, bool) {
	if it := p.item(id); it != nil {
		return it, false
	}
	if p.cfg.RetiredItem != nil {
		if it, ok := p.cfg.RetiredItem(id); ok && it != nil {
			return it, true
		}
	}
	return nil, false
}

// Reconcile makes the services serve every stocked entry whose volume is mounted and stop serving the ones whose
// volume went away (those are marked offline). Entries with a running job are left to that job, which reconciles its
// entry when it ends. It is idempotent: Run calls it at start and on every volume change, and the daemon calls it once
// before Run so content is served before the scheduler starts.
func (p *Pipeline) Reconcile(ctx context.Context) {
	entries, err := store.List[model.StockEntry](ctx, p.cfg.DB, store.KindStock, store.Query{})
	if err != nil {
		if ctx.Err() == nil {
			p.cfg.Log.Error("pipeline: reconcile", "err", err)
		}
		return
	}
	seen := make(map[string]bool, len(entries))
	for i := range entries {
		seen[entries[i].ID] = true
		if entries[i].Version != nil {
			p.reconcileEntry(ctx, entries[i].ID)
		}
	}
	p.servMu.Lock()
	var gone []string
	for id := range p.active {
		if !seen[id] {
			gone = append(gone, id)
		}
	}
	p.servMu.Unlock()
	for _, id := range gone {
		p.reconcileEntry(ctx, id)
	}
}

// reconcileEntry brings one entry's serving in line with its volume.
func (p *Pipeline) reconcileEntry(ctx context.Context, id string) {
	if ctx.Err() != nil {
		return
	}
	p.servMu.Lock()
	defer p.servMu.Unlock()
	e, err := p.getEntry(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		delete(p.active, id)
		return
	}
	if err != nil {
		p.cfg.Log.Error("pipeline: reconcile entry", "stock", id, "err", err)
		return
	}
	if e.Version == nil {
		return
	}
	jobKind, jobStatus := "", ""
	p.mu.Lock()
	if h := p.activeForLocked(id); h != nil {
		jobKind, jobStatus = h.doc.Kind, h.doc.State
	}
	p.mu.Unlock()
	if jobStatus == model.JobRunning {
		return
	}
	it, _ := p.anyItem(e.ItemID)
	svc := p.cfg.Services.For(it)
	dir, serving := p.active[id]

	if !p.volumeOnline(e.VolumeID) {
		if serving {
			if svc != nil {
				srv := p.servedFor(e, it, p.servedOf(e))
				if srv.Dir == "" {
					srv.Dir = dir
				}
				if err := svc.Deactivate(ctx, srv); err != nil {
					p.cfg.Log.Warn("pipeline: stop serving an entry on an offline volume", "stock", id, "err", err)
				}
			}
			delete(p.active, id)
			p.cfg.Log.Info("pipeline: volume offline, stopped serving", "stock", id, "volume", e.VolumeID)
		}
		p.setServing(ctx, id, func(x *model.StockEntry) bool {
			if x.State == model.StockOffline && !x.Served {
				return false
			}
			x.State, x.Served = model.StockOffline, false
			return true
		})
		return
	}

	if !serving {
		srv := p.servedFor(e, it, p.servedOf(e))
		if svc != nil {
			subj := model.Subject{StockID: e.ID, ItemID: e.ItemID, ServiceID: it.Serve.Service}
			if err := svc.Activate(ctx, srv); err != nil {
				p.cfg.Log.Error("pipeline: serve entry", "stock", id, "service", it.Serve.Service, "err", err)
				if p.cfg.Alerts != nil {
					p.cfg.Alerts.Raise(ctx, alerts.ServiceFailed, alerts.Warning, "Couldn't serve "+e.Title,
						err.Error()+" Snug Harbor tries again when the daemon restarts or a volume changes.", subj)
				}
				p.setServing(ctx, id, func(x *model.StockEntry) bool {
					if !x.Served {
						return false
					}
					x.Served = false
					return true
				})
				return
			}
			if p.cfg.Alerts != nil {
				p.cfg.Alerts.Resolve(ctx, alerts.ServiceFailed, subj)
			}
		}
		p.active[id] = srv.Dir
	}
	busy := ""
	if jobKind == model.JobRemove {
		busy = model.StockRemoving
	}
	p.setServing(ctx, id, func(x *model.StockEntry) bool {
		changed := false
		if x.State == model.StockOffline {
			switch {
			case busy != "":
				x.State = busy
			case x.Version != nil:
				x.State = model.StockReady
			default:
				x.State = model.StockPending
			}
			changed = true
		}
		if !x.Served {
			x.Served, changed = true, true
		}
		return changed
	})
}

// setServing updates an entry's state and served flag; fn reports whether it changed anything.
func (p *Pipeline) setServing(ctx context.Context, id string, fn func(*model.StockEntry) bool) {
	_, err := p.UpdateEntry(context.WithoutCancel(ctx), id, func(x *model.StockEntry) error {
		if !fn(x) {
			return errUnchanged
		}
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		p.cfg.Log.Error("pipeline: update serving state", "stock", id, "err", err)
	}
}

// ImportInventory adopts the entries of a volume's stockpile.json: each inventory entry whose stock id isn't known yet
// and whose item is in the catalog (or retired from it) becomes a ready stock entry, and a verify job is queued for it.
// Entries already in the store and items the catalog doesn't know are skipped. The new entries are served at once
// (see Reconcile); a failed verification raises an alert like any other.
func (p *Pipeline) ImportInventory(ctx context.Context, volumeID string, m *volumes.Inventory) ([]model.StockEntry, []model.Job, error) {
	entries, jobs := []model.StockEntry{}, []model.Job{}
	if m == nil {
		return entries, jobs, nil
	}
	keys := make([]string, 0, len(m.Entries))
	for k := range m.Entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	now := p.now()
	var created []string
	for _, k := range keys {
		me := m.Entries[k]
		if me.StockID == "" {
			me.StockID = k
		}
		it, retired := p.anyItem(me.ItemID)
		if it == nil {
			p.cfg.Log.Warn("pipeline: adopt: item not in the catalog", "volume", volumeID, "stock", me.StockID, "item", me.ItemID)
			continue
		}
		if me.Version == "" {
			p.cfg.Log.Warn("pipeline: adopt: inventory entry has no version", "volume", volumeID, "stock", me.StockID)
			continue
		}
		e := p.adoptedEntry(volumeID, me, it, retired, now)
		ok, err := p.createEntry(ctx, e)
		if err != nil {
			return entries, jobs, err
		}
		if !ok {
			p.cfg.Log.Info("pipeline: adopt: already stocked", "volume", volumeID, "stock", me.StockID)
			continue
		}
		created = append(created, e.ID)
		j, err := p.enqueue(ctx, e, enqueueOpts{kind: model.JobVerify, trigger: model.TriggerAdopt, priority: prioManual})
		if err != nil {
			return entries, jobs, err
		}
		jobs = append(jobs, *j)
	}
	for _, id := range created {
		p.reconcileEntry(ctx, id)
		e, err := p.getEntry(ctx, id)
		if err != nil {
			return entries, jobs, err
		}
		entries = append(entries, *e)
	}
	return entries, jobs, nil
}

// adoptedEntry builds the ready entry for a inventory entry.
func (p *Pipeline) adoptedEntry(volumeID string, me volumes.InventoryEntry, it *catalog.Item, retired bool, now time.Time) *model.StockEntry {
	params := model.Params{}
	for k, v := range me.Params {
		params[k] = v
	}
	version, bytes := me.Version, me.Bytes
	e := &model.StockEntry{
		ID: me.StockID, ItemID: it.ID, Title: preflight.EntryTitle(it, params), Category: it.Category,
		Variant: firstNonEmpty(me.Variant, it.DefaultVariant), Params: params, VolumeID: volumeID, State: model.StockReady,
		Version: &version, Bytes: &bytes, Freshness: scheduler.Unknown, Retired: retired, LicenceReview: it.Licence.Review,
		AddedAt: now,
	}
	e.Internal.Path = me.Path
	if p.external(it) {
		// External stores keep their own files; the inventory's path is only a label.
		e.Internal.Path = ""
	}
	e.Internal.Files = make([]string, 0, len(me.Files))
	for _, f := range me.Files {
		e.Internal.Files = append(e.Internal.Files, f.Name)
	}
	e.Internal.SourceVersion = me.Version
	e.Schedule = scheduler.Effective(e, it, p.cfg.Settings())
	return e
}

func (p *Pipeline) external(it *catalog.Item) bool {
	a, err := p.cfg.Registry.Adapter(it.Source.Adapter)
	if err != nil {
		return false
	}
	_, ok := a.(core.ExternalStore)
	return ok
}

// createEntry stores e unless an entry with its id exists; it reports whether it did.
func (p *Pipeline) createEntry(ctx context.Context, e *model.StockEntry) (bool, error) {
	p.entryMu.Lock()
	defer p.entryMu.Unlock()
	var cur model.StockEntry
	err := p.cfg.DB.Get(ctx, store.KindStock, e.ID, &cur)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	if err := p.cfg.DB.Put(context.WithoutCancel(ctx), store.KindStock, e.ID, e); err != nil {
		return false, err
	}
	p.publish(events.StockUpdated, *e)
	return true, nil
}
