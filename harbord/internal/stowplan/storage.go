package stowplan

import (
	"context"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// StorageOverview is the admin StorageOverview schema (GET /storage).
type StorageOverview struct {
	Docks  []DockUsage   `json:"docks"`
	Totals StorageTotals `json:"totals"`
}

// StorageTotals sums the docks of a StorageOverview.
type StorageTotals struct {
	CapacityBytes   int64 `json:"capacity_bytes"`
	FreeBytes       int64 `json:"free_bytes"`
	StoresUsedBytes int64 `json:"stores_used_bytes"`
}

// DockUsage is the admin DockUsage schema: one dock's use and the current store list's stow plan figures.
type DockUsage struct {
	DockID          string                `json:"dock_id"`
	Name            string                `json:"name"`
	State           string                `json:"state"`
	CapacityBytes   int64                 `json:"capacity_bytes"`
	FreeBytes       int64                 `json:"free_bytes"`
	StoresUsedBytes int64                 `json:"stores_used_bytes"`
	ReserveBytes    int64                 `json:"reserve_bytes"`
	PeakBytes       int64                 `json:"peak_bytes"`
	HeadroomBytes   int64                 `json:"headroom_bytes"`
	Fit             string                `json:"fit"`
	ByCategory      []model.CategoryBytes `json:"by_category"`
}

// StorageTrendPoint is the admin StorageTrendPoint schema: one dock's use on one day.
type StorageTrendPoint struct {
	Date            string `json:"date"`
	DockID          string `json:"dock_id"`
	StoresUsedBytes int64  `json:"stores_used_bytes"`
	FreeBytes       int64  `json:"free_bytes"`
}

// TrendDays is how long daily snapshots are kept.
const TrendDays = 90

// Storage reports space used per adopted dock, with the current store list's peak and headroom.
func (p *StowPlanner) Storage(ctx context.Context) (*StorageOverview, error) {
	w, err := p.world(ctx)
	if err != nil {
		return nil, err
	}
	fps := w.footprints(nil)
	out := &StorageOverview{Docks: []DockUsage{}}
	for i := range w.vols {
		v := &w.vols[i]
		if !v.Adopted {
			continue
		}
		vp := Figures(w.input(v), fps[v.ID])
		out.Docks = append(out.Docks, DockUsage{DockID: v.ID, Name: v.Name, State: v.State, CapacityBytes: v.CapacityBytes,
			FreeBytes: v.FreeBytes, StoresUsedBytes: vp.StoresUsedBytes, ReserveBytes: vp.ReserveBytes, PeakBytes: vp.PeakBytes,
			HeadroomBytes: vp.HeadroomBytes, Fit: vp.Fit, ByCategory: vp.ByCategory})
		out.Totals.CapacityBytes += v.CapacityBytes
		out.Totals.FreeBytes += v.FreeBytes
		out.Totals.StoresUsedBytes += vp.StoresUsedBytes
	}
	return out, nil
}

// RecordTrend stores today's snapshot for every online adopted dock (overwriting earlier ones today) and drops
// snapshots older than TrendDays.
func (p *StowPlanner) RecordTrend(ctx context.Context) error {
	w, err := p.world(ctx)
	if err != nil {
		return err
	}
	now := p.cfg.Now().UTC()
	day := now.Format(time.DateOnly)
	for i := range w.vols {
		v := &w.vols[i]
		if !v.Adopted || v.State == "offline" {
			continue
		}
		pt := StorageTrendPoint{Date: day, DockID: v.ID, StoresUsedBytes: w.used(v.ID), FreeBytes: v.FreeBytes}
		if err := p.cfg.DB.Put(ctx, store.KindTrend, day+"/"+v.ID, pt); err != nil {
			return err
		}
	}
	cut := now.AddDate(0, 0, -TrendDays).Format(time.DateOnly)
	old, err := store.List[StorageTrendPoint](ctx, p.cfg.DB, store.KindTrend, store.Query{Before: cut})
	if err != nil {
		return err
	}
	for _, pt := range old {
		if err := p.cfg.DB.Delete(ctx, store.KindTrend, pt.Date+"/"+pt.DockID); err != nil {
			return err
		}
	}
	return nil
}

// Trend returns daily snapshots for the last days days (1–90), oldest first, optionally for one dock.
func (p *StowPlanner) Trend(ctx context.Context, days int, dockID string) ([]StorageTrendPoint, error) {
	if days <= 0 || days > TrendDays {
		days = TrendDays
	}
	from := p.cfg.Now().UTC().AddDate(0, 0, -(days - 1)).Format(time.DateOnly)
	q := store.Query{Where: "json_extract(data, '$.date') >= ?", Args: []any{from}}
	if dockID != "" {
		q.Where += " AND json_extract(data, '$.dock_id') = ?"
		q.Args = append(q.Args, dockID)
	}
	return store.List[StorageTrendPoint](ctx, p.cfg.DB, store.KindTrend, q)
}
