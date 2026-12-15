// Package adminapi serves the admin API (api/admin.openapi.yaml) on the daemon's Unix socket.
package adminapi

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/docks"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifestsvc"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/settings"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// Prefix is the path prefix of every admin operation.
const Prefix = "/v1"

// Deps are the parts of the daemon the admin API reads and drives. Function fields are optional hooks filled in by
// the daemon once the store list, pipeline and services exist.
type Deps struct {
	Config    *config.Config
	DB        *store.DB
	Bus       *events.Bus
	Log       *slog.Logger
	Manifest  *manifestsvc.Service
	Docks     *docks.Manager
	Alerts    *alerts.Manager
	Settings  *settings.Store
	StartedAt time.Time

	// Pipeline runs resupply jobs, Scheduler schedules them and Stow planner computes stow plan.
	Pipeline    Pipeline
	Scheduler   *scheduler.Scheduler
	StowPlanner StowPlanner
	// Services lists and controls the managed services; AI reports and configures the local model.
	Services Services
	AI       AI

	// GatewayPort is the port the gateway is listening on.
	GatewayPort func() int
	// Restart asks the daemon to exit so launchd starts it again.
	Restart func()
	// StoreIDs returns the store entries that use an item.
	StoreIDs func(supplyID string) []string
	// RetiredItem returns the last manifest definition of a stowed item that left the manifest.
	RetiredItem func(supplyID string) (*manifest.Supply, bool)
	// ImportDock imports the entries in an adopted dock's inventory.
	ImportDock func(ctx context.Context, dockID string, m *docks.Inventory) (imported, verifyJobs any, err error)
	// Resolve measures an item's sizes.
	Resolve func(ctx context.Context, it *manifest.Supply, variant string, params map[string]any) (*model.SizeResolution, error)
	// LogFiles returns a log source's files, the current file first and rotated files after.
	LogFiles func(source string) []string
	// Bundle adds extra JSON documents to the diagnostics bundle (name → value).
	Bundle func(ctx context.Context) map[string]any
}

// Server is the admin API.
type Server struct {
	d   Deps
	mux *http.ServeMux
	srv *http.Server
}

func New(d Deps) *Server {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.StartedAt.IsZero() {
		d.StartedAt = time.Now().UTC()
	}
	s := &Server{d: d, mux: http.NewServeMux()}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		api.Error(w, r, problem.NotFound("No such operation."))
	})
	s.routes()
	return s
}

// Mux returns the router, so other packages can mount their operations under Prefix.
func (s *Server) Mux() *http.ServeMux { return s.mux }

// Deps returns the server's dependencies, so the daemon can fill in hooks after construction.
func (s *Server) Deps() *Deps { return &s.d }

// Handler returns the admin API handler (without the peer check).
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.d.Log.Error("admin api panic", "path", r.URL.Path, "panic", v)
				api.Error(w, r, problem.Internal("Internal error."))
			}
		}()
		s.mux.ServeHTTP(w, r)
	})
}

// Listen creates the Unix socket, replacing a stale one. With a group the socket is mode 0660 and owned by the group,
// otherwise 0600. The socket inherits its folder's group, which harbor-helper sets; when harbord can't change the
// group itself (it isn't a member), the socket is 0666 and the peer check alone limits access.
func Listen(path, group string, log *slog.Logger) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, errors.New("another harbord is listening on " + path)
	}
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	mode := os.FileMode(0o600)
	if group != "" {
		mode = 0o660
		if g, err := user.LookupGroup(group); err == nil {
			gid, _ := strconv.Atoi(g.Gid)
			if err := os.Chown(path, -1, gid); err != nil {
				if !errors.Is(err, fs.ErrPermission) {
					l.Close()
					return nil, err
				}
				log.Warn("admin socket group not set; the peer check alone limits access", "socket", path,
					"group", group, "err", err)
				mode = 0o666
			}
		}
	}
	if err := os.Chmod(path, mode); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

type peerKey struct{}

type peer struct {
	uid    uint32
	groups []uint32
	err    error
}

func peerOf(c net.Conn) peer {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return peer{err: errors.New("not a unix socket")}
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return peer{err: err}
	}
	var p peer
	cerr := raw.Control(func(fd uintptr) { p = peerCred(int(fd)) })
	if cerr != nil {
		p.err = cerr
	}
	return p
}

// allowed reports whether a peer may use the API: root, the daemon's own user, or a member of group. Without a group
// (dev mode) the check is off and the 0600 socket mode limits access to the daemon's user.
func allowed(p peer, group string) bool {
	if group == "" {
		return true
	}
	if p.err != nil {
		return false
	}
	if p.uid == 0 || p.uid == uint32(os.Getuid()) {
		return true
	}
	g, err := user.LookupGroup(group)
	if err != nil {
		return false
	}
	gid, _ := strconv.Atoi(g.Gid)
	for _, x := range p.groups {
		if x == uint32(gid) {
			return true
		}
	}
	return false
}

// Serve serves the API on l until ctx ends. Every connection's peer is checked: root, the daemon's user and members
// of the socket group are allowed.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	group := s.d.Config.SocketGroup
	h := s.Handler()
	s.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p, ok := r.Context().Value(peerKey{}).(peer); ok && !allowed(p, group) {
				api.Error(w, r, problem.Forbidden("Only administrators can use the admin API."))
				return
			}
			h.ServeHTTP(w, r)
		}),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, peerKey{}, peerOf(c))
		},
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(sctx)
	}()
	err := s.srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Handle registers an operation: pattern is "METHOD /path" relative to Prefix. A returned error is written as
// problem+json.
func (s *Server) Handle(pattern string, fn func(w http.ResponseWriter, r *http.Request) error) {
	method, path, _ := strings.Cut(pattern, " ")
	s.mux.HandleFunc(method+" "+Prefix+path, func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			api.Error(w, r, err)
		}
	})
}

// NotImplemented answers operations from later phases.
func NotImplemented(w http.ResponseWriter, r *http.Request) error { return problem.NotImplemented() }

func (s *Server) routes() {
	s.Handle("GET /health", s.health)
	s.Handle("GET /system", s.system)
	s.Handle("POST /system/restart", s.restart)
	s.Handle("GET /settings", s.getSettings)
	s.Handle("PATCH /settings", s.patchSettings)

	s.Handle("GET /docks", s.listDocks)
	s.Handle("GET /docks/{dock_id}", s.getDock)
	s.Handle("PATCH /docks/{dock_id}", s.patchDock)
	s.Handle("POST /docks/{dock_id}/adopt", s.adoptDock)
	s.Handle("POST /docks/{dock_id}/release", s.releaseDock)

	s.Handle("GET /manifest", s.manifestInfo)
	s.Handle("POST /manifest/sync", s.manifestSync)
	s.Handle("GET /manifest/categories", s.categories)
	s.Handle("GET /manifest/supplies", s.listItems)
	s.Handle("GET /manifest/supplies/{supply_id}", s.getItem)
	s.Handle("POST /manifest/supplies/{supply_id}/resolve", s.resolveItem)
	s.Handle("PUT /manifest/supplies/{supply_id}/credentials", NotImplemented)
	s.Handle("DELETE /manifest/supplies/{supply_id}/credentials", NotImplemented)
	s.Handle("GET /manifest/loadouts", s.listLoadouts)
	s.Handle("GET /manifest/loadouts/{loadout_id}", s.getLoadout)
	s.Handle("GET /manifest/custom-cargo", s.listCustom)
	s.Handle("POST /manifest/custom-cargo", s.createCustom)
	s.Handle("PUT /manifest/custom-cargo/{supply_id}", s.updateCustom)
	s.Handle("DELETE /manifest/custom-cargo/{supply_id}", s.deleteCustom)
	s.Handle("GET /regions", s.regions)

	s.Handle("GET /stores", s.listStores)
	s.Handle("GET /stores/{store_id}", s.getStoreEntry)
	s.Handle("PATCH /stores/{store_id}", s.patchStoreEntry)
	s.Handle("POST /stores/{store_id}/resupply", s.resupplyNow)
	s.Handle("POST /stores/{store_id}/verify", s.verifyStoreEntry)
	s.Handle("GET /stores/{store_id}/logbook", s.storeLogbook)
	s.Handle("GET /schedule", s.schedule)

	s.Handle("GET /stow_plans", s.listStowPlans)
	s.Handle("POST /stow_plans", s.createStowPlan)
	s.Handle("GET /stow_plans/{stow_plan_id}", s.getStowPlan)
	s.Handle("PATCH /stow_plans/{stow_plan_id}", s.updateStowPlan)
	s.Handle("DELETE /stow_plans/{stow_plan_id}", s.discardStowPlan)
	s.Handle("POST /stow_plans/{stow_plan_id}/suggestions/{suggestion_id}/accept", s.acceptSuggestion)
	s.Handle("POST /stow_plans/{stow_plan_id}/apply", s.applyStowPlan)
	s.Handle("GET /storage", s.storage)
	s.Handle("GET /storage/trend", s.storageTrend)

	s.Handle("GET /jobs", s.listJobs)
	s.Handle("GET /jobs/{job_id}", s.getJob)
	s.Handle("POST /jobs/{job_id}/cancel", s.cancelJob)
	s.Handle("GET /jobs/{job_id}/log", s.jobLog)
	s.Handle("GET /queue", s.getQueue)
	s.Handle("POST /queue/pause", s.pauseQueue)
	s.Handle("POST /queue/resume", s.resumeQueue)

	s.Handle("GET /services", s.listServices)
	s.Handle("GET /services/{service_id}", s.getService)
	s.Handle("POST /services/{service_id}/start", s.serviceAction("start"))
	s.Handle("POST /services/{service_id}/stop", s.serviceAction("stop"))
	s.Handle("POST /services/{service_id}/restart", s.serviceAction("restart"))
	s.Handle("GET /services/{service_id}/log", s.serviceLog)

	s.Handle("GET /ai", s.aiState)
	s.Handle("GET /ai/settings", s.aiSettings)
	s.Handle("PATCH /ai/settings", s.patchAISettings)
	s.Handle("GET /ai/recommendations", s.aiRecommendations)

	s.Handle("GET /events", s.events)
	s.Handle("GET /alerts", s.listAlerts)
	s.Handle("POST /alerts/{alert_id}/ack", s.ackAlert)
	s.Handle("GET /logs", s.logs)
	s.Handle("GET /logs/bundle", s.logBundle)
}
