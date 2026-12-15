package daemon

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/portalapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/readiness"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/kiwix"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

func (d *Daemon) openPortal() {
	d.portal = portalapi.New(portalapi.Deps{
		Config:     d.cfg,
		Log:        d.log.With("component", "portal"),
		Catalog:    d.cat.Snapshot,
		Stock:      d.stockList,
		VolumeRoot: d.vols.Root,
		Lan: func() portalapi.Lan {
			st := d.lan.State(context.Background())
			return portalapi.Lan{Sharing: st.Sharing, EnabledBy: st.EnabledBy, EnabledAt: st.EnabledAt, URLs: st.URLs}
		},
		Connectivity: func() portalapi.Connectivity {
			st := d.mon.Status()
			return portalapi.Connectivity{State: st.State, Since: st.Since}
		},
		Readiness: d.portalReadiness,
		Sections: map[string]portalapi.SectionState{
			"library": d.kiwix.SectionState,
			"maps":    d.maps.SectionState,
			"media":   d.media.SectionState,
			"photos":  d.photos.SectionState,
			"ask": func(ctx context.Context, _ []model.StockEntry) (bool, string) {
				ok, reason, _, _ := d.ask.AskStatus(ctx)
				if ok || reason == nil {
					return ok, ""
				}
				if *reason == "ollama_down" {
					return false, "service_down"
				}
				return false, *reason
			},
		},
		Searchers: map[string]portalapi.Searcher{
			"library":   d.searchLibrary,
			"places":    d.searchPlaces,
			"addresses": d.searchAddresses,
			"divisions": d.searchDivisions,
			"documents": d.searchDocuments,
		},
	})
	mux := d.portal.Mux()
	kiwix.NewHandlers(d.kiwix).Mount(mux, portalapi.Prefix)
	(&search.Handlers{Index: d.index, Reason: d.searchReason}).Mount(mux, portalapi.Prefix)
	d.mountMaps(mux)
	d.ask.Mount(mux, portalapi.Prefix)
	d.docs.MountPortal(mux, portalapi.Prefix)
	d.media.MountPortal(mux, portalapi.Prefix, func(ctx context.Context) (bool, string, error) {
		return d.portal.Section(ctx, "media")
	}, func(section, reason string) error { return portalapi.SectionUnavailable(section, reason) })
	d.photos.MountPortal(mux, portalapi.Prefix, func(ctx context.Context) (bool, string, error) {
		return d.portal.Section(ctx, "photos")
	}, func(section, reason string) error { return portalapi.SectionUnavailable(section, reason) })
}

func (d *Daemon) mountAdminExtras(mux *http.ServeMux) {
	d.docs.MountAdmin(mux, "/api/v1")
}

// portalReadiness is the newest finished full or offline drill run.
func (d *Daemon) portalReadiness(ctx context.Context) portalapi.Readiness {
	if d.rdy == nil {
		return portalapi.Readiness{}
	}
	o, err := d.rdy.Overview(ctx)
	if err != nil || o == nil {
		return portalapi.Readiness{}
	}
	var best *readiness.Run
	for _, r := range []*readiness.Run{o.Full, o.OfflineDrill} {
		if r == nil || r.FinishedAt == nil {
			continue
		}
		if best == nil || r.FinishedAt.After(*best.FinishedAt) {
			best = r
		}
	}
	if best == nil {
		return portalapi.Readiness{}
	}
	state, level := best.State, best.Level
	return portalapi.Readiness{Result: &state, Level: &level, FinishedAt: best.FinishedAt}
}

func (d *Daemon) searchLibrary(ctx context.Context, q portalapi.Query) (portalapi.Group, error) {
	if ok, reason := d.kiwix.SectionState(ctx, nil); !ok {
		return portalapi.Group{Reason: reason}, nil
	}
	res, err := d.kiwix.Search(ctx, kiwix.SearchQuery{Q: q.Q, Lang: q.Lang, Limit: q.Limit})
	if err != nil {
		return portalapi.Group{}, err
	}
	hits := res.Results
	if hits == nil {
		hits = []kiwix.Hit{}
	}
	return portalapi.Group{Available: true, Total: res.Total, Lang: res.Lang, Results: hits}, nil
}

func near(q portalapi.Query) *search.Point {
	if q.Lat == nil || q.Lon == nil {
		return nil
	}
	return &search.Point{Lat: *q.Lat, Lon: *q.Lon}
}

func (d *Daemon) searchPlaces(ctx context.Context, q portalapi.Query) (portalapi.Group, error) {
	if !d.index.Available() {
		return portalapi.Group{Reason: d.searchReason()}, nil
	}
	res, err := d.index.SearchPlaces(ctx, search.PlaceQuery{Q: q.Q, Near: near(q), Limit: q.Limit})
	if err != nil {
		return d.searchError(err)
	}
	hits := res.Results
	if hits == nil {
		hits = []search.PlaceSummary{}
	}
	return portalapi.Group{Available: true, Total: res.Total, Results: hits}, nil
}

func (d *Daemon) searchAddresses(ctx context.Context, q portalapi.Query) (portalapi.Group, error) {
	if !d.index.Available() {
		return portalapi.Group{Reason: d.searchReason()}, nil
	}
	if !d.index.HasAddresses() {
		return portalapi.Group{Reason: "no_address_index"}, nil
	}
	res, err := d.index.SearchAddresses(ctx, search.AddressQuery{Q: q.Q, Near: near(q), Limit: q.Limit})
	if err != nil {
		return d.searchError(err)
	}
	hits := res.Results
	if hits == nil {
		hits = []search.Address{}
	}
	return portalapi.Group{Available: true, Total: res.Total, Results: hits}, nil
}

func (d *Daemon) searchDivisions(ctx context.Context, q portalapi.Query) (portalapi.Group, error) {
	if !d.index.Available() {
		return portalapi.Group{Reason: d.searchReason()}, nil
	}
	res, err := d.index.SearchDivisions(ctx, search.DivisionQuery{Q: q.Q, Near: near(q), Limit: q.Limit})
	if err != nil {
		return d.searchError(err)
	}
	hits := res.Results
	if hits == nil {
		hits = []search.Division{}
	}
	return portalapi.Group{Available: true, Total: res.Total, Results: hits}, nil
}

func (d *Daemon) searchError(err error) (portalapi.Group, error) {
	switch {
	case errors.Is(err, search.ErrNoIndex):
		return portalapi.Group{Reason: d.searchReason()}, nil
	case errors.Is(err, search.ErrNoAddresses):
		return portalapi.Group{Reason: "no_address_index"}, nil
	}
	return portalapi.Group{}, err
}

func (d *Daemon) searchDocuments(ctx context.Context, q portalapi.Query) (portalapi.Group, error) {
	if !d.docs.HasDocuments(ctx, "") {
		return portalapi.Group{Reason: "not_stocked"}, nil
	}
	hits, total, err := d.docs.KeywordSearch(ctx, q.Q, q.Limit)
	if err != nil {
		return portalapi.Group{}, err
	}
	if hits == nil {
		hits = hits[:0:0]
	}
	return portalapi.Group{Available: true, Total: total, Results: hits}, nil
}

// searchReason explains why no search index is open: nothing stocked, its drive is offline, or maps are stocked
// without the search index.
func (d *Daemon) searchReason() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	entries, err := d.stockList(ctx)
	if err != nil {
		return "service_down"
	}
	snap := d.cat.Snapshot()
	maps, offline := false, false
	for _, e := range entries {
		it, ok := snapItem(snap, e.ItemID)
		if !ok || !servingState(e.State) {
			continue
		}
		switch it.Serve.Service {
		case "search":
			if e.State == model.StockOffline {
				offline = true
			}
		case "maps":
			maps = true
		}
	}
	switch {
	case offline:
		return "volume_offline"
	case maps:
		return "no_search_index"
	}
	return "not_stocked"
}

func snapItem(snap *catalog.Snapshot, id string) (*catalog.Item, bool) {
	if snap == nil {
		return nil, false
	}
	return snap.Item(id)
}

func servingState(s string) bool {
	return s == model.StockReady || s == model.StockUpdating || s == model.StockOffline
}

// entryDir is the active directory of a stock entry, when its volume is mounted.
func (d *Daemon) entryDir(e *model.StockEntry) (string, bool) {
	if e.Internal.Path == "" {
		return "", false
	}
	root, ok := d.vols.Root(e.VolumeID)
	if !ok {
		return "", false
	}
	return filepath.Join(root, filepath.FromSlash(e.Internal.Path)), true
}

// servedEntry returns a ready or updating stock entry whose item is served by service.
func (d *Daemon) servedEntry(stockID, service string) (*model.StockEntry, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var e model.StockEntry
	if err := d.db.Get(ctx, store.KindStock, stockID, &e); err != nil {
		return nil, false
	}
	if e.State != model.StockReady && e.State != model.StockUpdating {
		return nil, false
	}
	it, ok := snapItem(d.cat.Snapshot(), e.ItemID)
	if !ok || it.Serve.Service != service {
		return nil, false
	}
	return &e, true
}

// mapFile is the PMTiles archive behind /maps/data/{stock_id}/{theme}.pmtiles.
func (d *Daemon) mapFile(stockID, theme string) (string, bool) { return d.maps.MapFile(stockID, theme) }

// mapAssetsDir holds the stocked glyphs and sprites, or "" when runtime-map-assets isn't stocked.
func (d *Daemon) mapAssetsDir() string { return d.maps.AssetsDir() }

// sourceDir is the directory behind /files/{stock_id}/source/, for items that stock their source code.
func (d *Daemon) sourceDir(stockID string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var e model.StockEntry
	if err := d.db.Get(ctx, store.KindStock, stockID, &e); err != nil {
		return "", false
	}
	if e.State != model.StockReady && e.State != model.StockUpdating {
		return "", false
	}
	if it, ok := snapItem(d.cat.Snapshot(), e.ItemID); !ok || it.SourceCode == nil {
		return "", false
	}
	dir, ok := d.entryDir(&e)
	if !ok {
		return "", false
	}
	return filepath.Join(dir, catalog.SourceDir), true
}

// filesDir is the directory behind /files/{stock_id}/.
func (d *Daemon) filesDir(stockID string) (string, bool) {
	e, ok := d.servedEntry(stockID, "files")
	if !ok {
		return "", false
	}
	return d.entryDir(e)
}
