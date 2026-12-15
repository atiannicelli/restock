package supervisor

import (
	"context"
	"os"
	"sort"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Builtin is a service the supervisor doesn't run as a process: one inside harbord (the gateway and search), or,
// with Kind "container", one in containers that harbord's containers agent runs (Immich).
type Builtin struct {
	Info
	// Kind is "builtin" (the default) or "container". A container service has no PID and reports its own version.
	Kind string
	// Status reports the state and its reason. Nil means running.
	Status func(ctx context.Context) (state, reason string)
	// Version reports a container service's version. Optional.
	Version func() string
	// Serving counts the stock entries a container service serves. Optional.
	Serving func() int
	// Control starts, stops or restarts a container service: verb is "start", "stop" or "restart". Nil means the
	// service can't be controlled.
	Control func(ctx context.Context, verb string) error
}

const reasonPhase2 = "Arrives in Phase 2"

// placeholders are the admin API's services that aren't built yet. A Register with the same id replaces one.
var placeholders = []Info{
	{ID: "kolibri", Title: "Kolibri", Phase: "2", Path: "/learn"},
	{ID: "jellyfin", Title: "Jellyfin", Phase: "2", Path: "/media"},
	{ID: "immich", Title: "Immich", Phase: "2"},
	{ID: "open-webui", Title: "Open WebUI", Phase: "2"},
}

func (s *Supervisor) defaultBuiltins() map[string]Builtin {
	return map[string]Builtin{
		"gateway": {Info: Info{ID: "gateway", Title: "Gateway", Phase: "mvp", Path: "/", Port: s.cfg.GatewayPort}},
		"search":  {Info: Info{ID: "search", Title: "Search", Phase: "mvp", Path: "/api/v1/search"}},
	}
}

// SetBuiltin adds or replaces a builtin service, for example the gateway once it knows which port it listens on.
func (s *Supervisor) SetBuiltin(b Builtin) {
	if b.Phase == "" {
		b.Phase = "mvp"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.builtins[b.ID] = b
}

// Services returns every service the admin API knows, sorted by id: the builtins, the supervised processes and the
// Phase 2 services (unavailable until registered).
func (s *Supervisor) Services(ctx context.Context) []model.Service {
	ids := map[string]bool{}
	s.mu.Lock()
	for id := range s.builtins {
		ids[id] = true
	}
	for id := range s.procs {
		ids[id] = true
	}
	s.mu.Unlock()
	for _, p := range placeholders {
		ids[p.ID] = true
	}
	out := make([]model.Service, 0, len(ids))
	for id := range ids {
		if svc, ok := s.Service(ctx, id); ok {
			out = append(out, *svc)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Service returns one service by id.
func (s *Supervisor) Service(ctx context.Context, id string) (*model.Service, bool) {
	s.mu.Lock()
	p, isProc := s.procs[id]
	b, isBuiltin := s.builtins[id]
	s.mu.Unlock()
	switch {
	case isProc:
		svc := p.Status()
		return &svc, true
	case isBuiltin:
		return s.builtinStatus(ctx, b), true
	}
	if info, ok := placeholder(id); ok {
		svc := model.Service{
			ID: info.ID, Title: info.Title, Kind: "supervised", Phase: info.Phase, State: Unavailable,
			StateReason: model.Ptr(reasonPhase2),
		}
		if info.Path != "" {
			svc.Path = model.Ptr(info.Path)
		}
		return &svc, true
	}
	return nil, false
}

func (s *Supervisor) builtinStatus(ctx context.Context, b Builtin) *model.Service {
	svc := &model.Service{
		ID: b.ID, Title: b.Title, Kind: "builtin", Phase: b.Phase, State: Running,
		Version: model.Ptr(config.Version), PID: model.Ptr(os.Getpid()), StartedAt: model.Ptr(s.started.UTC()),
	}
	if b.Kind == "container" {
		svc.Kind, svc.Version, svc.PID, svc.StartedAt = "container", nil, nil, nil
		if b.Version != nil {
			if v := b.Version(); v != "" {
				svc.Version = model.Ptr(v)
			}
		}
		if b.Serving != nil {
			svc.Serving = b.Serving()
		}
	}
	if b.Status != nil {
		st, reason := b.Status(ctx)
		svc.State = st
		if reason != "" {
			svc.StateReason = model.Ptr(reason)
		}
	}
	if b.Port > 0 {
		svc.Port = model.Ptr(b.Port)
	}
	if b.Path != "" {
		svc.Path = model.Ptr(b.Path)
	}
	return svc
}

func placeholder(id string) (Info, bool) {
	for _, p := range placeholders {
		if p.ID == id {
			return p, true
		}
	}
	return Info{}, false
}

// Start starts a supervised service from the admin API. See Process.Start.
func (s *Supervisor) Start(ctx context.Context, id string) (*model.Service, error) {
	return s.control(ctx, id, "start", "started", (*Process).Start)
}

// Stop stops a supervised service from the admin API. See Process.Stop.
func (s *Supervisor) Stop(ctx context.Context, id string) (*model.Service, error) {
	return s.control(ctx, id, "stop", "stopped", (*Process).Stop)
}

// Restart restarts a supervised service from the admin API. See Process.Restart.
func (s *Supervisor) Restart(ctx context.Context, id string) (*model.Service, error) {
	return s.control(ctx, id, "restart", "restarted", (*Process).Restart)
}

func (s *Supervisor) control(ctx context.Context, id, op, verb string, fn func(*Process, context.Context) error) (*model.Service, error) {
	s.mu.Lock()
	p, isProc := s.procs[id]
	b, isBuiltin := s.builtins[id]
	s.mu.Unlock()
	switch {
	case isProc:
		if err := fn(p, ctx); err != nil {
			return nil, err
		}
		svc := p.Status()
		return &svc, nil
	case isBuiltin && b.Control != nil:
		if err := b.Control(ctx, op); err != nil {
			return nil, err
		}
		return s.builtinStatus(ctx, b), nil
	case isBuiltin:
		detail := b.Title + " is built into harbord and can't be " + verb
		if id == "gateway" {
			detail += "; turn off LAN sharing instead"
		}
		return nil, problem.Conflict("service_not_controllable", detail)
	}
	if info, ok := placeholder(id); ok {
		return nil, problem.Conflict("service_not_controllable", info.Title+" is unavailable: "+reasonPhase2)
	}
	return nil, problem.NotFound("No service " + id)
}

// ServiceLogPath returns the current log file of a known service, or "" for an unknown id. The builtins log to
// harbord.log with a component attribute, so their own file may not exist.
func (s *Supervisor) ServiceLogPath(id string) string {
	if _, ok := s.Service(context.Background(), id); !ok {
		return ""
	}
	return s.cfg.LogFile(id)
}
