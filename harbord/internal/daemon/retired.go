package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// A stocked item that leaves the catalog stays served but is no longer restocked. The daemon keeps the last catalog
// definition of every stocked item so it can keep serving and describing retired ones.

func (d *Daemon) loadRetired(ctx context.Context) error {
	items, err := store.List[catalog.Item](ctx, d.db, store.KindRetiredItem, store.Query{})
	if err != nil {
		return err
	}
	m := make(map[string]catalog.Item, len(items))
	for _, it := range items {
		m[it.ID] = it
	}
	d.retMu.Lock()
	d.retired = m
	d.retSnap, d.retBase = nil, nil
	d.retMu.Unlock()
	return nil
}

// stockCatalog is the catalog plus the last definitions of retired stocked items, for the components that act on
// stock entries.
func (d *Daemon) stockCatalog() *catalog.Snapshot {
	base := d.cat.Snapshot()
	if base == nil {
		return nil
	}
	d.retMu.Lock()
	defer d.retMu.Unlock()
	if d.retBase == base && d.retSnap != nil {
		return d.retSnap
	}
	var extra []catalog.Item
	for id, it := range d.retired {
		if _, ok := base.Item(id); !ok {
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

// retiredItem returns the last definition of a stocked item that is no longer in the catalog.
func (d *Daemon) retiredItem(id string) (*catalog.Item, bool) {
	if snap := d.cat.Snapshot(); snap != nil {
		if _, ok := snap.Item(id); ok {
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

// syncRetired records the current definition of every stocked item, marks entries whose item left the catalog as
// retired (and clears the mark when it comes back), and forgets definitions nothing uses.
func (d *Daemon) syncRetired(ctx context.Context) {
	snap := d.cat.Snapshot()
	if snap == nil {
		return
	}
	entries, err := d.stockList(ctx)
	if err != nil {
		d.log.Warn("retired items: list stock", "err", err)
		return
	}
	d.retMu.Lock()
	known := make(map[string]catalog.Item, len(d.retired))
	for k, v := range d.retired {
		known[k] = v
	}
	d.retMu.Unlock()

	used := map[string]bool{}
	for _, e := range entries {
		used[e.ItemID] = true
		it, inCatalog := snap.Item(e.ItemID)
		if inCatalog {
			if old, ok := known[it.ID]; !ok || !sameItem(&old, it) {
				if err := d.db.Put(ctx, store.KindRetiredItem, it.ID, it); err != nil {
					d.log.Warn("retired items: save", "item", it.ID, "err", err)
				} else {
					known[it.ID] = *it
				}
			}
		}
		_, have := known[e.ItemID]
		retired := !inCatalog && have
		if e.Retired == retired {
			continue
		}
		if _, err := d.pipe.UpdateEntry(ctx, e.ID, func(x *model.StockEntry) error {
			if x.Retired == retired {
				return scheduler.ErrUnchanged
			}
			x.Retired = retired
			return nil
		}); err != nil {
			d.log.Warn("retired items: update entry", "stock_id", e.ID, "err", err)
		} else if retired {
			d.log.Info("stocked item left the catalog; it stays served but won't be restocked", "stock_id", e.ID,
				"item_id", e.ItemID)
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

func sameItem(a, b *catalog.Item) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}
