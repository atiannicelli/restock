package immich

import (
	"context"
	"io/fs"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/containers"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Status is Immich as Settings › Media shows it (admin GET /photos).
type Status struct {
	// State is the supervisor's state: running, starting, stopped, stopping, failed or unhealthy.
	State       string  `json:"state"`
	StateReason *string `json:"state_reason"`
	// Runtime is the containers agent's own state, which adds waiting_for_login, or "not_installed" while Apple's
	// container runtime is missing, or "" while Immich isn't stocked.
	Runtime string `json:"runtime"`
	// RuntimeVersion and RuntimePackage are the stocked runtime installer; RuntimeInstalled is the version on the
	// Mac. The app has harbor-helper install the package when it's missing or differs.
	RuntimeVersion   *string `json:"runtime_version"`
	RuntimePackage   *string `json:"runtime_package"`
	RuntimeInstalled *string `json:"runtime_installed"`
	StockID          *string `json:"stock_id"`
	Version          *string `json:"version"`
	// ServerURLs are the addresses to enter in the Immich apps, the Bonjour name first.
	ServerURLs []string `json:"server_urls"`
	// Library is the photo library folder on the media drive.
	Library      *string        `json:"library"`
	LibraryBytes *int64         `json:"library_bytes"`
	Drive        *Drive         `json:"drive"`
	Setup        SetupStatus    `json:"setup"`
	Upgrade      UpgradeStatus  `json:"upgrade"`
	Backup       *BackupStatus  `json:"backup"`
	Models       bool           `json:"models"`
	MapStyle     *string        `json:"map_style"`
	TimeMachine  *TimeMachine   `json:"time_machine"`
	Containers   []ContainerRow `json:"containers"`
	// MemoryBytes is what harbord keeps free for Immich's containers.
	MemoryBytes int64 `json:"memory_bytes"`
}

// Drive is the media drive the photo library is on.
type Drive struct {
	VolumeID      string `json:"volume_id"`
	Name          string `json:"name"`
	Online        bool   `json:"online"`
	CapacityBytes int64  `json:"capacity_bytes"`
	FreeBytes     int64  `json:"free_bytes"`
}

// SetupStatus is how far Snug Harbor got with Immich's setup.
type SetupStatus struct {
	Done       bool       `json:"done"`
	At         *time.Time `json:"at"`
	Error      *string    `json:"error"`
	AdminEmail *string    `json:"admin_email"`
}

// UpgradeStatus is a version change waiting for the admin, or a rollback in effect.
type UpgradeStatus struct {
	Pending    *Pending    `json:"pending"`
	RolledBack *RolledBack `json:"rolled_back"`
}

type Pending struct {
	From  string    `json:"from"`
	To    string    `json:"to"`
	Since time.Time `json:"since"`
}

type RolledBack struct {
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
}

// BackupStatus is the database backup taken before the last version switch.
type BackupStatus struct {
	Version     string    `json:"version"`
	At          time.Time `json:"at"`
	Dump        *string   `json:"dump"`
	CanRollBack bool      `json:"can_roll_back"`
}

// ContainerRow is one of Immich's containers.
type ContainerRow struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// RuntimeState is the containers agent's state, "not_installed", or "" while Immich isn't stocked.
func (s *Service) RuntimeState() string {
	s.mu.Lock()
	srv, last, up := s.server, s.last, s.agentUp
	s.mu.Unlock()
	switch {
	case srv == nil:
		return ""
	case !s.runtimeInstalled():
		return "not_installed"
	case !up || last.State == "":
		return containers.StateStopped
	}
	return last.State
}

// SupervisorState maps the agent's state onto the supervisor's states, with a reason.
func (s *Service) SupervisorState() (string, string) {
	s.mu.Lock()
	reason, switching, last := s.reason, s.switching, s.last
	s.mu.Unlock()
	if switching {
		return "stopping", reasonSwitching
	}
	switch rt := s.RuntimeState(); rt {
	case "":
		return "stopped", reasonNotStocked
	case "not_installed":
		return "stopped", reasonNoRuntime
	case containers.StateWaitingForLogin:
		return "stopped", ReasonWaitingForLogin
	case containers.StateRunning, containers.StateStarting, containers.StateStopping, containers.StateUnhealthy:
		return rt, last.Reason
	case containers.StateFailed:
		return "failed", last.Reason
	default:
		if reason == "" {
			reason = last.Reason
		}
		return "stopped", reason
	}
}

// Running reports whether Immich serves.
func (s *Service) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.server != nil && s.agentUp && s.last.State == containers.StateRunning
}

// Stocked reports whether Immich's images are stocked.
func (s *Service) Stocked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.server != nil
}

// Version is the version that runs, or would run.
func (s *Service) Version() string {
	s.mu.Lock()
	srv := s.server
	s.mu.Unlock()
	if srv == nil {
		return ""
	}
	if rb := s.state(context.Background()).RolledBack; rb != nil {
		return rb.To
	}
	return srv.version
}

// Library returns the photo library folder, while the media drive is online.
func (s *Service) Library() (string, bool) {
	s.mu.Lock()
	srv := s.server
	s.mu.Unlock()
	if srv == nil {
		return "", false
	}
	root, ok := s.root(srv.volumeID)
	if !ok {
		return "", false
	}
	return filepath.Join(root, "Media", "Photos"), true
}

// ServerURLs returns the addresses to enter in the Immich apps, such as http://harbor.local:2283.
func (s *Service) ServerURLs() []string {
	out := []string{}
	if s.lanURLs == nil {
		return out
	}
	port := strconv.Itoa(s.cfg.PhotosPort)
	for _, u := range s.lanURLs() {
		u = strings.TrimRight(u, "/")
		scheme, host, ok := strings.Cut(u, "://")
		if !ok {
			continue
		}
		if i := strings.LastIndex(host, ":"); i >= 0 && !strings.HasSuffix(host, "]") {
			host = host[:i]
		}
		out = append(out, scheme+"://"+host+":"+port)
	}
	return out
}

// Control starts, stops or restarts Immich for the admin (Services). A stop holds until the next start.
func (s *Service) Control(ctx context.Context, verb string) error {
	if !s.Stocked() {
		return problem.Conflict("media_not_stocked", "Immich is not stocked.")
	}
	switch verb {
	case "start":
		if _, err := s.update(ctx, func(x *state) { x.UserStopped = false }); err != nil {
			return err
		}
	case "stop":
		if _, err := s.update(ctx, func(x *state) { x.UserStopped = true }); err != nil {
			return err
		}
	case "restart":
		if _, err := s.update(ctx, func(x *state) { x.UserStopped = true }); err != nil {
			return err
		}
		s.Refresh(ctx)
		if err := s.waitStopped(ctx, 3*time.Minute); err != nil {
			return err
		}
		if _, err := s.update(ctx, func(x *state) { x.UserStopped = false }); err != nil {
			return err
		}
	default:
		return problem.InvalidParams("unknown action " + verb)
	}
	s.Refresh(ctx)
	s.Kick()
	return nil
}

type usageCache struct {
	at      time.Time
	dir     string
	bytes   int64
	running bool
}

// libraryUsage returns the size of the photo library, counted in the background at most every ten minutes.
func (s *Service) libraryUsage(dir string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.usage
	n, ok := int64(0), false
	if u.dir == dir && !u.at.IsZero() {
		n, ok = u.bytes, true
	}
	if !u.running && (u.dir != dir || s.now().Sub(u.at) > 10*time.Minute) {
		s.usage.running = true
		go func() {
			var total int64
			_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() {
					if info, err := d.Info(); err == nil {
						total += info.Size()
					}
				}
				return nil
			})
			s.mu.Lock()
			s.usage = usageCache{at: s.now(), dir: dir, bytes: total}
			s.mu.Unlock()
		}()
	}
	return n, ok
}

// Status returns Immich's status.
func (s *Service) Status(ctx context.Context) Status {
	state, reason := s.SupervisorState()
	s.mu.Lock()
	srv, setupErr, last, runtime, pkg, models := s.server, s.setupErr, s.last, s.runtime, s.runtimePk, s.models != nil
	s.mu.Unlock()
	st := s.state(ctx)
	out := Status{State: state, StateReason: strp(reason), Runtime: s.RuntimeState(), RuntimeVersion: strp(runtime),
		RuntimePackage: strp(pkg), RuntimeInstalled: strp(s.InstalledRuntime(ctx)),
		ServerURLs: s.ServerURLs(), Containers: []ContainerRow{}, Models: models, MapStyle: strp(st.MapStyle)}
	if srv != nil {
		out.MemoryBytes = MemoryReserve
		out.StockID = strp(srv.stockID)
		out.Version = strp(s.Version())
		if v, ok := s.volume(srv.volumeID); ok {
			out.Drive = &Drive{VolumeID: v.ID, Name: v.Name, Online: v.State != "offline",
				CapacityBytes: v.CapacityBytes, FreeBytes: v.FreeBytes}
		}
		if lib, ok := s.Library(); ok {
			out.Library = &lib
			if n, ok := s.libraryUsage(lib); ok {
				out.LibraryBytes = &n
			}
		}
		for _, c := range last.Containers {
			out.Containers = append(out.Containers, ContainerRow{Name: c.Name, State: c.State})
		}
		tm := s.TimeMachineStatus(ctx)
		out.TimeMachine = &tm
	}
	out.Setup = SetupStatus{Done: st.SetupAt != nil && setupErr == "", At: st.SetupAt, Error: strp(setupErr),
		AdminEmail: strp(st.AdminEmail)}
	if p := st.Pending; p != nil {
		out.Upgrade.Pending = &Pending{From: p.From, To: p.To, Since: p.Since}
	}
	if rb := st.RolledBack; rb != nil {
		out.Upgrade.RolledBack = &RolledBack{From: rb.From, To: rb.To, At: rb.At}
	}
	if b := st.Backup; b != nil {
		can := b.Volume != "" && b.Images.complete() && st.RolledBack == nil && srv != nil && srv.version != b.Version
		bs := &BackupStatus{Version: b.Version, At: b.At, CanRollBack: can}
		if b.Dump != "" {
			bs.Dump = strp(filepath.Join(s.cfg.ImmichBackupsDir(), safeName(b.Version), b.Dump))
		}
		out.Backup = bs
	}
	return out
}

// MountAdmin registers the admin photos routes under prefix, for example "/v1".
func (s *Service) MountAdmin(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/photos", func(w http.ResponseWriter, r *http.Request) {
		api.OK(w, s.Status(r.Context()))
	})
	mux.HandleFunc("GET "+prefix+"/photos/admin", func(w http.ResponseWriter, r *http.Request) {
		email, password, ok := s.AdminCredentials(r.Context())
		if !ok {
			api.Error(w, r, problem.New(http.StatusServiceUnavailable, "media_not_ready", "Immich is still being set up."))
			return
		}
		api.OK(w, map[string]string{"username": email, "password": password})
	})
	mux.HandleFunc("POST "+prefix+"/photos/upgrade/approve", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Version string `json:"version"`
		}
		if err := api.Decode(r, &body, false); err != nil {
			api.Error(w, r, err)
			return
		}
		if body.Version == "" {
			api.Error(w, r, problem.InvalidParams("version is required",
				problem.FieldError{Pointer: "/version", Message: "required"}))
			return
		}
		if err := s.ApproveUpgrade(r.Context(), body.Version); err != nil {
			api.Error(w, r, err)
			return
		}
		api.OK(w, s.Status(r.Context()))
	})
	mux.HandleFunc("POST "+prefix+"/photos/rollback", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Rollback(r.Context()); err != nil {
			api.Error(w, r, err)
			return
		}
		api.OK(w, s.Status(r.Context()))
	})
}

// MountPortal registers the portal GET /photos route under prefix, for example "/api/v1". section reports whether
// the portal's photos section can serve, and why not.
func (s *Service) MountPortal(mux *http.ServeMux, prefix string, section func(ctx context.Context) (bool, string, error),
	unavailable func(section, reason string) error) {
	mux.HandleFunc("GET "+prefix+"/photos", func(w http.ResponseWriter, r *http.Request) {
		ok, reason, err := section(r.Context())
		if err != nil {
			api.Error(w, r, err)
			return
		}
		if !ok {
			api.Error(w, r, unavailable("photos", reason))
			return
		}
		api.OK(w, map[string]any{"server_urls": s.ServerURLs(), "port": s.cfg.PhotosPort})
	})
}

// SectionState is the portal's photos section hook: available while Immich runs. While the runtime waits for the
// admin to log in, the reason is waiting_for_login.
func (s *Service) SectionState(context.Context, []model.StockEntry) (bool, string) {
	switch s.RuntimeState() {
	case "":
		return false, "not_stocked"
	case containers.StateRunning:
		return true, ""
	case containers.StateWaitingForLogin:
		return false, "waiting_for_login"
	}
	if _, ok := s.Library(); !ok {
		return false, "volume_offline"
	}
	return false, "service_down"
}
