// Package daemon wires harbord's components together and runs them.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adminapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ask"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/connectivity"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/docks"
	"github.com/atiannicelli/snug-harbor/harbord/internal/documents"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/gateway"
	"github.com/atiannicelli/snug-harbor/harbord/internal/httpx"
	"github.com/atiannicelli/snug-harbor/harbord/internal/lan"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifestsvc"
	"github.com/atiannicelli/snug-harbor/harbord/internal/pipeline"
	"github.com/atiannicelli/snug-harbor/harbord/internal/portalapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
	"github.com/atiannicelli/snug-harbor/harbord/internal/seaworthy"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/immich"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/jellyfin"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/kiwix"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/kolibri"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/maps"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/ollama"
	"github.com/atiannicelli/snug-harbor/harbord/internal/settings"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/stowplan"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
	"github.com/atiannicelli/snug-harbor/harbord/internal/web"
)

// ErrRestart is returned by Run when the admin API asked for a restart.
var ErrRestart = errors.New("restart requested")

// Daemon is a running harbord.
type Daemon struct {
	cfg     *config.Config
	log     *slog.Logger
	logw    io.Closer
	started time.Time

	db     *store.DB
	bus    *events.Bus
	client *http.Client
	guard  *httpx.Guard
	set    *settings.Store
	cat    *manifest.Store
	csvc   *manifestsvc.Service
	al     *alerts.Manager
	vols   *docks.Manager
	mon    *connectivity.Monitor
	gw     *gateway.Gateway
	lan    *lan.Manager
	rdy    *seaworthy.Runner
	admin  *adminapi.Server
	portal *portalapi.Server
	sock   net.Listener

	reg         *core.Registry
	sup         *supervisor.Supervisor
	kiwix       *kiwix.Service
	kolibri     *kolibri.Service
	ollama      *ollama.Service
	index       *search.Index
	maps        *maps.Service
	media       *jellyfin.Service
	photos      *immich.Service
	docs        *documents.Service
	ask         *ask.Service
	stowPlanner *stowplan.StowPlanner
	pipe        *pipeline.Pipeline
	sched       *scheduler.Scheduler

	retMu   sync.Mutex
	retired map[string]manifest.Supply
	retBase *manifest.Snapshot
	retSnap *manifest.Snapshot

	ctx     context.Context
	cancel  context.CancelFunc
	bg      sync.WaitGroup
	restart chan struct{}
	closers []func()
}

// New returns a daemon for cfg. Start or Run brings it up.
func New(cfg *config.Config) (*Daemon, error) {
	return &Daemon{cfg: cfg, restart: make(chan struct{}, 1)}, nil
}

// Run starts the daemon and serves until ctx ends or a restart is requested.
func (d *Daemon) Run(ctx context.Context) error {
	if err := d.Start(ctx); err != nil {
		if d.log != nil {
			d.log.Error("harbord failed to start", "err", err)
		}
		d.Stop()
		return err
	}
	var err error
	select {
	case <-ctx.Done():
	case <-d.restart:
		err = ErrRestart
	}
	d.log.Info("harbord stopping", "restart", err != nil)
	d.Stop()
	return err
}

// Start opens the state, starts every component and returns once the gateway and the admin socket are listening.
func (d *Daemon) Start(parent context.Context) error {
	cfg := d.cfg
	d.started = time.Now().UTC()
	d.ctx, d.cancel = context.WithCancel(parent)
	ctx := d.ctx
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}
	if err := d.openLog(); err != nil {
		return err
	}
	d.log.Info("harbord starting", "version", config.Version, "dev", cfg.Dev, "state_dir", cfg.StateDir,
		"offline", cfg.Offline)

	db, err := store.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("open state: %w", err)
	}
	d.db = db
	d.closers = append(d.closers, func() { db.Close() })
	d.bus = events.NewBus()
	d.client, d.guard = httpx.New(cfg)
	d.al = alerts.New(db, d.bus, d.log)

	if d.set, err = settings.Open(ctx, db, cfg.ManifestURL); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	d.cat = &manifest.Store{Dir: cfg.ManifestDir(), PublicKey: cfg.ManifestPublicKey, BundledDir: cfg.BundledManifest,
		LocalDir: cfg.LocalManifest, Client: d.client}
	if err := d.cat.Load(); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	d.csvc = manifestsvc.New(d.cat, db, d.bus, d.al, d.set, d.log)
	if err := d.csvc.Load(ctx); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}

	if err := d.openDocks(ctx); err != nil {
		return err
	}
	d.openNetwork()
	if err := d.openStores(ctx); err != nil {
		return err
	}
	d.openPortal()
	if err := d.openGateway(ctx); err != nil {
		return err
	}
	if err := d.lan.Start(ctx); err != nil {
		d.log.Warn("lan sharing could not be restored", "component", "gateway", "err", err)
	}
	d.openSeaworthy(ctx)
	if err := d.openAdmin(); err != nil {
		return err
	}
	d.goRun(func(ctx context.Context) { d.mon.Run(ctx) })
	d.goRun(func(ctx context.Context) { d.vols.Run(ctx, time.Minute) })
	d.goRun(func(ctx context.Context) { d.csvc.Run(ctx) })
	d.goRun(d.boot)
	return nil
}

// Stop shuts every component down. It is safe to call after a failed Start.
func (d *Daemon) Stop() {
	if d.cancel != nil {
		d.cancel()
	}
	d.stopStores()
	if d.lan != nil {
		d.lan.Stop()
	}
	if d.gw != nil {
		_ = d.gw.Close()
	}
	if d.sock != nil {
		_ = d.sock.Close()
	}
	d.bg.Wait()
	for i := len(d.closers) - 1; i >= 0; i-- {
		d.closers[i]()
	}
	d.closers = nil
	if d.logw != nil {
		_ = d.logw.Close()
		d.logw = nil
	}
}

func (d *Daemon) goRun(fn func(ctx context.Context)) {
	d.bg.Add(1)
	go func() {
		defer d.bg.Done()
		fn(d.ctx)
	}()
}

// GatewayURL is the gateway's loopback base URL.
func (d *Daemon) GatewayURL() string { return d.gw.LoopbackURL() }

// AdminHandler serves the admin API in process (tests).
func (d *Daemon) AdminHandler() http.Handler { return d.admin.Handler() }

// Guard is the outbound client's guard, which records every external request.
func (d *Daemon) Guard() *httpx.Guard { return d.guard }

func (d *Daemon) openDocks(ctx context.Context) error {
	var disc docks.Discoverer = &docks.SystemDiscoverer{}
	if d.cfg.Dev {
		for _, dir := range d.cfg.Docks {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		disc = &docks.DevDiscoverer{Dirs: d.cfg.Docks}
	}
	d.vols = docks.NewManager(disc, d.db, d.bus, d.log, nil, d.set.Reserve)
	if err := d.vols.Load(ctx); err != nil {
		return fmt.Errorf("docks: %w", err)
	}
	if err := d.vols.Refresh(ctx); err != nil {
		d.log.Warn("dock discovery failed", "err", err)
	}
	return nil
}

func (d *Daemon) openNetwork() {
	var probes []connectivity.Probe
	if len(d.cfg.ConnectivityProbes) > 0 {
		probes = connectivity.ProbesFromURLs(d.cfg.ConnectivityProbes)
	}
	d.mon = connectivity.New(connectivity.Options{
		Client:       connectivity.NewProbeClient(),
		Probes:       probes,
		ForceOffline: d.cfg.Offline,
		Bus:          d.bus,
		Alerts:       d.al,
		Log:          d.log.With("component", "connectivity"),
	})
}

func (d *Daemon) openGateway(ctx context.Context) error {
	d.gw = gateway.New(gateway.Options{
		Config:       d.cfg,
		Portal:       d.portal,
		MapFile:      d.mapFile,
		MapAssetsDir: d.mapAssetsDir,
		FilesDir:     d.filesDir,
		SourceDir:    d.sourceDir,
		Apps: map[string]gateway.App{
			"/learn/": {
				Addr: d.cfg.KolibriAddr(), Section: "learn", Title: "Learn", MaxBody: 64 << 20, SameOriginFrame: true,
				HTMLReplace: map[string]string{
					fmt.Sprintf(`"__zipContentPort":"%d"`, d.cfg.KolibriZipPort): `"__zipContentPort":""`,
				},
			},
			"/learn-zip/": {Addr: d.cfg.KolibriZipAddr(), Section: "learn", Title: "Learn", MaxBody: 64 << 20, SameOriginFrame: true},
			"/media/":     {Addr: d.cfg.JellyfinAddr(), Section: "media", Title: "Media", MaxBody: 64 << 20},
		},
		// Immich can't run under a path, so it gets a LAN port of its own. Phone backups upload whole videos.
		PortApps: []gateway.PortApp{{Port: d.cfg.PhotosPort,
			App: gateway.App{Addr: d.cfg.ImmichAddr(), Section: "photos", Title: "Photos", MaxBody: -1}}},
		SPA: web.FS(),
		Log: d.log,
	})
	if err := d.gw.Start(ctx); err != nil {
		return fmt.Errorf("gateway: %w", err)
	}
	d.sup.SetBuiltin(supervisor.Builtin{Info: supervisor.Info{ID: "gateway", Title: "Gateway", Phase: "mvp", Path: "/",
		Port: d.gw.Port()}})
	d.lan = lan.New(lan.Options{
		Config:  d.cfg,
		KV:      d.db,
		Bus:     d.bus,
		Alerts:  d.al,
		Gateway: d.gw,
		Monitor: d.mon,
		Log:     d.log.With("component", "gateway"),
	})
	d.log.Info("gateway listening", "component", "gateway", "url", d.gw.LoopbackURL())
	return nil
}

func (d *Daemon) openAdmin() error {
	d.admin = adminapi.New(d.adminDeps())
	mux := d.admin.Mux()
	lan.Handlers{M: d.lan}.Mount(mux, adminapi.Prefix)
	connectivity.Handlers{M: d.mon}.Mount(mux, adminapi.Prefix)
	d.rdy.Mount(mux, adminapi.Prefix)
	d.media.MountAdmin(mux, adminapi.Prefix)
	d.photos.MountAdmin(mux, adminapi.Prefix)
	d.mountAdminExtras(mux)
	l, err := adminapi.Listen(d.cfg.Socket, d.cfg.SocketGroup, d.log)
	if err != nil {
		return fmt.Errorf("admin socket: %w", err)
	}
	d.sock = l
	d.goRun(func(ctx context.Context) {
		if err := d.admin.Serve(ctx, l); err != nil {
			d.log.Error("admin API stopped", "err", err)
		}
	})
	d.log.Info("admin API listening", "socket", d.cfg.Socket)
	return nil
}

func (d *Daemon) adminDeps() adminapi.Deps {
	deps := adminapi.Deps{
		Config:      d.cfg,
		DB:          d.db,
		Bus:         d.bus,
		Log:         d.log,
		Manifest:    d.csvc,
		Docks:       d.vols,
		Alerts:      d.al,
		Settings:    d.set,
		StartedAt:   d.started,
		GatewayPort: d.gw.Port,
		Restart: func() {
			select {
			case d.restart <- struct{}{}:
			default:
			}
		},
	}
	d.storeDeps(&deps)
	return deps
}

func (d *Daemon) openSeaworthy(ctx context.Context) {
	d.rdy = seaworthy.New(ctx, seaworthy.Config{
		DB:           d.db,
		Bus:          d.bus,
		Log:          d.log.With("component", "seaworthy"),
		Server:       &seaworthy.Server{Dev: d.cfg.Dev, ConfirmedAddress: d.lan.ConfirmedAddress},
		Services:     d.serviceList,
		Stores:       d.storeList,
		Docks:        d.vols.List,
		DockRoot:     d.vols.Root,
		Gateway:      d.gw.LoopbackURL,
		HTTP:         loopbackClient(),
		Endpoints:    d.seaworthyEndpoints,
		Portal:       web.FS(),
		Probes:       d.seaworthyProbes(),
		Connectivity: func() string { return d.mon.Status().State },
		AutoShare: func() (bool, time.Duration) {
			s := d.lan.Settings()
			switch s.ShareMode {
			case lan.ModeHome:
				return true, 0
			case lan.ModeOutage:
				return true, time.Duration(s.OfflineMinutes) * time.Minute
			}
			return false, 0
		},
		HomeNetwork: d.lan.OnHomeNetwork,
		Sharing:     d.lan.Sharing,
	})
	if err := d.rdy.Recover(ctx); err != nil {
		d.log.Warn("seaworthiness recovery failed", "err", err)
	}
}

// loopbackClient reaches only this Mac; it never goes through the offline guard.
func loopbackClient() *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, _, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
					return nil, fmt.Errorf("refusing non-loopback address %s", addr)
				}
				return dialer.DialContext(ctx, network, addr)
			},
		},
	}
}
