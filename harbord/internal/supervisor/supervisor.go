// Package supervisor runs harbord's helper processes (kiwix-serve, ollama, ...) with health probes, restarts and logs.
package supervisor

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Service states.
const (
	Unavailable = "unavailable"
	Stopped     = "stopped"
	Starting    = "starting"
	Running     = "running"
	Unhealthy   = "unhealthy"
	Stopping    = "stopping"
	Failed      = "failed"
)

// Options tune the supervisor. Zero values take the defaults from the architecture.
type Options struct {
	ProbeInterval time.Duration // 30s
	ProbeTimeout  time.Duration // 5s
	StartTimeout  time.Duration // 2m: how long a new process may take to pass its first probe
	StartPoll     time.Duration // 250ms: probe interval while starting
	FailedProbes  int           // 3 failed probes in a row restart the process
	MaxRestarts   int           // 5 restarts within Window mark the service failed
	Window        time.Duration // 10m
	StableAfter   time.Duration // 10m: running this long resets the backoff
	Grace         time.Duration // 10s between SIGTERM and SIGKILL
	LogMaxBytes   int64         // 10 MB
	LogKeep       int           // 5 files including the current one
	// Backoff is the delay before restart n (1-based) since the process was last stable.
	Backoff func(n int) time.Duration
	Now     func() time.Time
}

// DefaultBackoff is 1 second doubling to 5 minutes.
func DefaultBackoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	if n > 10 {
		return 5 * time.Minute
	}
	return min(time.Second<<(n-1), 5*time.Minute)
}

func (o *Options) defaults() {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.ProbeInterval, 30*time.Second)
	def(&o.ProbeTimeout, 5*time.Second)
	def(&o.StartTimeout, 2*time.Minute)
	def(&o.StartPoll, 250*time.Millisecond)
	def(&o.Window, 10*time.Minute)
	def(&o.StableAfter, 10*time.Minute)
	def(&o.Grace, 10*time.Second)
	if o.FailedProbes <= 0 {
		o.FailedProbes = 3
	}
	if o.MaxRestarts <= 0 {
		o.MaxRestarts = 5
	}
	if o.LogMaxBytes <= 0 {
		o.LogMaxBytes = 10 << 20
	}
	if o.LogKeep <= 0 {
		o.LogKeep = 5
	}
	if o.Backoff == nil {
		o.Backoff = DefaultBackoff
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Supervisor owns the supervised services.
type Supervisor struct {
	cfg    *config.Config
	bus    *events.Bus
	alerts alerts.Raiser
	log    *slog.Logger
	opt    Options

	started time.Time

	mu       sync.Mutex
	procs    map[string]*Process
	order    []string
	builtins map[string]Builtin
}

// New returns a supervisor. bus and raiser may be nil.
func New(cfg *config.Config, bus *events.Bus, raiser alerts.Raiser, log *slog.Logger, opt Options) *Supervisor {
	opt.defaults()
	if log == nil {
		log = slog.Default()
	}
	s := &Supervisor{cfg: cfg, bus: bus, alerts: raiser, log: log, opt: opt, started: opt.Now(), procs: map[string]*Process{}}
	s.builtins = s.defaultBuiltins()
	return s
}

// Info describes a supervised service for the admin API.
type Info struct {
	ID    string
	Title string
	Phase string // mvp, 2 or 3
	Path  string // gateway path, for example /library
	Port  int
}

// Register adds a service. It starts unavailable until SetSpec gives it a runtime. Registering an id twice returns
// the existing process.
func (s *Supervisor) Register(info Info) *Process {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.procs[info.ID]; ok {
		return p
	}
	if info.Phase == "" {
		info.Phase = "mvp"
	}
	p := &Process{
		s:        s,
		info:     info,
		state:    Unavailable,
		reason:   reasonNoRuntime,
		unReason: reasonNoRuntime,
		changed:  make(chan struct{}),
		logw:     NewLogFile(s.cfg.LogFile(info.ID), s.opt.LogMaxBytes, s.opt.LogKeep),
	}
	s.procs[info.ID] = p
	s.order = append(s.order, info.ID)
	return p
}

// Process returns a registered service.
func (s *Supervisor) Process(id string) (*Process, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.procs[id]
	return p, ok
}

// List returns every registered service's status in registration order.
func (s *Supervisor) List() []model.Service {
	s.mu.Lock()
	procs := make([]*Process, 0, len(s.order))
	for _, id := range s.order {
		procs = append(procs, s.procs[id])
	}
	s.mu.Unlock()
	out := make([]model.Service, 0, len(procs))
	for _, p := range procs {
		out = append(out, p.Status())
	}
	return out
}

// KillOrphans stops processes left behind by an earlier harbord, as recorded in the pid files in the run directory.
func (s *Supervisor) KillOrphans() {
	paths, _ := filepath.Glob(filepath.Join(s.cfg.RunDir(), "*.pid"))
	sort.Strings(paths)
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".pid")
		if killed := killOrphan(path, s.opt.Grace); killed > 0 {
			s.log.Warn("supervisor: killed orphan", "service", name, "pid", killed)
		}
	}
}

// Shutdown stops every service and waits for their processes to exit.
func (s *Supervisor) Shutdown(ctx context.Context) {
	s.mu.Lock()
	procs := make([]*Process, 0, len(s.procs))
	for _, p := range s.procs {
		procs = append(procs, p)
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.shutdown(ctx)
		}()
	}
	wg.Wait()
	for _, p := range procs {
		p.logw.Close()
	}
}

func (s *Supervisor) publish(svc model.Service) {
	if s.bus != nil {
		s.bus.Publish(events.ServiceState, svc)
	}
}

func baseEnv() []string {
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=en_US.UTF-8"}
	for _, k := range []string{"TMPDIR", "HOME", "USER"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// HTTPProbe returns a probe that GETs url and expects a 2xx response. A nil client uses a plain loopback client.
func HTTPProbe(client *http.Client, url string) func(context.Context) error {
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	}
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return fmt.Errorf("GET %s: %s", url, resp.Status)
		}
		return nil
	}
}
