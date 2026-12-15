package daemon

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/geoparquet"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adminapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/aimodel"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ask"
	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/documents"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/pipeline"
	"github.com/atiannicelli/snug-harbor/harbord/internal/portalapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/preflight"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/immich"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/jellyfin"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/kiwix"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/maps"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/ollama"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
	"github.com/atiannicelli/snug-harbor/harbord/internal/volumes"
)

// openStock builds the stock components: adapters, the supervised services, search, Ask, the planner, the pipeline
// and the scheduler. Nothing runs until boot.
func (d *Daemon) openStock(ctx context.Context) error {
	d.reg = core.NewRegistry()
	adapters.Register(d.reg)
	geoparquet.Register(d.reg)

	d.sup = supervisor.New(d.cfg, d.bus, d.al, d.log.With("component", "supervisor"), supervisor.Options{})
	d.sup.KillOrphans()

	d.kiwix = kiwix.New(kiwix.Options{Config: d.cfg, Supervisor: d.sup, Stock: d.stockList,
		Log: d.log.With("component", "kiwix")})
	d.ollama = ollama.New(ollama.Options{Config: d.cfg, Supervisor: d.sup, ModelsDir: d.vols.ModelsDir,
		Log: d.log.With("component", "ollama")})
	d.index = search.NewIndex(d.log.With("component", "search"))
	d.sup.SetBuiltin(supervisor.Builtin{
		Info: supervisor.Info{ID: "search", Title: "Search", Phase: "mvp", Path: "/api/v1/search"},
		Status: func(context.Context) (string, string) {
			if d.index.Available() {
				return "running", ""
			}
			return "stopped", searchReasonText(d.searchReason())
		},
	})
	d.maps = maps.New(maps.Options{Config: d.cfg, Stock: d.stockList, Search: d.mapSearchInfo,
		Log: d.log.With("component", "maps")})
	d.media = jellyfin.New(jellyfin.Options{
		Config:     d.cfg,
		Supervisor: d.sup,
		KV:         d.db,
		VolumeRoot: d.vols.Root,
		Volume:     d.vols.Get,
		Alerts:     d.al,
		Restock: func(ctx context.Context, stockID string) error {
			_, err := d.pipe.Restock(ctx, stockID, false)
			return err
		},
		LanURLs: d.lanURLs,
		Log:     d.log.With("component", "jellyfin"),
	})
	d.photos = d.newPhotos()

	var err error
	d.docs, err = documents.New(documents.Options{
		DB:      d.db,
		Dir:     filepath.Join(d.cfg.StateDir, "documents"),
		Chatter: d.ollama,
		Config:  func(ctx context.Context) documents.Config { return d.ask.DocumentsConfig(ctx) },
		Log:     d.log.With("component", "documents"),
	})
	if err != nil {
		return fmt.Errorf("documents: %w", err)
	}
	d.ask, err = ask.New(ask.Options{
		DB:        d.db,
		Chatter:   d.ollama,
		Models:    d.askModels,
		Library:   kiwix.AskLibrary{S: d.kiwix},
		Places:    askPlaces{ix: d.index},
		Documents: d.docs,
		Log:       d.log.With("component", "ask"),
	})
	if err != nil {
		return fmt.Errorf("ask: %w", err)
	}

	if err := d.loadRetired(ctx); err != nil {
		return fmt.Errorf("retired items: %w", err)
	}
	env := func() *core.Env {
		return &core.Env{HTTP: d.client, Log: d.log.With("component", "pipeline"), Ollama: d.ollama}
	}
	d.planner = preflight.New(preflight.Config{
		DB:        d.db,
		Catalog:   d.stockCatalog,
		Registry:  d.reg,
		Volumes:   d.vols,
		Settings:  d.set.Get,
		Bus:       d.bus,
		Log:       d.log.With("component", "preflight"),
		Env:       env,
		Bandwidth: func() int64 { return d.pipe.Bandwidth() },
	})
	d.pipe = pipeline.New(pipeline.Config{
		DB:          d.db,
		Catalog:     d.stockCatalog,
		Registry:    d.reg,
		Services:    core.ServiceSet{kiwix.ServiceID: d.kiwix, ollama.ServiceID: d.ollama, search.ServiceID: search.NewService(d.index), maps.ServiceID: d.maps, jellyfin.ServiceID: d.media, immich.ServiceID: d.photos},
		Volumes:     d.vols,
		Prechecker:  d.planner,
		RetiredItem: d.retiredItem,
		Alerts:      d.al,
		Bus:         d.bus,
		Settings:    d.set.Get,
		Env:         env,
		Online:      d.mon.Online,
		LogDir:      d.cfg.LogDir,
		Log:         d.log.With("component", "pipeline"),
	})
	d.sched = scheduler.New(scheduler.Config{
		DB:           d.db,
		Catalog:      d.stockCatalog,
		Settings:     d.set.Get,
		Stock:        d.pipe,
		Online:       d.mon.Online,
		VolumeOnline: d.vols.Online,
		QueuePaused:  d.pipe.Paused,
		Bus:          d.bus,
		Log:          d.log.With("component", "scheduler"),
	})
	return nil
}

// boot waits for the stock list's volumes, puts what is stocked back into service, then starts the job queue, the
// planner and the scheduler.
func (d *Daemon) boot(ctx context.Context) {
	d.waitForVolumes(ctx)
	if ctx.Err() != nil {
		return
	}
	d.syncRetired(ctx)
	d.pipe.Reconcile(ctx)
	d.kiwix.Refresh(ctx)
	d.ollama.Refresh(ctx)
	d.maps.Refresh(ctx)
	d.media.Refresh(ctx)
	d.photos.Refresh(ctx)
	d.set.OnChange(func(model.Settings) {
		if ctx.Err() == nil {
			go d.ollama.Refresh(ctx)
		}
	})

	d.goRun(d.pipe.Run)
	d.goRun(d.planner.Run)
	d.goRun(d.sched.Run)
	d.goRun(d.watchStock)
	d.goRun(d.media.Run)
	d.goRun(d.photos.Run)
	d.docs.Start(ctx)
	if err := d.ask.Start(ctx); err != nil {
		d.log.Error("ask could not start", "component", "ask", "err", err)
	}
	d.log.Info("stock is up", "volumes", len(d.vols.List()))
}

// waitForVolumes waits up to VolumeWait for the volumes the stock list uses to mount.
func (d *Daemon) waitForVolumes(ctx context.Context) {
	if d.cfg.VolumeWait <= 0 {
		return
	}
	deadline := time.Now().Add(d.cfg.VolumeWait)
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for i := 0; ; i++ {
		missing := d.missingVolumes(ctx)
		if len(missing) == 0 || time.Now().After(deadline) {
			if len(missing) > 0 {
				d.log.Warn("volumes still missing; their entries are offline", "volumes", missing)
			}
			return
		}
		if i%5 == 0 {
			if err := d.vols.Refresh(ctx); err != nil {
				d.log.Warn("volume discovery failed", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (d *Daemon) missingVolumes(ctx context.Context) []string {
	entries, err := d.stockList(ctx)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if e.VolumeID == "" || seen[e.VolumeID] {
			continue
		}
		seen[e.VolumeID] = true
		if !d.vols.Online(e.VolumeID) {
			out = append(out, e.VolumeID)
		}
	}
	return out
}

// watchStock keeps services and retired items in step with volume and catalog changes.
func (d *Daemon) watchStock(ctx context.Context) {
	c, _, _, cancel := d.bus.Subscribe([]string{events.VolumeChanged, events.CatalogUpdated}, 0)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-c:
			if !ok {
				return
			}
			switch ev.Type {
			case events.CatalogUpdated:
				d.syncRetired(ctx)
			case events.VolumeChanged:
				d.kiwix.Refresh(ctx)
				d.ollama.Refresh(ctx)
				d.maps.Refresh(ctx)
				d.media.Refresh(ctx)
				d.photos.Refresh(ctx)
			}
		}
	}
}

func (d *Daemon) stopStock() {
	if d.ask != nil {
		d.ask.Close()
	}
	if d.docs != nil {
		d.docs.Close()
	}
	if d.sup != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		d.sup.Shutdown(ctx)
		cancel()
	}
	if d.index != nil {
		_ = d.index.CloseAll()
	}
}

// adminServices is the admin API's view of the services: the supervisor, plus Ollama's model state.
type adminServices struct {
	*supervisor.Supervisor
	o *ollama.Service
}

func (a adminServices) OllamaState(ctx context.Context) (string, *string, *bool) {
	return a.o.OllamaState(ctx)
}
func (a adminServices) LoadedModels(ctx context.Context) ([]string, error) {
	return a.o.LoadedModels(ctx)
}

func (d *Daemon) stockDeps(deps *adminapi.Deps) {
	deps.Pipeline = d.pipe
	deps.Scheduler = d.sched
	deps.Planner = d.planner
	deps.Services = adminServices{Supervisor: d.sup, o: d.ollama}
	deps.AI = d.ask
	deps.StockIDs = d.stockIDs
	deps.RetiredItem = d.retiredItem
	deps.ImportVolume = func(ctx context.Context, id string, m *volumes.Inventory) (any, any, error) {
		entries, jobs, err := d.pipe.ImportInventory(ctx, id, m)
		return entries, jobs, err
	}
	deps.Resolve = func(ctx context.Context, it *catalog.Item, variant string, params map[string]any) (*model.SizeResolution, error) {
		return d.planner.Resolve(ctx, it.ID, variant, model.Params(params))
	}
	deps.Bundle = d.bundle
}

func (d *Daemon) stockList(ctx context.Context) ([]model.StockEntry, error) {
	return store.List[model.StockEntry](ctx, d.db, store.KindStock, store.Query{})
}

func (d *Daemon) serviceList(ctx context.Context) []model.Service { return d.sup.Services(ctx) }

func (d *Daemon) stockIDs(itemID string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	entries, err := d.stockList(ctx)
	if err != nil {
		return nil
	}
	ids := []string{}
	for _, e := range entries {
		if e.ItemID == itemID {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

// bundle adds the stock list, the job queue and the services to the diagnostics bundle.
func (d *Daemon) bundle(ctx context.Context) map[string]any {
	out := map[string]any{"services.json": d.sup.Services(ctx)}
	if entries, err := d.stockList(ctx); err == nil {
		out["stock.json"] = entries
	}
	out["queue.json"] = d.pipe.Queue()
	return out
}

func (d *Daemon) mountMaps(mux *http.ServeMux) {
	maps.NewHandlers(d.maps).Mount(mux, portalapi.Prefix)
}

// mapSearchInfo reports the open search shards for GET /maps.
func (d *Daemon) mapSearchInfo(context.Context) maps.SearchInfo {
	shards := d.index.Shards()
	if len(shards) == 0 {
		r := d.searchReason()
		return maps.SearchInfo{Reason: &r}
	}
	info := maps.SearchInfo{Available: true}
	for _, s := range shards {
		info.Places = info.Places || s.Counts["places"] > 0
		info.Addresses = info.Addresses || s.Counts["addresses"] > 0
		info.Divisions = info.Divisions || s.Counts["divisions"] > 0
		if s.Release != "" && (info.Release == nil || s.Release > *info.Release) {
			rel := s.Release
			info.Release = &rel
		}
	}
	return info
}

func searchReasonText(reason string) string {
	switch reason {
	case "volume_offline":
		return "The drive holding the search index is offline"
	case "no_search_index":
		return "Maps are stocked without the place search index"
	}
	return "No search index stocked"
}

// askModels lists the stocked chat and embedding models for Ask.
func (d *Daemon) askModels(ctx context.Context) ([]ask.Model, error) {
	stocked, err := aimodel.List(ctx, d.db, d.stockCatalog())
	if err != nil {
		return nil, err
	}
	out := make([]ask.Model, 0, len(stocked))
	for _, s := range stocked {
		if s.Entry.State == model.StockOffline {
			continue
		}
		m := ask.Model{StockID: s.Entry.ID, Name: s.Name, Title: s.Entry.Title, RAMBytes: s.RAMBytes}
		if s.Item.Model != nil {
			m.Family, m.Capabilities, m.Roles, m.ContextLength = s.Item.Model.Family, s.Item.Model.Capabilities,
				s.Item.Model.Roles, s.Item.Model.ContextLength
		}
		out = append(out, m)
	}
	return out, nil
}
