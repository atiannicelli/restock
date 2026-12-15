package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// A stowed item that leaves the manifest stays served but is no longer resupplied. The daemon keeps the last manifest
// definition of every stowed item so it can keep serving and describing retired ones.

func (d *Daemon) loadRetired(ctx context.Context) error {
	items, err := store.List[manifest.Supply](ctx, d.db, store.KindRetiredItem, store.Query{})
	if err != nil {
		return err
	}
	m := make(map[string]manifest.Supply, len(items))
	for _, it := range items {
		m[it.ID] = it
	}
	d.retMu.Lock()
	d.retired = m
	d.retSnap, d.retBase = nil, nil
	d.retMu.Unlock()
	return nil
}

// storeManifest is the manifest plus the last definitions of retired stowed items, for the components that act on
// store entries.
func (d *Daemon) storeManifest() *manifest.Snapshot {
	base := d.cat.Snapshot()
	if base == nil {
		return nil
	}
	d.retMu.Lock()
	defer d.retMu.Unlock()
	if d.retBase == base && d.retSnap != nil {
		return d.retSnap
	}
	var extra []manifest.Supply
	for id, it := range d.retired {
		if _, ok := base.Supply(id); !ok {
			extra = append(extra, it)
		}
	}
	snap := base
	if len(extra) > 0 {
		sort.Slice(extra, func(i, j int) bool { return extra[i].ID < extra[j].ID })
		snap = base.WithCustom(extra)
	}
	d.retBase, d.retSnap = base, snap
	return snap
}

// retiredItem returns the last definition of a stowed item that is no longer in the manifest.
func (d *Daemon) retiredItem(id string) (*manifest.Supply, bool) {
	if snap := d.cat.Snapshot(); snap != nil {
		if _, ok := snap.Supply(id); ok {
			return nil, false
		}
	}
	d.retMu.Lock()
	defer d.retMu.Unlock()
	it, ok := d.retired[id]
	if !ok {
		return nil, false
	}
	return &it, true
}

// syncRetired records the current definition of every stowed item, marks entries whose item left the manifest as
// retired (and clears the mark when it comes back), and forgets definitions nothing uses.
func (d *Daemon) syncRetired(ctx context.Context) {
	snap := d.cat.Snapshot()
	if snap == nil {
		return
	}
	entries, err := d.storeList(ctx)
	if err != nil {
		d.log.Warn("retired items: list stow", "err", err)
		return
	}
	d.retMu.Lock()
	known := make(map[string]manifest.Supply, len(d.retired))
	for k, v := range d.retired {
		known[k] = v
	}
	d.retMu.Unlock()

	used := map[string]bool{}
	for _, e := range entries {
		used[e.SupplyID] = true
		it, inManifest := snap.Supply(e.SupplyID)
		if inManifest {
			if old, ok := known[it.ID]; !ok || !sameItem(&old, it) {
				if err := d.db.Put(ctx, store.KindRetiredItem, it.ID, it); err != nil {
					d.log.Warn("retired items: save", "item", it.ID, "err", err)
				} else {
					known[it.ID] = *it
				}
			}
		}
		_, have := known[e.SupplyID]
		retired := !inManifest && have
		if e.Retired == retired {
			continue
		}
		if _, err := d.pipe.UpdateEntry(ctx, e.ID, func(x *model.StoreEntry) error {
			if x.Retired == retired {
				return scheduler.ErrUnchanged
			}
			x.Retired = retired
			return nil
		}); err != nil {
			d.log.Warn("retired items: update entry", "store_id", e.ID, "err", err)
		} else if retired {
			d.log.Info("stowed item left the manifest; it stays served but won't be resupplied", "store_id", e.ID,
				"supply_id", e.SupplyID)
		}
	}
	for id := range known {
		if used[id] {
			continue
		}
		if err := d.db.Delete(ctx, store.KindRetiredItem, id); err != nil && !errors.Is(err, store.ErrNotFound) {
			d.log.Warn("retired items: delete", "item", id, "err", err)
			continue
		}
		delete(known, id)
	}
	d.retMu.Lock()
	d.retired = known
	d.retSnap, d.retBase = nil, nil
	d.retMu.Unlock()
}

func sameItem(a, b *manifest.Supply) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}
