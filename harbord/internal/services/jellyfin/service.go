// Package jellyfin runs the stowed Jellyfin media server under the supervisor, completes its first-run setup
// through Jellyfin's API, keeps its libraries pointed at the Snug Harbor media folders, manages the accounts of the
// people in Settings › Media, and backs up Jellyfin's data before every version switch.
package jellyfin

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

const (
	// ServiceID is the manifest serve.service and admin ServiceId of Jellyfin.
	ServiceID = "jellyfin"
	// ServerItem is the supply of the Jellyfin server.
	ServerItem = "jellyfin"
	// FFmpegItem is the supply of Jellyfin's FFmpeg build, which the server requires.
	FFmpegItem = "runtime-jellyfin-ffmpeg"

	// basePath is Jellyfin's base URL, and the gateway path it is served under.
	basePath = "/media"

	stateKey  = "jellyfin"
	peopleKey = "media/people"

	reasonNoServer     = "Jellyfin is not stowed"
	reasonNoFFmpeg     = "Waiting for jellyfin-ffmpeg"
	reasonDriveOffline = "The media drive is offline"
	reasonSwitching    = "Backing up before switching versions"
)

// Alert codes raised by the media service.
const (
	AlertUpgradeWaiting = alerts.MediaUpgradeWaiting
	AlertNotBackedUp    = alerts.MediaNotBackedUp
	AlertSetupFailed    = alerts.MediaSetupFailed
)

// KV is the daemon's key-value store.
type KV interface {
	GetKV(ctx context.Context, key string, v any) (bool, error)
	PutKV(ctx context.Context, key string, v any) error
}

// Options configure the Jellyfin service.
type Options struct {
	Config     *config.Config
	Supervisor *supervisor.Supervisor
	KV         KV
	// DockRoot returns the Snug Harbor folder of an online dock.
	DockRoot func(id string) (string, bool)
	// Dock returns a known dock.
	Dock   func(id string) (model.Dock, bool)
	Alerts alerts.Raiser
	// Snug Harbor resupplies one entry (an approved upgrade). Optional.
	Resupply func(ctx context.Context, storeID string) error
	// Run runs a system command (tmutil, chmod, cp). By default, os/exec.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// LanURLs returns the gateway's home-network addresses, such as http://harbor.local/. Optional.
	LanURLs func() []string
	// BaseURL is Jellyfin's origin. By default, http://Config.JellyfinAddr().
	BaseURL string
	Log     *slog.Logger
	Now     func() time.Time
}

// Service is the jellyfin core.Service (the server and its FFmpeg) and harbord's client of Jellyfin's API.
type Service struct {
	cfg      *config.Config
	proc     *supervisor.Process
	kv       KV
	root     func(string) (string, bool)
	dock     func(string) (model.Dock, bool)
	alerts   alerts.Raiser
	resupply func(context.Context, string) error
	lanURLs  func() []string
	run      func(context.Context, string, ...string) ([]byte, error)
	base     string
	client   *http.Client
	log      *slog.Logger
	now      func() time.Time
	kick     chan struct{}

	// filesSeen and filesAsked are scanNewFiles' memory of the empty libraries' folders.
	filesSeen, filesAsked map[string]folderFiles

	// switchMu serialises version switches, rollbacks and the data step of Activate.
	switchMu sync.Mutex
	// setupMu serialises setup runs and account changes.
	setupMu sync.Mutex
	// stMu guards st, the cached copy of the stored state.
	stMu sync.Mutex

	mu        sync.Mutex
	switching bool
	server    *serverEntry
	ffmpeg    *ffmpegEntry
	st        *state
	setupErr  string
	usage     usageCache
	tm        tmCache
	lastAlert time.Time
	photos    AccountProvider
	learn     AccountProvider
}

type serverEntry struct {
	storeID, dir, binary, web, version, dockID string
}

type ffmpegEntry struct {
	storeID, dir, binary, version string
}

var (
	_ core.Service     = (*Service)(nil)
	_ core.UpgradeGate = (*Service)(nil)
	_ core.SlowHealth  = (*Service)(nil)
)

// New returns the Jellyfin service and registers jellyfin with the supervisor.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.BaseURL == "" {
		o.BaseURL = "http://" + o.Config.JellyfinAddr()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Run == nil {
		o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		}
	}
	if o.DockRoot == nil {
		o.DockRoot = func(string) (string, bool) { return "", false }
	}
	if o.Dock == nil {
		o.Dock = func(string) (model.Dock, bool) { return model.Dock{}, false }
	}
	s := &Service{
		cfg:      o.Config,
		kv:       o.KV,
		root:     o.DockRoot,
		dock:     o.Dock,
		alerts:   o.Alerts,
		resupply: o.Resupply,
		lanURLs:  o.LanURLs,
		run:      o.Run,
		base:     strings.TrimRight(o.BaseURL, "/"),
		client:   &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}},
		log:      o.Log.With("service", ServiceID),
		now:      o.Now,
		kick:     make(chan struct{}, 1),

		filesSeen:  map[string]folderFiles{},
		filesAsked: map[string]folderFiles{},
	}
	s.proc = o.Supervisor.Register(supervisor.Info{ID: ServiceID, Title: "Jellyfin", Phase: "2", Path: basePath, Port: o.Config.JellyfinPort})
	return s
}

// ID implements core.Service.
func (s *Service) ID() string { return ServiceID }

// Process returns the supervised jellyfin process.
func (s *Service) Process() *supervisor.Process { return s.proc }

// HealthTimeout implements core.SlowHealth: a new major version can spend minutes migrating its database.
func (s *Service) HealthTimeout() time.Duration { return 15 * time.Minute }

func supplyID(sv core.Served) string {
	if sv.Item != nil {
		return sv.Item.ID
	}
	if sv.Entry != nil {
		return sv.Entry.SupplyID
	}
	return ""
}

func entryVersion(e *model.StoreEntry) string {
	if e == nil || e.Version == nil {
		return ""
	}
	return *e.Version
}

// Activate implements core.Service. FFmpeg sets the transcoder; the server backs up or restores Jellyfin's data when
// its version changes, then starts.
func (s *Service) Activate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return fmt.Errorf("jellyfin: activate without an entry: %w", core.ErrFormat)
	}
	switch supplyID(sv) {
	case FFmpegItem:
		bin, err := findBinary(sv.Dir, "ffmpeg")
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.ffmpeg = &ffmpegEntry{storeID: sv.Entry.ID, dir: sv.Dir, binary: bin, version: entryVersion(sv.Entry)}
		s.mu.Unlock()
		s.Refresh(ctx)
		return nil
	case ServerItem:
	default:
		return fmt.Errorf("jellyfin: unknown item %s: %w", supplyID(sv), core.ErrFormat)
	}
	bin, err := findBinary(sv.Dir, "jellyfin")
	if err != nil {
		return err
	}
	web := filepath.Join(filepath.Dir(bin), "jellyfin-web")
	if st, err := os.Stat(web); err != nil || !st.IsDir() {
		return fmt.Errorf("jellyfin: no jellyfin-web next to %s: %w", bin, core.ErrFormat)
	}
	next := &serverEntry{storeID: sv.Entry.ID, dir: sv.Dir, binary: bin, web: web,
		version: entryVersion(sv.Entry), dockID: sv.Entry.DockID}
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	s.mu.Lock()
	prev := s.server
	s.mu.Unlock()
	if err := s.prepareData(ctx, prev, next); err != nil {
		return err
	}
	s.mu.Lock()
	s.server = next
	s.mu.Unlock()
	s.Refresh(ctx)
	s.Kick()
	return nil
}

// Deactivate implements core.Service. Jellyfin's data stays, so stowing it again picks up where it left off.
func (s *Service) Deactivate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return nil
	}
	s.mu.Lock()
	switch supplyID(sv) {
	case FFmpegItem:
		if s.ffmpeg != nil && s.ffmpeg.storeID == sv.Entry.ID && (sv.Dir == "" || sv.Dir == s.ffmpeg.dir) {
			s.ffmpeg = nil
		}
	case ServerItem:
		if s.server != nil && s.server.storeID == sv.Entry.ID && (sv.Dir == "" || sv.Dir == s.server.dir) {
			s.server = nil
		}
	}
	s.mu.Unlock()
	s.Refresh(ctx)
	return nil
}

// Health implements core.Service. FFmpeg must be in place; the server must answer with the version just activated
// (it may first spend minutes migrating its database).
func (s *Service) Health(ctx context.Context, sv core.Served) error {
	if supplyID(sv) == FFmpegItem {
		s.mu.Lock()
		ff := s.ffmpeg
		s.mu.Unlock()
		if ff == nil {
			return fmt.Errorf("jellyfin: ffmpeg not active: %w", core.ErrNotFound)
		}
		_, err := os.Stat(ff.binary)
		return err
	}
	s.mu.Lock()
	srv, ff := s.server, s.ffmpeg
	s.mu.Unlock()
	if srv == nil {
		return fmt.Errorf("jellyfin: server not active: %w", core.ErrNotFound)
	}
	if _, err := os.Stat(srv.binary); err != nil {
		return fmt.Errorf("jellyfin: %w", err)
	}
	if ff == nil || !s.driveOnline(srv) {
		// Not running yet: there's nothing more to check until FFmpeg is stowed and the drive is back.
		return nil
	}
	if err := s.proc.WaitRunning(ctx); err != nil {
		return fmt.Errorf("jellyfin: %w", err)
	}
	info, err := s.publicInfo(ctx)
	if err != nil {
		return err
	}
	want := srv.version
	if rb := s.state(ctx).RolledBack; rb != nil {
		want = rb.To
	}
	if want != "" && info.Version != want && !strings.HasPrefix(info.Version, want+".") {
		return fmt.Errorf("jellyfin: running version %s, expected %s", info.Version, want)
	}
	s.Kick()
	return nil
}

func (s *Service) driveOnline(srv *serverEntry) bool {
	_, ok := s.root(srv.dockID)
	return ok
}

// MediaDir returns the media folder root on the media drive, or false while the drive is offline or Jellyfin isn't
// stowed.
func (s *Service) MediaDir() (string, bool) {
	s.mu.Lock()
	srv := s.server
	s.mu.Unlock()
	if srv == nil {
		return "", false
	}
	root, ok := s.root(srv.dockID)
	if !ok {
		return "", false
	}
	return filepath.Join(root, "Media"), true
}

// Refresh re-applies the binaries, media drive and wanted state, for example after a dock comes back.
func (s *Service) Refresh(ctx context.Context) {
	s.mu.Lock()
	srv, ff, switching := s.server, s.ffmpeg, s.switching
	s.mu.Unlock()
	if switching {
		return
	}
	if srv == nil {
		s.proc.SetServing(0)
		s.proc.SetSpec(nil, reasonNoServer)
		return
	}
	s.proc.SetServing(1)
	root, online := s.root(srv.dockID)
	if !online {
		s.proc.Want(false, reasonDriveOffline)
		return
	}
	if ff == nil {
		s.proc.SetSpec(nil, reasonNoFFmpeg)
		return
	}
	st := s.state(ctx)
	binary, web, version := srv.binary, srv.web, srv.version
	if rb := st.RolledBack; rb != nil {
		if b, w, ok := s.backupServer(rb.To); ok {
			binary, web, version = b, w, rb.To
		}
	}
	jd := s.cfg.JellyfinDir()
	cache := filepath.Join(root, "cache", "jellyfin")
	for _, d := range []string{filepath.Join(jd, "data"), filepath.Join(jd, "config"), filepath.Join(jd, "log"), cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			s.log.Warn("jellyfin: create directory", "dir", d, "err", err)
		}
	}
	if _, err := s.ensureMediaFolders(ctx, filepath.Join(root, "Media")); err != nil {
		s.log.Warn("jellyfin: media folders", "err", err)
	}
	if err := writeNetworkXML(filepath.Join(jd, "config", "network.xml"), s.cfg.JellyfinPort); err != nil {
		s.log.Warn("jellyfin: write network.xml", "err", err)
	}
	s.proc.SetSpec(&supervisor.Spec{
		Binary: binary,
		Args: []string{
			"--datadir", filepath.Join(jd, "data"),
			"--configdir", filepath.Join(jd, "config"),
			"--cachedir", cache,
			"--logdir", filepath.Join(jd, "log"),
			"--webdir", web,
			"--ffmpeg", ff.binary,
			"--service",
			"--nonetchange",
		},
		Env:          []string{"HOME=" + jd, "DOTNET_CLI_TELEMETRY_OPTOUT=1"},
		Dir:          jd,
		Version:      version,
		Probe:        supervisor.HTTPProbe(s.client, s.base+basePath+"/health"),
		StartTimeout: 15 * time.Minute,
	}, "")
	s.proc.Want(true, "")
}

// stop stops Jellyfin and waits until it has exited, so its data can be copied.
func (s *Service) stop(ctx context.Context) error {
	s.proc.Want(false, reasonSwitching)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		switch s.proc.State() {
		case supervisor.Running, supervisor.Starting, supervisor.Stopping, supervisor.Unhealthy:
		default:
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("jellyfin: waiting for it to stop: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Kick asks the setup loop to run now.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Run completes Jellyfin's setup whenever it runs and something is left to do, keeps the libraries pointed at the
// media folders, has Jellyfin scan files added to empty libraries, and checks the media is backed up. It returns
// when ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if s.proc.State() == supervisor.Running {
			sctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			s.ensureSetup(sctx)
			s.scanNewFiles(sctx)
			cancel()
		}
		s.checkBackups(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		case <-t.C:
		}
	}
}

func findBinary(dir, name string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("jellyfin: no directory: %w", core.ErrFormat)
	}
	var found string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != name {
			return nil
		}
		st, err := os.Stat(p)
		if err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("jellyfin: scan %s: %w", dir, err)
	}
	if found == "" {
		return "", fmt.Errorf("jellyfin: %s not found in %s: %w", name, dir, core.ErrFormat)
	}
	return found, nil
}
