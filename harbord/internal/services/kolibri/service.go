// Package kolibri runs the stowed Kolibri learning platform under the supervisor, provisions it headlessly on first
// boot, points its CONTENT_FALLBACK_DIRS at every stowed channel without duplicating media bytes, scans channels into
// Kolibri's database, and answers the portal's /learn endpoint.
package kolibri

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

const (
	// ServiceID is the manifest serve.service and admin ServiceId of Kolibri.
	ServiceID = "kolibri"
	// RuntimeItem is the supply of the Kolibri PEX archive.
	RuntimeItem = "runtime-kolibri"
	// PythonItem is the supply of the standalone Python build Kolibri runs on.
	PythonItem = "runtime-python"
	// RootPath is the URL prefix Kolibri answers under, on its own port and through the gateway.
	RootPath = "/learn"
	// ZipRootPath is the URL prefix Kolibri's alternate sandbox/zipcontent server answers under through the gateway.
	ZipRootPath = "/learn-zip"

	stateKey  = "kolibri"
	adminUser = "harbor"

	reasonNoChannels = "No learning channels stowed"
	reasonNoRuntime  = "Waiting for Kolibri runtime"
	reasonNoPython   = "Waiting for Python runtime"
	reasonOffline    = "Channels are on an offline dock"
)

// KV is the daemon's key-value store.
type KV interface {
	GetKV(ctx context.Context, key string, v any) (bool, error)
	PutKV(ctx context.Context, key string, v any) error
}

// Options configure the Kolibri service.
type Options struct {
	Config     *config.Config
	Supervisor *supervisor.Supervisor
	KV         KV
	// BaseURL is Kolibri's origin. By default, http://Config.KolibriAddr().
	BaseURL string
	// GatewayPort returns the LAN port the gateway listens on, so Kolibri's sandboxed zipcontent iframe points at
	// the gateway instead of an unreachable loopback port. By default, Config.GatewayPort.
	GatewayPort func() int
	// Run executes a Kolibri management command (scanforcontent, --version). By default, exec.CommandContext.
	Run func(ctx context.Context, binary string, args, env []string, dir string) ([]byte, error)
	Log *slog.Logger
}

type state struct {
	AdminUser     string `json:"admin_user,omitempty"`
	AdminPassword string `json:"admin_password,omitempty"`
}

type pythonEntry struct {
	storeID, dir, binary, version string
}

type runtimeEntry struct {
	storeID, dir, pex, version string
}

type channelEntry struct {
	storeID     string
	supplyID    string
	channelID   string
	dir         string
	contentDir  string
	title       string
	description string
	language    *string
}

// PortalChannel is one Kolibri channel in the portal's Learn section (api/portal.openapi.yaml LearnChannel).
type PortalChannel struct {
	ID           string  `json:"id"`
	StoreID      string  `json:"store_id"`
	SupplyID     string  `json:"supply_id"`
	Title        string  `json:"title"`
	Description  string  `json:"description"`
	Language     *string `json:"language"`
	URL          string  `json:"url"`
	ThumbnailURL *string `json:"thumbnail_url"`
}

// Service is the kolibri core.Service: the Python runtime, the Kolibri PEX runtime, and every stowed channel.
type Service struct {
	cfg         *config.Config
	proc        *supervisor.Process
	kv          KV
	base        string
	gatewayPort func() int
	run         func(ctx context.Context, binary string, args, env []string, dir string) ([]byte, error)
	log         *slog.Logger

	mu         sync.Mutex
	python     *pythonEntry
	runtime    *runtimeEntry
	channels   map[string]*channelEntry // keyed by storeID
	st         *state
	lastSpec   string
	lastScan   string
	scanCancel context.CancelFunc

	scanMu sync.Mutex
	wg     sync.WaitGroup
}

var _ core.Service = (*Service)(nil)

// New returns the Kolibri service and registers it with the supervisor.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.BaseURL == "" {
		o.BaseURL = "http://" + o.Config.KolibriAddr()
	}
	run := o.Run
	if run == nil {
		run = defaultRun
	}
	gwPort := o.GatewayPort
	if gwPort == nil {
		gwPort = func() int { return o.Config.GatewayPort }
	}
	s := &Service{
		cfg:         o.Config,
		kv:          o.KV,
		base:        strings.TrimRight(o.BaseURL, "/"),
		gatewayPort: gwPort,
		run:         run,
		log:         o.Log.With("service", ServiceID),
		channels:    map[string]*channelEntry{},
	}
	s.proc = o.Supervisor.Register(supervisor.Info{
		ID: ServiceID, Title: "Kolibri", Phase: "2", Path: RootPath, Port: o.Config.KolibriPort,
	})
	s.proc.Want(false, reasonNoChannels)
	return s
}

func defaultRun(ctx context.Context, binary string, args, env []string, dir string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	return cmd.CombinedOutput()
}

// ID implements core.Service.
func (s *Service) ID() string { return ServiceID }

// Process returns the supervised Kolibri process.
func (s *Service) Process() *supervisor.Process { return s.proc }

// Close cancels any pending background content scan and waits for it to exit.
func (s *Service) Close() {
	s.mu.Lock()
	if s.scanCancel != nil {
		s.scanCancel()
		s.scanCancel = nil
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// AdminCredentials returns the Kolibri superuser account Snug Harbor provisioned.
func (s *Service) AdminCredentials(ctx context.Context) (user, password string, ok bool) {
	st := s.loadState(ctx)
	return st.AdminUser, st.AdminPassword, st.AdminPassword != ""
}

func supplyID(sv core.Served) string {
	if sv.Item != nil && sv.Item.ID != "" {
		return sv.Item.ID
	}
	if sv.Entry != nil {
		return sv.Entry.SupplyID
	}
	return ""
}

// Activate implements core.Service for runtime-python, runtime-kolibri, and stowed Kolibri channels.
func (s *Service) Activate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return errors.New("kolibri: activate without a store entry")
	}
	switch supplyID(sv) {
	case PythonItem:
		bin, err := findBinary(sv.Dir, "python3")
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.python = &pythonEntry{storeID: sv.Entry.ID, dir: sv.Dir, binary: bin, version: deref(sv.Entry.Version)}
		s.mu.Unlock()
		return s.rebuild(ctx)

	case RuntimeItem:
		pex, err := findPex(sv.Dir)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.runtime = &runtimeEntry{storeID: sv.Entry.ID, dir: sv.Dir, pex: pex, version: deref(sv.Entry.Version)}
		s.mu.Unlock()
		return s.rebuild(ctx)

	default:
		ch, err := s.inspectChannel(sv)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.channels[sv.Entry.ID] = ch
		s.mu.Unlock()
		return s.rebuild(ctx)
	}
}

// Deactivate implements core.Service. A Deactivate for a version that isn't active is ignored.
func (s *Service) Deactivate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return nil
	}
	s.mu.Lock()
	switch supplyID(sv) {
	case PythonItem:
		if s.python == nil || (sv.Dir != "" && s.python.dir != sv.Dir) {
			s.mu.Unlock()
			return nil
		}
		s.python = nil
	case RuntimeItem:
		if s.runtime == nil || (sv.Dir != "" && s.runtime.dir != sv.Dir) {
			s.mu.Unlock()
			return nil
		}
		s.runtime = nil
	default:
		ch, ok := s.channels[sv.Entry.ID]
		if !ok || (sv.Dir != "" && ch.dir != sv.Dir) {
			s.mu.Unlock()
			return nil
		}
		delete(s.channels, sv.Entry.ID)
	}
	s.mu.Unlock()
	return s.rebuild(ctx)
}

// Health implements core.Service.
func (s *Service) Health(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return errors.New("kolibri: health without a store entry")
	}
	switch supplyID(sv) {
	case PythonItem:
		bin, err := findBinary(sv.Dir, "python3")
		if err != nil {
			return err
		}
		vctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if out, err := s.run(vctx, bin, []string{"--version"}, nil, sv.Dir); err != nil {
			return fmt.Errorf("kolibri: %s --version: %v: %s", bin, err, strings.TrimSpace(string(out)))
		}
		return nil

	case RuntimeItem:
		pex, err := findPex(sv.Dir)
		if err != nil {
			return err
		}
		s.mu.Lock()
		py := s.python
		hasChannels := len(s.channels) > 0
		s.mu.Unlock()
		if py != nil {
			vctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			env := s.kolibriEnv(nil)
			if out, err := s.run(vctx, py.binary, []string{pex, "--version"}, env, s.cfg.KolibriDir()); err != nil {
				return fmt.Errorf("kolibri: %s --version: %v: %s", pex, err, strings.TrimSpace(string(out)))
			}
			if hasChannels {
				return s.waitRunning(ctx, 2*time.Minute)
			}
		}
		return nil

	default:
		s.mu.Lock()
		ch := s.channels[sv.Entry.ID]
		s.mu.Unlock()
		if ch == nil {
			return fmt.Errorf("kolibri: %s is not active", sv.Entry.ID)
		}
		if _, err := os.Stat(ch.dbPath()); err != nil {
			return fmt.Errorf("kolibri: %w", err)
		}
		switch s.proc.State() {
		case supervisor.Starting, supervisor.Running, supervisor.Unhealthy:
			return s.waitRunning(ctx, 2*time.Minute)
		}
		return nil
	}
}

// Refresh rechecks which stowed channels are currently on online docks and updates Kolibri accordingly.
func (s *Service) Refresh(ctx context.Context) error {
	return s.rebuild(ctx)
}

func (s *Service) waitRunning(ctx context.Context, d time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	if err := s.proc.WaitRunning(ctx); err != nil {
		return fmt.Errorf("kolibri: %w", err)
	}
	return nil
}

func (s *Service) rebuild(ctx context.Context) error {
	s.mu.Lock()
	py := s.python
	rt := s.runtime
	all := make([]*channelEntry, 0, len(s.channels))
	for _, ch := range s.channels {
		cp := *ch
		all = append(all, &cp)
	}
	s.mu.Unlock()

	var online []*channelEntry
	for _, ch := range all {
		if _, err := os.Stat(ch.dbPath()); err == nil {
			online = append(online, ch)
		}
	}
	slices.SortFunc(online, func(a, b *channelEntry) int {
		return strings.Compare(a.channelID+"\x00"+a.storeID, b.channelID+"\x00"+b.storeID)
	})
	contentDirs := make([]string, 0, len(online))
	for _, ch := range online {
		contentDirs = append(contentDirs, ch.contentDir)
	}

	s.proc.SetServing(len(all))

	if py == nil {
		s.mu.Lock()
		s.lastSpec = ""
		s.mu.Unlock()
		s.proc.SetSpec(nil, reasonNoPython)
		s.proc.Want(false, reasonNoPython)
		return nil
	}
	if rt == nil {
		s.mu.Lock()
		s.lastSpec = ""
		s.mu.Unlock()
		s.proc.SetSpec(nil, reasonNoRuntime)
		s.proc.Want(false, reasonNoRuntime)
		return nil
	}

	if err := s.ensureProvisionFile(ctx); err != nil {
		return fmt.Errorf("kolibri: provision file: %w", err)
	}

	sig := py.binary + "\x00" + rt.pex + "\x00" + strings.Join(contentDirs, ";")
	s.mu.Lock()
	specChanged := s.lastSpec != sig
	if specChanged {
		s.lastSpec = sig
	}
	s.mu.Unlock()

	if specChanged {
		s.proc.SetSpec(s.spec(py, rt, contentDirs), "")
	}

	switch {
	case len(all) == 0:
		s.proc.Want(false, reasonNoChannels)
		return nil
	case len(online) == 0:
		s.proc.Want(false, reasonOffline)
		return nil
	}

	s.proc.Want(true, "")

	chanSig := strings.Join(contentDirs, ";")
	s.scheduleScan(chanSig, *py, *rt, contentDirs)
	return nil
}

func (s *Service) spec(py *pythonEntry, rt *runtimeEntry, contentDirs []string) *supervisor.Spec {
	args := []string{
		rt.pex, "start", "--foreground",
		"--port", fmt.Sprint(s.cfg.KolibriPort),
	}
	if s.cfg.KolibriZipPort > 0 {
		args = append(args, "--zip-port", fmt.Sprint(s.cfg.KolibriZipPort))
	}
	return &supervisor.Spec{
		Binary:  py.binary,
		Args:    args,
		Env:     s.kolibriEnv(contentDirs),
		Dir:     s.cfg.KolibriDir(),
		Version: rt.version,
		Probe:   supervisor.HTTPProbe(nil, s.base+RootPath+"/api/public/info/"),
	}
}

func (s *Service) kolibriEnv(contentDirs []string) []string {
	home := s.cfg.KolibriDir()
	env := []string{
		"KOLIBRI_HOME=" + home,
		"KOLIBRI_LISTEN_ADDRESS=" + s.cfg.BindHost,
		"KOLIBRI_HTTP_PORT=" + fmt.Sprint(s.cfg.KolibriPort),
		"KOLIBRI_URL_PATH_PREFIX=" + RootPath + "/",
		"KOLIBRI_ZIP_CONTENT_URL_PATH_PREFIX=" + ZipRootPath + "/",
		"KOLIBRI_AUTOMATIC_PROVISION_FILE=" + filepath.Join(home, "automatic_provision.json"),
		"KOLIBRI_DISABLE_PING=true",
		"KOLIBRI_ZEROCONF_ENABLED=false",
		"KOLIBRI_DONATION_NOTIFICATIONS_ENABLED=false",
		"PEX_ROOT=" + filepath.Join(home, "pex"),
	}
	if s.cfg.KolibriZipPort > 0 {
		env = append(env, "KOLIBRI_ZIP_CONTENT_PORT="+fmt.Sprint(s.cfg.KolibriZipPort))
	}
	if p := s.gatewayPort(); p > 0 {
		env = append(env, "KOLIBRI_ZIP_CONTENT_ORIGIN="+fmt.Sprint(p))
	}
	if len(contentDirs) > 0 {
		env = append(env, "KOLIBRI_CONTENT_FALLBACK_DIRS="+strings.Join(contentDirs, ";"))
	}
	return env
}

// scheduleScan registers newly activated or updated fallback channels in Kolibri's database once the server is up.
func (s *Service) scheduleScan(chanSig string, py pythonEntry, rt runtimeEntry, contentDirs []string) {
	s.mu.Lock()
	if s.lastScan == chanSig {
		s.mu.Unlock()
		return
	}
	if s.scanCancel != nil {
		s.scanCancel()
	}
	scanCtx, cancel := context.WithCancel(context.Background())
	s.scanCancel = cancel
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		if err := s.waitRunning(scanCtx, 3*time.Minute); err != nil {
			if scanCtx.Err() == nil {
				s.log.Warn("kolibri: wait for server before content scan", "err", err)
			}
			return
		}
		if err := s.ensureFacility(scanCtx, py, rt, contentDirs); err != nil && scanCtx.Err() == nil {
			s.log.Warn("kolibri: ensure facility failed", "err", err)
		}
		if err := s.runScan(scanCtx, chanSig, py, rt, contentDirs); err != nil && scanCtx.Err() == nil {
			s.log.Warn("kolibri: scanforcontent failed", "err", err)
		}
	}()
}

// ScanNow runs `kolibri manage scanforcontent --channel-import-mode newer` immediately for the active channels.
func (s *Service) ScanNow(ctx context.Context) error {
	s.mu.Lock()
	py := s.python
	rt := s.runtime
	var dirs []string
	for _, ch := range s.channels {
		if _, err := os.Stat(ch.dbPath()); err == nil {
			dirs = append(dirs, ch.contentDir)
		}
	}
	s.mu.Unlock()
	if py == nil || rt == nil {
		return errors.New("kolibri: runtime not active")
	}
	slices.Sort(dirs)
	return s.runScan(ctx, strings.Join(dirs, ";"), *py, *rt, dirs)
}

func (s *Service) runScan(ctx context.Context, chanSig string, py pythonEntry, rt runtimeEntry, contentDirs []string) error {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()

	s.mu.Lock()
	already := s.lastScan == chanSig
	s.mu.Unlock()
	if already {
		return nil
	}

	sctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	args := []string{rt.pex, "manage", "--skip-update", "scanforcontent", "--channel-import-mode", "newer"}
	out, err := s.run(sctx, py.binary, args, s.kolibriEnv(contentDirs), s.cfg.KolibriDir())
	if err != nil {
		return fmt.Errorf("scanforcontent: %v: %s", err, strings.TrimSpace(string(out)))
	}
	s.mu.Lock()
	s.lastScan = chanSig
	s.mu.Unlock()
	s.log.Info("channels scanned", "channels", len(contentDirs))
	return nil
}

const repairFacilityScript = `
import os
from kolibri.core.auth.models import Facility, FacilityUser
from kolibri.core.device.utils import create_facility, set_device_settings
f = Facility.get_default_facility() or Facility.objects.first()
if f is None:
    f = create_facility(facility_name="Snug Harbor", preset="informal")
    for k in ("learner_can_sign_up", "learner_can_edit_username", "learner_can_edit_password", "learner_can_delete_account"):
        setattr(f.dataset, k, False)
    f.dataset.save()
set_device_settings(default_facility=f, allow_guest_access=True, landing_page="learn")
u, p = os.environ.get("SH_KOLIBRI_USER", ""), os.environ.get("SH_KOLIBRI_PASS", "")
if u and p and not FacilityUser.objects.filter(username__iexact=u, facility=f).exists():
    FacilityUser.objects.create_superuser(u, p, facility=f)
`

// ensureFacility repairs a Kolibri instance that was provisioned without a default facility (for example by an earlier
// automatic_provision.json), so progress logging and People learner accounts work without resetting the database.
func (s *Service) ensureFacility(ctx context.Context, py pythonEntry, rt runtimeEntry, contentDirs []string) error {
	fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(fctx, http.MethodGet, s.base+RootPath+"/api/auth/facility/", nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var facs []json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&facs); err != nil || len(facs) > 0 {
		return nil
	}

	st := s.loadState(ctx)
	env := append(s.kolibriEnv(contentDirs),
		"SH_KOLIBRI_USER="+st.AdminUser,
		"SH_KOLIBRI_PASS="+st.AdminPassword,
	)
	sctx, scancel := context.WithTimeout(ctx, 2*time.Minute)
	defer scancel()
	out, err := s.run(sctx, py.binary, []string{rt.pex, "manage", "--skip-update", "shell", "-c", repairFacilityScript}, env, s.cfg.KolibriDir())
	if err != nil {
		return fmt.Errorf("create default facility: %v: %s", err, strings.TrimSpace(string(out)))
	}
	s.log.Info("created default Kolibri facility")
	return nil
}

func (s *Service) loadState(ctx context.Context) state {
	s.mu.Lock()
	if s.st != nil {
		cp := *s.st
		s.mu.Unlock()
		return cp
	}
	s.mu.Unlock()

	var st state
	if s.kv != nil {
		_, _ = s.kv.GetKV(ctx, stateKey, &st)
	}
	s.mu.Lock()
	if s.st == nil {
		cp := st
		s.st = &cp
	}
	cp := *s.st
	s.mu.Unlock()
	return cp
}

func (s *Service) ensureProvisionFile(ctx context.Context) error {
	if err := os.MkdirAll(s.cfg.KolibriDir(), 0o755); err != nil {
		return err
	}
	st := s.loadState(ctx)
	if st.AdminPassword == "" {
		st.AdminUser = adminUser
		st.AdminPassword = newPassword()
		if s.kv != nil {
			if err := s.kv.PutKV(ctx, stateKey, st); err != nil {
				return err
			}
		}
		s.mu.Lock()
		cp := st
		s.st = &cp
		s.mu.Unlock()
	}

	prov := map[string]any{
		"facility_name": "Snug Harbor",
		"preset":        "informal",
		"facility_settings": map[string]any{
			"learner_can_sign_up":        false,
			"learner_can_edit_username":  false,
			"learner_can_edit_password":  false,
			"learner_can_delete_account": false,
		},
		"device_settings": map[string]any{
			"language_id":        "en",
			"allow_guest_access": true,
			"landing_page":       "learn",
		},
		"superuser": map[string]any{
			"username": st.AdminUser,
			"password": st.AdminPassword,
		},
	}
	data, err := json.MarshalIndent(prov, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(s.cfg.KolibriDir(), "automatic_provision.json")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// SectionState reports whether the Learn section can serve, for portalapi's /sections endpoint.
func (s *Service) SectionState(_ context.Context, entries []model.StoreEntry) (bool, string) {
	s.mu.Lock()
	chans := make([]*channelEntry, 0, len(s.channels))
	for _, ch := range s.channels {
		cp := *ch
		chans = append(chans, &cp)
	}
	s.mu.Unlock()

	hasOnline := false
	for _, ch := range chans {
		if _, err := os.Stat(ch.dbPath()); err == nil {
			hasOnline = true
			break
		}
	}
	if len(chans) == 0 {
		for _, e := range entries {
			if e.State == model.StoreOffline {
				return false, "dock_offline"
			}
			if e.State == model.StoreReady || e.State == model.StoreUpdating {
				return false, "service_down"
			}
		}
		return false, "not_stowed"
	}
	if !hasOnline {
		return false, "dock_offline"
	}
	if s.proc.State() != supervisor.Running {
		return false, "service_down"
	}
	return true, ""
}

// Channels returns the currently online Kolibri channels for the portal.
func (s *Service) Channels() []PortalChannel {
	s.mu.Lock()
	chans := make([]*channelEntry, 0, len(s.channels))
	for _, ch := range s.channels {
		cp := *ch
		chans = append(chans, &cp)
	}
	s.mu.Unlock()

	out := make([]PortalChannel, 0, len(chans))
	for _, ch := range chans {
		if _, err := os.Stat(ch.dbPath()); err != nil {
			continue
		}
		out = append(out, PortalChannel{
			ID:          ch.channelID,
			StoreID:     ch.storeID,
			SupplyID:    ch.supplyID,
			Title:       ch.title,
			Description: ch.description,
			Language:    ch.language,
			URL:         RootPath + "/en/learn/#/topics/" + ch.channelID,
		})
	}
	slices.SortFunc(out, func(a, b PortalChannel) int {
		return strings.Compare(strings.ToLower(a.Title+"\x00"+a.ID), strings.ToLower(b.Title+"\x00"+b.ID))
	})
	return out
}

// MountPortal registers GET /learn under prefix (for example "/api/v1").
func (s *Service) MountPortal(mux *http.ServeMux, prefix string, section func(ctx context.Context) (bool, string, error),
	unavailable func(section, reason string) error) {
	mux.HandleFunc("GET "+prefix+"/learn", func(w http.ResponseWriter, r *http.Request) {
		ok, reason, err := section(r.Context())
		if err != nil {
			api.Error(w, r, err)
			return
		}
		if !ok {
			api.Error(w, r, unavailable("learn", reason))
			return
		}
		api.OK(w, map[string]any{"channels": s.Channels()})
	})
}

func (ch *channelEntry) dbPath() string {
	return filepath.Join(ch.contentDir, "databases", ch.channelID+".sqlite3")
}

func (s *Service) inspectChannel(sv core.Served) (*channelEntry, error) {
	contentDir := filepath.Join(sv.Dir, "content")
	channelID := channelIDFromItem(sv)
	if channelID == "" {
		var err error
		channelID, err = findChannelDB(filepath.Join(contentDir, "databases"))
		if err != nil {
			return nil, err
		}
	}
	dbPath := filepath.Join(contentDir, "databases", channelID+".sqlite3")
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("kolibri: channel database %s: %w", dbPath, core.ErrFormat)
	}
	title, desc, lang := readChannelMeta(dbPath)
	if title == "" {
		if sv.Item != nil && sv.Item.Title != "" {
			title = sv.Item.Title
		} else {
			title = sv.Entry.Title
		}
	}
	if desc == "" && sv.Item != nil {
		desc = sv.Item.Summary
	}
	if lang == nil && sv.Item != nil && len(sv.Item.Languages) > 0 && sv.Item.Languages[0] != "zxx" {
		l := sv.Item.Languages[0]
		lang = &l
	}
	return &channelEntry{
		storeID:     sv.Entry.ID,
		supplyID:    sv.Entry.SupplyID,
		channelID:   channelID,
		dir:         sv.Dir,
		contentDir:  contentDir,
		title:       title,
		description: desc,
		language:    lang,
	}, nil
}

func channelIDFromItem(sv core.Served) string {
	if sv.Item == nil || len(sv.Item.Source.Config) == 0 {
		return ""
	}
	var cfg struct {
		ChannelID string `json:"channel_id"`
	}
	if err := json.Unmarshal(sv.Item.Source.Config, &cfg); err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(cfg.ChannelID))
}

func findChannelDB(dir string) (string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("kolibri: read %s: %w", dir, core.ErrFormat)
	}
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sqlite3") {
			return strings.TrimSuffix(e.Name(), ".sqlite3"), nil
		}
	}
	return "", fmt.Errorf("kolibri: no channel sqlite3 database in %s: %w", dir, core.ErrFormat)
}

func readChannelMeta(dbPath string) (title, desc string, lang *string) {
	u := url.URL{Scheme: "file", Path: dbPath, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite3", "file:"+u.EscapedPath()+"?"+u.RawQuery)
	if err != nil {
		return "", "", nil
	}
	defer db.Close()
	var name, description sql.NullString
	_ = db.QueryRow("SELECT name, description FROM content_channelmetadata LIMIT 1").Scan(&name, &description)
	return strings.TrimSpace(name.String), strings.TrimSpace(description.String), nil
}

func findBinary(dir, name string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("kolibri: no runtime directory: %w", core.ErrFormat)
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
		return "", fmt.Errorf("kolibri: scan %s: %w", dir, err)
	}
	if found == "" {
		return "", fmt.Errorf("kolibri: %s not found in %s: %w", name, dir, core.ErrFormat)
	}
	return found, nil
}

func findPex(dir string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("kolibri: no runtime directory: %w", core.ErrFormat)
	}
	var found string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".pex") {
			return nil
		}
		found = p
		return fs.SkipAll
	})
	if err != nil {
		return "", fmt.Errorf("kolibri: scan %s: %w", dir, err)
	}
	if found == "" {
		return "", fmt.Errorf("kolibri: no .pex file in %s: %w", dir, core.ErrFormat)
	}
	return found, nil
}

func newPassword() string {
	var b [18]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
