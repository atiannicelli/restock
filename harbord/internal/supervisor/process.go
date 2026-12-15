package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

const (
	reasonNoRuntime = "Runtime not stowed"
	reasonManual    = "Stopped manually"
)

// ErrNotRunning is returned by WaitRunning when the service is not going to run.
var ErrNotRunning = errors.New("service is not running")

// Spec says how to run a service's process.
type Spec struct {
	Binary string
	Args   []string
	// Env is added to a minimal environment (PATH, LANG, TMPDIR, HOME, USER); later entries win.
	Env     []string
	Dir     string
	Version string
	// Probe is the seaworthiness and liveness check. Nil means the process is ready once started.
	Probe func(ctx context.Context) error
	// StartTimeout overrides Options.StartTimeout for a service that can take longer to become ready, for example
	// while it migrates its database. Zero uses the default.
	StartTimeout time.Duration
}

func (s *Spec) same(o *Spec) bool {
	return s.Binary == o.Binary && s.Dir == o.Dir && s.Version == o.Version && s.StartTimeout == o.StartTimeout &&
		strings.Join(s.Args, "\x00") == strings.Join(o.Args, "\x00") &&
		strings.Join(s.Env, "\x00") == strings.Join(o.Env, "\x00")
}

// Process is one supervised service.
type Process struct {
	s    *Supervisor
	info Info
	logw *LogFile

	mu          sync.Mutex
	spec        *Spec
	unReason    string
	wanted      bool
	wantReason  string
	manualStop  bool
	state       string
	reason      string
	run         *run
	lastDone    <-chan struct{}
	pid         int
	startedAt   *time.Time
	restarts    []time.Time
	consecutive int
	lastProbeAt *time.Time
	lastProbeOK *bool
	lastErr     string
	serving     int
	changed     chan struct{}
}

type run struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// ID returns the service id.
func (p *Process) ID() string { return p.info.ID }

// SetSpec sets how to run the service. A nil spec makes it unavailable with reason (default "Runtime not stowed").
// A changed spec restarts a running process.
func (p *Process) SetSpec(spec *Spec, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if spec == nil {
		p.spec = nil
		p.unReason = reason
		if p.unReason == "" {
			p.unReason = reasonNoRuntime
		}
		if p.run != nil {
			p.stopLocked()
		} else if p.state != Stopping {
			p.setLocked(Unavailable, p.unReason)
		}
		return
	}
	cp := *spec
	changed := p.spec == nil || !p.spec.same(&cp)
	p.spec = &cp
	if p.state == Unavailable {
		st, rs := p.restState()
		p.setLocked(st, rs)
	}
	if changed && p.run != nil {
		p.stopLocked()
	}
	p.reconcileLocked()
}

// Want says whether the service has something to serve. Without, it stays stopped with reason (for example
// "No books stowed").
func (p *Process) Want(want bool, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.wanted = want
	if !want {
		p.wantReason = reason
	}
	p.reconcileLocked()
}

// SetServing sets the number of store entries the service is serving.
func (p *Process) SetServing(n int) {
	p.mu.Lock()
	p.serving = n
	p.mu.Unlock()
}

// Start starts the service from the admin API and clears its restart counter. It returns before the process is up.
func (p *Process) Start(ctx context.Context) error {
	p.mu.Lock()
	if err := p.controllableLocked(); err != nil {
		p.mu.Unlock()
		return err
	}
	wasFailed := p.state == Failed
	p.clearLocked()
	p.reconcileLocked()
	p.mu.Unlock()
	if wasFailed {
		p.resolve(ctx)
	}
	return nil
}

// Stop stops the service from the admin API. It stays stopped until started again or the daemon restarts.
func (p *Process) Stop(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.spec == nil {
		return problem.Conflict("service_not_controllable", p.info.Title+" is unavailable: "+p.unReason)
	}
	p.manualStop = true
	if p.run != nil {
		p.stopLocked()
		return nil
	}
	if p.state == Failed || p.state == Stopped {
		st, rs := p.restState()
		p.setLocked(st, rs)
	}
	return nil
}

// Restart stops the service's process and starts it again, clearing its restart counter.
func (p *Process) Restart(ctx context.Context) error {
	p.mu.Lock()
	if err := p.controllableLocked(); err != nil {
		p.mu.Unlock()
		return err
	}
	wasFailed := p.state == Failed
	p.clearLocked()
	p.stopLocked()
	p.reconcileLocked()
	p.mu.Unlock()
	if wasFailed {
		p.resolve(ctx)
	}
	return nil
}

func (p *Process) controllableLocked() error {
	if p.spec == nil {
		return problem.Conflict("service_not_controllable", p.info.Title+" is unavailable: "+p.unReason)
	}
	if !p.wanted {
		detail := p.info.Title + " has nothing to serve"
		if p.wantReason != "" {
			detail += ": " + p.wantReason
		}
		return problem.Conflict("service_not_controllable", detail)
	}
	return nil
}

func (p *Process) clearLocked() {
	p.manualStop = false
	p.restarts = nil
	p.consecutive = 0
	if p.state == Failed {
		p.setLocked(Stopped, "")
	}
}

// Status returns the service as the admin API shows it.
func (p *Process) Status() model.Service {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.statusLocked()
}

// State returns the current state.
func (p *Process) State() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

// WaitRunning waits until the service is running. It returns ErrNotRunning (wrapped with the reason) once the
// service is stopped, failed or unavailable.
func (p *Process) WaitRunning(ctx context.Context) error {
	for {
		p.mu.Lock()
		st, reason, ch := p.state, p.reason, p.changed
		pending := p.run != nil
		p.mu.Unlock()
		switch {
		case st == Running:
			return nil
		case st == Unavailable || st == Failed || (st == Stopped && !pending):
			if reason == "" {
				reason = st
			}
			return fmt.Errorf("%s: %w (%s)", p.info.ID, ErrNotRunning, reason)
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// LogTail returns the last n lines of the service's log.
func (p *Process) LogTail(n int) (string, error) {
	return p.logw.Tail(n)
}

func (p *Process) restState() (string, string) {
	switch {
	case p.spec == nil:
		return Unavailable, p.unReason
	case p.manualStop:
		return Stopped, reasonManual
	case !p.wanted:
		return Stopped, p.wantReason
	}
	return Stopped, ""
}

func (p *Process) reconcileLocked() {
	if p.spec == nil || p.state == Failed {
		return
	}
	if p.wanted && !p.manualStop {
		if p.run == nil {
			p.startLocked()
		}
		return
	}
	if p.run != nil {
		p.stopLocked()
	} else if p.state == Stopped {
		st, rs := p.restState()
		p.setLocked(st, rs)
	}
}

func (p *Process) startLocked() {
	ctx, cancel := context.WithCancel(context.Background())
	r := &run{cancel: cancel, done: make(chan struct{})}
	p.run = r
	p.setLocked(Starting, "")
	go p.supervise(ctx, r, *p.spec, p.lastDone)
}

func (p *Process) stopLocked() {
	r := p.run
	if r == nil {
		return
	}
	p.run = nil
	p.lastDone = r.done
	p.setLocked(Stopping, "")
	r.cancel()
	go func() {
		<-r.done
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.run == nil && p.state == Stopping {
			st, rs := p.restState()
			p.setLocked(st, rs)
		}
	}()
}

func (p *Process) shutdown(ctx context.Context) {
	p.mu.Lock()
	r := p.run
	p.stopLocked()
	p.mu.Unlock()
	if r == nil {
		return
	}
	select {
	case <-r.done:
	case <-ctx.Done():
	}
}

func (p *Process) setLocked(state, reason string) {
	if p.state == state && p.reason == reason {
		return
	}
	p.state, p.reason = state, reason
	close(p.changed)
	p.changed = make(chan struct{})
	p.s.publish(p.statusLocked())
}

func (p *Process) statusLocked() model.Service {
	svc := model.Service{
		ID: p.info.ID, Title: p.info.Title, Kind: "supervised", Phase: p.info.Phase, State: p.state,
		Restarts: p.recentLocked(), Serving: p.serving,
	}
	if p.reason != "" {
		svc.StateReason = model.Ptr(p.reason)
	}
	if p.info.Port > 0 {
		svc.Port = model.Ptr(p.info.Port)
	}
	if p.info.Path != "" {
		svc.Path = model.Ptr(p.info.Path)
	}
	if p.spec != nil && p.spec.Version != "" {
		svc.Version = model.Ptr(p.spec.Version)
	}
	if p.pid > 0 {
		svc.PID = model.Ptr(p.pid)
	}
	if p.startedAt != nil {
		svc.StartedAt = model.Ptr(p.startedAt.UTC())
	}
	if p.lastProbeAt != nil {
		svc.LastProbeAt = model.Ptr(p.lastProbeAt.UTC())
		svc.LastProbeOK = model.Ptr(*p.lastProbeOK)
	}
	if p.lastErr != "" {
		svc.LastError = model.Ptr(p.lastErr)
	}
	return svc
}

func (p *Process) recentLocked() int {
	cut := p.s.opt.Now().Add(-p.s.opt.Window)
	i := 0
	for i < len(p.restarts) && !p.restarts[i].After(cut) {
		i++
	}
	p.restarts = p.restarts[i:]
	return len(p.restarts)
}

// update runs fn under the lock while r is still the current run.
func (p *Process) update(r *run, fn func()) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.run != r {
		return false
	}
	fn()
	return true
}

func (p *Process) supervise(ctx context.Context, r *run, spec Spec, after <-chan struct{}) {
	defer close(r.done)
	if after != nil {
		select {
		case <-after:
		case <-ctx.Done():
			return
		}
	}
	for {
		err := p.once(ctx, r, spec)
		if ctx.Err() != nil {
			return
		}
		delay, stop := p.recordRestart(ctx, r, err)
		if stop {
			return
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// once runs the process until it exits, needs a restart (returned as an error) or ctx ends (nil).
func (p *Process) once(ctx context.Context, r *run, spec Spec) error {
	opt := p.s.opt
	pidPath := p.s.cfg.PidFile(p.info.ID)
	if pid := killOrphan(pidPath, opt.Grace); pid > 0 {
		p.s.log.Warn("supervisor: killed orphan", "service", p.info.ID, "pid", pid)
	}
	p.logf("starting %s %s", spec.Binary, strings.Join(spec.Args, " "))
	cmd := exec.Command(spec.Binary, spec.Args...)
	cmd.Env = mergeEnv(baseEnv(), spec.Env)
	cmd.Dir = spec.Dir
	cmd.Stdout = p.logw
	cmd.Stderr = p.logw
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		p.logf("start failed: %v", err)
		return fmt.Errorf("start: %w", err)
	}
	pid := cmd.Process.Pid
	if err := writePidFile(pidPath, pid, spec.Binary); err != nil {
		p.s.log.Warn("supervisor: pid file", "service", p.info.ID, "err", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer removePidFile(pidPath, pid)
	now := opt.Now()
	p.update(r, func() {
		p.pid = pid
		p.startedAt = &now
		p.setLocked(Starting, "")
	})
	defer func() {
		p.mu.Lock()
		if p.pid == pid {
			p.pid = 0
			p.startedAt = nil
		}
		p.mu.Unlock()
	}()

	exitErr := func(err error, what string) error {
		killGroup(pid, syscall.SIGKILL)
		if err == nil {
			err = errors.New("exit status 0")
		}
		p.logf("%s: %v", what, err)
		return fmt.Errorf("%s: %w", what, err)
	}

	startTimeout := opt.StartTimeout
	if spec.StartTimeout > 0 {
		startTimeout = spec.StartTimeout
	}
	deadline := time.NewTimer(startTimeout)
	defer deadline.Stop()
	poll := time.NewTicker(opt.StartPoll)
	for ready := spec.Probe == nil; !ready; {
		select {
		case <-ctx.Done():
			p.terminate(pid, exited)
			return nil
		case err := <-exited:
			return exitErr(err, "exited while starting")
		case <-deadline.C:
			p.terminate(pid, exited)
			p.logf("not ready after %s", startTimeout)
			return fmt.Errorf("not ready after %s", startTimeout)
		case <-poll.C:
			ready = p.probe(ctx, r, spec, false) == nil
		}
	}
	poll.Stop()
	since := opt.Now()
	p.update(r, func() { p.setLocked(Running, "") })

	tick := time.NewTicker(opt.ProbeInterval)
	defer tick.Stop()
	fails := 0
	for {
		select {
		case <-ctx.Done():
			p.terminate(pid, exited)
			return nil
		case err := <-exited:
			return exitErr(err, "exited")
		case <-tick.C:
			err := p.probe(ctx, r, spec, true)
			if ctx.Err() != nil {
				continue
			}
			if err == nil {
				fails = 0
				p.update(r, func() {
					p.setLocked(Running, "")
					if p.consecutive > 0 && opt.Now().Sub(since) >= opt.StableAfter {
						p.consecutive = 0
					}
				})
				continue
			}
			fails++
			p.update(r, func() { p.setLocked(Unhealthy, fmt.Sprintf("%d failed probe(s)", fails)) })
			if fails >= opt.FailedProbes {
				p.logf("%d failed probes, restarting: %v", fails, err)
				p.terminate(pid, exited)
				return fmt.Errorf("%d failed probes: %w", fails, err)
			}
		}
	}
}

func (p *Process) probe(ctx context.Context, r *run, spec Spec, record bool) error {
	if spec.Probe == nil {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, p.s.opt.ProbeTimeout)
	err := spec.Probe(pctx)
	cancel()
	if err != nil && !record {
		return err
	}
	now := p.s.opt.Now()
	p.update(r, func() {
		ok := err == nil
		p.lastProbeAt = &now
		p.lastProbeOK = &ok
		if err != nil {
			p.lastErr = "probe: " + err.Error()
		}
	})
	return err
}

// recordRestart counts a restart and returns the backoff delay, or stop when the run is over (failed or replaced).
func (p *Process) recordRestart(ctx context.Context, r *run, cause error) (time.Duration, bool) {
	opt := p.s.opt
	p.mu.Lock()
	if p.run != r {
		p.mu.Unlock()
		return 0, true
	}
	p.restarts = append(p.restarts, opt.Now())
	n := p.recentLocked()
	p.consecutive++
	if cause != nil {
		p.lastErr = cause.Error()
	}
	if n >= opt.MaxRestarts {
		p.run = nil
		msg := fmt.Sprintf("Restarted %d times in %s", n, fmtDuration(opt.Window))
		p.setLocked(Failed, msg)
		title := p.info.Title
		lastErr := p.lastErr
		p.mu.Unlock()
		p.logf("failed: %s; last error: %s", msg, lastErr)
		p.s.log.Error("supervisor: service failed", "service", p.info.ID, "restarts", n, "err", lastErr)
		if p.s.alerts != nil {
			p.s.alerts.Raise(ctx, alerts.ServiceFailed, alerts.Critical, title+" keeps stopping",
				fmt.Sprintf("%s. It stays stopped until it is started again. Last error: %s", msg, lastErr),
				model.Subject{ServiceID: p.info.ID})
		}
		return 0, true
	}
	delay := opt.Backoff(p.consecutive)
	p.setLocked(Starting, "Restarting in "+fmtDuration(delay))
	p.mu.Unlock()
	p.s.log.Warn("supervisor: restarting", "service", p.info.ID, "in", delay, "err", cause)
	return delay, false
}

func (p *Process) resolve(ctx context.Context) {
	if p.s.alerts != nil {
		p.s.alerts.Resolve(ctx, alerts.ServiceFailed, model.Subject{ServiceID: p.info.ID})
	}
}

// terminate stops the process group: SIGTERM, then SIGKILL after the grace period.
func (p *Process) terminate(pid int, exited <-chan error) {
	p.logf("stopping pid %d", pid)
	killGroup(pid, syscall.SIGTERM)
	t := time.NewTimer(p.s.opt.Grace)
	defer t.Stop()
	select {
	case <-exited:
	case <-t.C:
		p.logf("pid %d still running after %s, killing", pid, p.s.opt.Grace)
		killGroup(pid, syscall.SIGKILL)
		<-exited
	}
	killGroup(pid, syscall.SIGKILL)
}

func (p *Process) logf(format string, a ...any) {
	line := fmt.Sprintf("%s [harbord] %s\n", p.s.opt.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, a...))
	_, _ = p.logw.Write([]byte(line))
}

func killGroup(pid int, sig syscall.Signal) {
	if pid <= 1 {
		return
	}
	if err := syscall.Kill(-pid, sig); err != nil {
		_ = syscall.Kill(pid, sig)
	}
}

func mergeEnv(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	idx := map[string]int{}
	for _, kv := range append(append([]string{}, base...), extra...) {
		k, _, _ := strings.Cut(kv, "=")
		if i, ok := idx[k]; ok {
			out[i] = kv
			continue
		}
		idx[k] = len(out)
		out = append(out, kv)
	}
	return out
}

func fmtDuration(d time.Duration) string {
	switch {
	case d >= time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%d minutes", int(d/time.Minute))
	case d >= time.Second:
		return d.Round(time.Second).String()
	}
	return d.String()
}
