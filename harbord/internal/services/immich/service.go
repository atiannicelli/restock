// Package immich runs the stocked Immich photo server in Apple's container runtime, through harbord's containers
// agent (internal/containers). It builds the four-container stack from the stocked images, completes Immich's setup
// through its API, points Immich's map at Snug Harbor's own tiles, manages the people's Immich accounts, and dumps the
// database and copies the Postgres volume before every version switch.
package immich

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/containerimage"
	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/containers"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

const (
	// ServiceID is the catalog serve.service and admin ServiceId of Immich.
	ServiceID = "immich"
	// ServerItem is the catalog item of Immich's four container images.
	ServerItem = "immich"
	// VMItem is the kernel and init image the container runtime boots its VMs with.
	VMItem = "runtime-container-vm"
	// ModelsItem is Immich's machine-learning models.
	ModelsItem = "immich-ml-models"
	// RuntimeItem is Apple's container installer package, which the Mac app installs through harbor-helper.
	RuntimeItem = "runtime-container"

	// AgentLabel is the containers agent's launchd label.
	AgentLabel = "io.github.atiannicelli.snug-harbor.containers"

	// MemoryReserve is what Immich's containers can use, which harbord's memory check keeps free of models.
	MemoryReserve int64 = 6_300_000_000

	stateKey = "immich"

	reasonNotStocked   = "Immich is not stocked"
	reasonNoRuntime    = "Apple's container runtime isn't installed. Install it from the Snug Harbor app."
	reasonNoVM         = "Waiting for the container VM files"
	reasonDriveOffline = "The media drive is offline"
	reasonSwitching    = "Backing up before switching versions"
	reasonStopped      = "Stopped from Services"
	// ReasonWaitingForLogin is shown while the container runtime waits for the admin to log in to the Mac.
	ReasonWaitingForLogin = "Photos starts when the admin logs in to the Mac"
)

// KV is the daemon's key-value store.
type KV interface {
	GetKV(ctx context.Context, key string, v any) (bool, error)
	PutKV(ctx context.Context, key string, v any) error
}

// Agent is the containers agent's API (containers.Client).
type Agent interface {
	Status(ctx context.Context) (containers.Status, error)
	SetStack(ctx context.Context, s *containers.Stack) (containers.Status, error)
	Exec(ctx context.Context, r containers.ExecRequest) error
	BackupVolume(ctx context.Context, volume, path string) error
	RestoreVolume(ctx context.Context, volume, path string) error
}

// Launcher loads and unloads the containers agent (containers.Launcher).
type Launcher interface {
	Ensure(ctx context.Context) error
	Remove(ctx context.Context) error
}

// Options configure the Immich service.
type Options struct {
	Config *config.Config
	KV     KV
	// VolumeRoot returns the Snug Harbor folder of an online volume.
	VolumeRoot func(id string) (string, bool)
	// Volume returns a known volume.
	Volume func(id string) (model.Volume, bool)
	Alerts alerts.Raiser
	// Snug Harbor restocks one entry (an approved upgrade). Optional.
	Restock func(ctx context.Context, stockID string) error
	// LanURLs returns the gateway's home-network addresses, such as http://harbor.local/. Optional.
	LanURLs func() []string
	// MapStyle returns the URLs of Snug Harbor's light and dark map styles, or false while no map is stocked. Optional.
	MapStyle func() (light, dark string, ok bool)
	// TimeMachine checks whether Time Machine backs up paths (jellyfin.Service.CheckTimeMachine). Optional.
	TimeMachine func(ctx context.Context, paths []string) TimeMachine
	Agent       Agent
	Launcher    Launcher
	// Run runs a system command (chmod, cp). By default, os/exec.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// BaseURL is Immich's origin. By default, http://Config.ImmichAddr().
	BaseURL string
	// TZ is the time zone for Immich's containers. By default, the Mac's.
	TZ  string
	Log *slog.Logger
	Now func() time.Time
}

// Service is the immich core.Service: Immich's images, the container VM files, the models and the runtime.
type Service struct {
	cfg         *config.Config
	kv          KV
	root        func(string) (string, bool)
	volume      func(string) (model.Volume, bool)
	alerts      alerts.Raiser
	restock     func(context.Context, string) error
	lanURLs     func() []string
	mapStyle    func() (string, string, bool)
	timeMachine func(context.Context, []string) TimeMachine
	agent       Agent
	launcher    Launcher
	run         func(context.Context, string, ...string) ([]byte, error)
	base        string
	tz          string
	client      *http.Client
	log         *slog.Logger
	now         func() time.Time
	kick        chan struct{}

	// switchMu serialises version switches, rollbacks and the data step of Activate.
	switchMu sync.Mutex
	// setupMu serialises setup runs and account changes.
	setupMu sync.Mutex
	// stMu guards st, the cached copy of the stored state.
	stMu sync.Mutex
	st   *state

	mu        sync.Mutex
	switching bool
	server    *serverEntry
	vm        *vmEntry
	models    *modelsEntry
	runtime   string
	runtimePk string
	installed installedCache
	agentUp   bool
	last      containers.Status
	reason    string
	setupErr  string
	apiKey    string
	lastAlert time.Time
	usage     usageCache
	tm        tmCache
}

// serverEntry is the stocked immich item: its images.tar and the image of each part.
type serverEntry struct {
	stockID, dir, version, volumeID string
	images                          Images
}

// Images are the image names of Immich's four parts.
type Images struct {
	Server   string `json:"server"`
	ML       string `json:"ml"`
	Postgres string `json:"postgres"`
	Valkey   string `json:"valkey"`
}

func (i Images) complete() bool {
	return i.Server != "" && i.ML != "" && i.Postgres != "" && i.Valkey != ""
}

func (i Images) list() []string { return []string{i.Valkey, i.Postgres, i.ML, i.Server} }

type vmEntry struct {
	dir, kernel, archive string
	images               []string
}

type modelsEntry struct {
	dir, version string
	// revision is the folder the models sit under in the cache, which Immich's machine learning reads.
	revision string
}

var (
	_ core.Service     = (*Service)(nil)
	_ core.UpgradeGate = (*Service)(nil)
	_ core.SlowHealth  = (*Service)(nil)
)

// New returns the Immich service.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.BaseURL == "" {
		o.BaseURL = "http://" + o.Config.ImmichAddr()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Run == nil {
		o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		}
	}
	if o.VolumeRoot == nil {
		o.VolumeRoot = func(string) (string, bool) { return "", false }
	}
	if o.Volume == nil {
		o.Volume = func(string) (model.Volume, bool) { return model.Volume{}, false }
	}
	if o.TZ == "" {
		o.TZ = localTZ()
	}
	return &Service{
		cfg: o.Config, kv: o.KV, root: o.VolumeRoot, volume: o.Volume, alerts: o.Alerts, restock: o.Restock,
		lanURLs: o.LanURLs, mapStyle: o.MapStyle, timeMachine: o.TimeMachine, agent: o.Agent, launcher: o.Launcher,
		run: o.Run, base: strings.TrimRight(o.BaseURL, "/"), tz: o.TZ,
		client: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 4,
			IdleConnTimeout: 30 * time.Second}},
		log: o.Log.With("service", ServiceID), now: o.Now, kick: make(chan struct{}, 1),
	}
}

// localTZ is the Mac's time zone name, from /etc/localtime.
func localTZ() string {
	if p, err := os.Readlink("/etc/localtime"); err == nil {
		if _, tz, ok := strings.Cut(p, "zoneinfo/"); ok {
			return tz
		}
	}
	return "UTC"
}

// ID implements core.Service.
func (s *Service) ID() string { return ServiceID }

// HealthTimeout implements core.SlowHealth: the first start loads 4 GB of images, and a new major version can spend
// minutes migrating its database.
func (s *Service) HealthTimeout() time.Duration { return 30 * time.Minute }

func itemID(sv core.Served) string {
	if sv.Item != nil {
		return sv.Item.ID
	}
	if sv.Entry != nil {
		return sv.Entry.ItemID
	}
	return ""
}

func entryVersion(e *model.StockEntry) string {
	if e == nil || e.Version == nil {
		return ""
	}
	return *e.Version
}

// modelsRevision is the folder Immich's machine learning reads the stocked models under. It is the revision the
// hf-models adapter recorded on the entry (the same value that named the folder when the models were written), or,
// for an entry without it, the one folder name the stocked models carry.
func modelsRevision(sv core.Served) string {
	if sv.Entry != nil {
		if r := sv.Entry.Internal.Meta["revision"]; r != "" {
			return r
		}
	}
	return revisionFromDir(sv.Dir)
}

// revisionFromDir finds the revision folder in a stocked models tree, <dir>/<task>/<model>/<revision>.
func revisionFromDir(dir string) string {
	tasks, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, task := range tasks {
		if !task.IsDir() || strings.HasPrefix(task.Name(), ".") {
			continue
		}
		models, err := os.ReadDir(filepath.Join(dir, task.Name()))
		if err != nil {
			continue
		}
		for _, md := range models {
			if !md.IsDir() || strings.HasPrefix(md.Name(), ".") {
				continue
			}
			revs, err := os.ReadDir(filepath.Join(dir, task.Name(), md.Name()))
			if err != nil {
				continue
			}
			for _, rd := range revs {
				if rd.IsDir() && !strings.HasPrefix(rd.Name(), ".") {
					return rd.Name()
				}
			}
		}
	}
	return ""
}

// readImages finds each part's image in an images.tar by its repository.
func readImages(archive string) (Images, error) {
	names, err := containerimage.ImageNames(archive)
	if err != nil {
		return Images{}, err
	}
	var im Images
	for _, n := range names {
		repo, _, _ := strings.Cut(n[strings.LastIndex(n, "/")+1:], ":")
		switch repo {
		case "immich-server":
			im.Server = n
		case "immich-machine-learning":
			im.ML = n
		case "postgres":
			im.Postgres = n
		case "valkey":
			im.Valkey = n
		}
	}
	if !im.complete() {
		return im, fmt.Errorf("immich: %s lacks one of Immich's four images (has %v): %w", archive, names, core.ErrFormat)
	}
	return im, nil
}

// Activate implements core.Service.
func (s *Service) Activate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return fmt.Errorf("immich: activate without an entry: %w", core.ErrFormat)
	}
	switch itemID(sv) {
	case RuntimeItem:
		pkg := ""
		for _, f := range sv.Files {
			if strings.HasSuffix(f, ".pkg") {
				pkg = filepath.Join(sv.Dir, filepath.FromSlash(f))
			}
		}
		s.mu.Lock()
		s.runtime, s.runtimePk = entryVersion(sv.Entry), pkg
		s.mu.Unlock()
		s.Refresh(ctx)
		return nil
	case VMItem:
		vm := &vmEntry{dir: sv.Dir, kernel: filepath.Join(sv.Dir, filepath.FromSlash(containerimage.KernelFile)),
			archive: filepath.Join(sv.Dir, containerimage.ImagesFile)}
		if _, err := os.Stat(vm.kernel); err != nil {
			return fmt.Errorf("immich: no kernel in %s: %w", sv.Dir, core.ErrFormat)
		}
		names, err := containerimage.ImageNames(vm.archive)
		if err != nil {
			return err
		}
		vm.images = names
		s.mu.Lock()
		s.vm = vm
		s.mu.Unlock()
		s.Refresh(ctx)
		return nil
	case ModelsItem:
		m := &modelsEntry{dir: sv.Dir, version: entryVersion(sv.Entry), revision: modelsRevision(sv)}
		if err := s.installModels(ctx, m); err != nil {
			return err
		}
		s.mu.Lock()
		s.models = m
		s.mu.Unlock()
		s.Refresh(ctx)
		return nil
	case ServerItem:
	default:
		return fmt.Errorf("immich: unknown item %s: %w", itemID(sv), core.ErrFormat)
	}
	im, err := readImages(filepath.Join(sv.Dir, containerimage.ImagesFile))
	if err != nil {
		return err
	}
	next := &serverEntry{stockID: sv.Entry.ID, dir: sv.Dir, version: entryVersion(sv.Entry),
		volumeID: sv.Entry.VolumeID, images: im}
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	if err := s.prepareData(ctx, next); err != nil {
		return err
	}
	s.mu.Lock()
	s.server = next
	s.mu.Unlock()
	s.Refresh(ctx)
	s.Kick()
	return nil
}

// Deactivate implements core.Service. The database and photos stay, so stocking Immich again picks up where it left
// off. Unstocking the server stops the stack and unloads the containers agent.
func (s *Service) Deactivate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return nil
	}
	s.mu.Lock()
	switch itemID(sv) {
	case RuntimeItem:
		s.runtime, s.runtimePk = "", ""
	case VMItem:
		if s.vm != nil && (sv.Dir == "" || sv.Dir == s.vm.dir) {
			s.vm = nil
		}
	case ModelsItem:
		if s.models != nil && (sv.Dir == "" || sv.Dir == s.models.dir) {
			s.models = nil
		}
	case ServerItem:
		if s.server != nil && s.server.stockID == sv.Entry.ID && (sv.Dir == "" || sv.Dir == s.server.dir) {
			s.server = nil
		}
	}
	s.mu.Unlock()
	s.Refresh(ctx)
	return nil
}

// Health implements core.Service. The server must come up with the version just activated. While it can't run yet
// (no runtime, VM files or drive, or nobody logged in when the runtime needs a login), there's nothing to check.
func (s *Service) Health(ctx context.Context, sv core.Served) error {
	if itemID(sv) != ServerItem {
		return nil
	}
	s.mu.Lock()
	srv := s.server
	s.mu.Unlock()
	if srv == nil {
		return fmt.Errorf("immich: server not active: %w", core.ErrNotFound)
	}
	if s.blocked(ctx) != "" {
		return nil
	}
	want := srv.version
	if rb := s.state(ctx).RolledBack; rb != nil {
		want = rb.To
	}
	for {
		st, err := s.agentStatus(ctx)
		switch {
		case err != nil:
		case st.State == containers.StateWaitingForLogin:
			return nil
		case st.State == containers.StateFailed:
			return fmt.Errorf("immich: %s", st.Reason)
		case st.State == containers.StateRunning:
			v, err := s.serverVersion(ctx)
			if err == nil {
				if want != "" && strings.TrimPrefix(v, "v") != strings.TrimPrefix(want, "v") {
					return fmt.Errorf("immich: running version %s, expected %s", v, want)
				}
				s.Kick()
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("immich: waiting for it to start: %w", ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

// runtimeInstalled reports whether Apple's container CLI is installed.
func (s *Service) runtimeInstalled() bool {
	st, err := os.Stat(s.cfg.ContainerPath)
	return err == nil && st.Mode().IsRegular()
}

// installedCache is the installed runtime's version, read again when the CLI changes.
type installedCache struct {
	mod     time.Time
	size    int64
	version string
}

// InstalledRuntime is the version of Apple's container CLI installed on the Mac, or "" when there's none or it
// can't tell.
func (s *Service) InstalledRuntime(ctx context.Context) string {
	st, err := os.Stat(s.cfg.ContainerPath)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	s.mu.Lock()
	c := s.installed
	s.mu.Unlock()
	if c.mod.Equal(st.ModTime()) && c.size == st.Size() {
		return c.version
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, s.cfg.ContainerPath, "--version").Output()
	if err != nil {
		return ""
	}
	v := parseRuntimeVersion(string(out))
	s.mu.Lock()
	s.installed = installedCache{mod: st.ModTime(), size: st.Size(), version: v}
	s.mu.Unlock()
	return v
}

// parseRuntimeVersion reads "container CLI version 1.7.1 (build: release, commit: a15b460)".
func parseRuntimeVersion(out string) string {
	f := strings.Fields(out)
	for i, w := range f {
		if w == "version" && i+1 < len(f) {
			return f[i+1]
		}
	}
	return ""
}

// blocked returns why Immich can't run now, or "".
func (s *Service) blocked(ctx context.Context) string {
	s.mu.Lock()
	srv, vm, switching := s.server, s.vm, s.switching
	s.mu.Unlock()
	switch {
	case srv == nil:
		return reasonNotStocked
	case switching:
		return reasonSwitching
	case !s.runtimeInstalled():
		return reasonNoRuntime
	case vm == nil:
		return reasonNoVM
	}
	if _, ok := s.root(srv.volumeID); !ok {
		return reasonDriveOffline
	}
	if s.state(ctx).UserStopped {
		return reasonStopped
	}
	return ""
}

// Refresh re-applies what is stocked, the media drive and the wanted state: it loads the containers agent and
// hands it the stack, or stops the stack, or unloads the agent once Immich isn't stocked.
func (s *Service) Refresh(ctx context.Context) {
	s.mu.Lock()
	srv, vm, switching := s.server, s.vm, s.switching
	revision := ""
	if s.models != nil {
		revision = s.models.revision
	}
	s.mu.Unlock()
	if switching {
		return
	}
	reason := s.blocked(ctx)
	s.mu.Lock()
	s.reason = reason
	s.mu.Unlock()
	if srv == nil {
		sysinfo.Reserve(ServiceID, 0)
		s.stopAgent(ctx)
		s.resolveBackupAlert(ctx)
		return
	}
	sysinfo.Reserve(ServiceID, MemoryReserve)
	if reason == reasonNoRuntime {
		return
	}
	if reason != "" {
		s.setStack(ctx, nil)
		return
	}
	stack, err := s.stack(ctx, srv, vm, revision)
	if err != nil {
		s.log.Warn("immich: build the stack", "err", err)
		return
	}
	if s.launcher != nil {
		if err := s.launcher.Ensure(ctx); err != nil {
			s.log.Warn("immich: load the containers agent", "err", err)
			return
		}
	}
	s.setStack(ctx, stack)
}

// stack builds the stack for srv, creating the library folder, model cache and secrets it needs.
func (s *Service) stack(ctx context.Context, srv *serverEntry, vm *vmEntry, revision string) (*containers.Stack, error) {
	root, _ := s.root(srv.volumeID)
	library := filepath.Join(root, "Media", "Photos")
	if err := s.ensureLibrary(ctx, library); err != nil {
		return nil, fmt.Errorf("photo library %s: %w", library, err)
	}
	if err := os.MkdirAll(s.mlCache(), 0o700); err != nil {
		return nil, err
	}
	st, err := s.ensureSecrets(ctx)
	if err != nil {
		return nil, err
	}
	images := srv.images
	archive := filepath.Join(srv.dir, containerimage.ImagesFile)
	if rb := st.RolledBack; rb != nil && rb.Images.complete() {
		// A rollback runs the previous images, which the runtime still has, until the next version is stocked.
		images, archive = rb.Images, ""
	}
	return buildStack(stackInput{Images: images, Archive: archive, VM: vm, Library: library, MLCache: s.mlCache(),
		Revision: revision, Secrets: st.Secrets, Port: s.cfg.ImmichPort, TZ: s.tz}), nil
}

func (s *Service) mlCache() string { return filepath.Join(s.cfg.ImmichDir(), "ml-cache") }

// setStack hands the agent its stack.
func (s *Service) setStack(ctx context.Context, stack *containers.Stack) {
	if s.agent == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	st, err := s.agent.SetStack(ctx, stack)
	s.recordStatus(st, err)
	if err != nil && stack != nil {
		s.log.Info("immich: the containers agent isn't answering yet", "err", err)
	}
}

// stopAgent stops the stack and unloads the agent: Immich isn't stocked.
func (s *Service) stopAgent(ctx context.Context) {
	if s.launcher == nil {
		return
	}
	s.mu.Lock()
	up := s.agentUp
	s.mu.Unlock()
	if up {
		s.setStack(ctx, nil)
		if err := s.waitStopped(ctx, 2*time.Minute); err != nil {
			s.log.Warn("immich: stop before unloading the agent", "err", err)
		}
	}
	if err := s.launcher.Remove(ctx); err != nil {
		s.log.Warn("immich: unload the containers agent", "err", err)
	}
	s.mu.Lock()
	s.agentUp = false
	s.last = containers.Status{}
	s.mu.Unlock()
}

func (s *Service) recordStatus(st containers.Status, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentUp = err == nil
	if err == nil {
		s.last = st
	}
}

// agentStatus asks the agent for its status.
func (s *Service) agentStatus(ctx context.Context) (containers.Status, error) {
	if s.agent == nil {
		return containers.Status{}, errors.New("immich: no containers agent")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := s.agent.Status(ctx)
	s.recordStatus(st, err)
	return st, err
}

// waitStopped waits until the agent reports the stack stopped, or isn't answering.
func (s *Service) waitStopped(ctx context.Context, max time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, max)
	defer cancel()
	for {
		st, err := s.agentStatus(ctx)
		if err != nil || st.Wanted == "" && (st.State == containers.StateStopped ||
			st.State == containers.StateWaitingForLogin || st.State == containers.StateFailed) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("immich: waiting for the containers to stop: %w", ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
}

const adminACL = "group:admin allow list,search,readattr,readextattr,readsecurity,file_inherit,directory_inherit"

// ensureLibrary creates the photo library folder on the media drive, with the admin ACL Jellyfin's media folders
// get, so the admin can see the originals in Finder.
func (s *Service) ensureLibrary(ctx context.Context, dir string) error {
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		return nil
	}
	if err := os.MkdirAll(dir, 0o775); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o775)
	if out, err := s.run(ctx, "/bin/chmod", "+a", adminACL, dir); err != nil {
		s.log.Info("immich: couldn't add the admin ACL to the photo library", "err", err, "out", string(out))
	}
	return nil
}

// installModels copies the stocked models into Immich's model cache, which the machine-learning container mounts
// at /cache. Copies are clones on the same APFS volume. A marker skips the copy when the version is already there.
func (s *Service) installModels(ctx context.Context, m *modelsEntry) error {
	cache := s.mlCache()
	marker := filepath.Join(cache, ".harbor-models")
	if b, err := os.ReadFile(marker); err == nil && m.version != "" && strings.TrimSpace(string(b)) == m.version {
		return nil
	}
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return err
	}
	tasks, err := os.ReadDir(m.dir)
	if err != nil {
		return fmt.Errorf("immich: read models: %w", err)
	}
	for _, task := range tasks {
		if !task.IsDir() || strings.HasPrefix(task.Name(), ".") {
			continue
		}
		// Each task folder (clip, facial-recognition, ocr) holds one folder per model.
		models, err := os.ReadDir(filepath.Join(m.dir, task.Name()))
		if err != nil {
			return err
		}
		for _, md := range models {
			if !md.IsDir() {
				continue
			}
			src := filepath.Join(m.dir, task.Name(), md.Name())
			dst := filepath.Join(cache, task.Name(), md.Name())
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return err
			}
			tmp := dst + ".harbor-partial"
			_ = os.RemoveAll(tmp)
			if err := s.copyTree(ctx, src, tmp); err != nil {
				_ = os.RemoveAll(tmp)
				return err
			}
			_ = os.RemoveAll(dst)
			if err := os.Rename(tmp, dst); err != nil {
				return err
			}
		}
	}
	return os.WriteFile(marker, []byte(m.version+"\n"), 0o600)
}

// copyTree copies src to dst (which must not exist) with cp, cloning files where the filesystem allows.
func (s *Service) copyTree(ctx context.Context, src, dst string) error {
	if _, err := s.run(ctx, "/bin/cp", "-Rpc", src, dst); err == nil {
		return nil
	}
	_ = os.RemoveAll(dst)
	if out, err := s.run(ctx, "/bin/cp", "-Rp", src, dst); err != nil {
		return fmt.Errorf("copy %s: %v: %s", src, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Kick asks the setup loop to run now.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Run polls the agent, re-sends the stack when the agent restarted without it, completes Immich's setup once it
// runs and checks the photos are backed up. It returns when ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		s.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		case <-t.C:
		}
	}
}

func (s *Service) tick(ctx context.Context) {
	s.mu.Lock()
	srv, switching := s.server, s.switching
	s.mu.Unlock()
	if srv == nil || switching {
		return
	}
	st, err := s.agentStatus(ctx)
	if err != nil || (st.Wanted == "" && s.blocked(ctx) == "") {
		s.Refresh(ctx)
	}
	if err == nil && st.State == containers.StateRunning {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		s.ensureSetup(sctx)
		cancel()
	}
	s.checkBackups(ctx)
}
