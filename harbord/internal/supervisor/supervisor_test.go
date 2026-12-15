package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

const helperEnv = "SUPERVISOR_TEST_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "":
		os.Exit(m.Run())
	case "sleep":
		fmt.Println("helper up")
		time.Sleep(time.Hour)
	case "crash":
		fmt.Println("helper crashing")
		os.Exit(3)
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		fmt.Println("helper ignoring SIGTERM")
		time.Sleep(time.Hour)
	}
	os.Exit(0)
}

type fakeAlerts struct {
	mu       sync.Mutex
	raised   []string
	resolved []string
}

func (f *fakeAlerts) Raise(_ context.Context, code, _, _, _ string, s model.Subject) *model.Alert {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.raised = append(f.raised, code+":"+s.ServiceID)
	return &model.Alert{Code: code}
}

func (f *fakeAlerts) Resolve(_ context.Context, code string, s model.Subject) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, code+":"+s.ServiceID)
}

func (f *fakeAlerts) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.raised), len(f.resolved)
}

func newTestSupervisor(t *testing.T, opt Options) (*Supervisor, *config.Config, *events.Bus, *fakeAlerts) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{StateDir: filepath.Join(dir, "state"), LogDir: filepath.Join(dir, "logs")}
	if opt.Grace == 0 {
		opt.Grace = 500 * time.Millisecond
	}
	if opt.StartPoll == 0 {
		opt.StartPoll = 10 * time.Millisecond
	}
	if opt.ProbeInterval == 0 {
		opt.ProbeInterval = 20 * time.Millisecond
	}
	bus := events.NewBus()
	al := &fakeAlerts{}
	s := New(cfg, bus, al, nil, opt)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.Shutdown(ctx)
	})
	return s, cfg, bus, al
}

func helperSpec(mode string, probe func(context.Context) error) *Spec {
	return &Spec{Binary: os.Args[0], Args: []string{"-test.run=^$"}, Env: []string{helperEnv + "=" + mode}, Version: "1.0",
		Probe: probe}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func waitState(t *testing.T, p *Process, state string) {
	t.Helper()
	waitFor(t, "state "+state, func() bool { return p.State() == state })
}

func processGone(pid int) bool { return !alive(pid) }

func TestLifecycle(t *testing.T) {
	s, cfg, bus, _ := newTestSupervisor(t, Options{})
	ch, _, _, cancel := bus.Subscribe([]string{events.ServiceState}, 0)
	defer cancel()
	p := s.Register(Info{ID: "kiwix", Title: "Kiwix", Path: "/library", Port: 8701})

	st := p.Status()
	if st.State != Unavailable || st.StateReason == nil || *st.StateReason != "Runtime not stocked" {
		t.Fatalf("initial status %+v", st)
	}
	var pe *problem.Error
	if err := p.Start(context.Background()); !errors.As(err, &pe) || pe.Code != "service_not_controllable" {
		t.Fatalf("start unavailable: %v", err)
	}

	p.SetSpec(helperSpec("sleep", func(context.Context) error { return nil }), "")
	p.Want(false, "No books stocked")
	st = p.Status()
	if st.State != Stopped || *st.StateReason != "No books stocked" {
		t.Fatalf("stopped status %+v", st)
	}
	if err := p.Start(context.Background()); !errors.As(err, &pe) {
		t.Fatalf("start with nothing to serve: %v", err)
	}

	p.Want(true, "")
	ctx, cancelWait := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelWait()
	if err := p.WaitRunning(ctx); err != nil {
		t.Fatal(err)
	}
	st = p.Status()
	if st.PID == nil || st.StartedAt == nil || st.Kind != "supervised" || st.Phase != "mvp" || *st.Port != 8701 ||
		*st.Version != "1.0" || *st.Path != "/library" {
		t.Fatalf("running status %+v", st)
	}
	pid := *st.PID
	rec, ok := readPidFile(cfg.PidFile("kiwix"))
	if !ok || rec.PID != pid {
		t.Fatalf("pid file %+v %v, want %d", rec, ok, pid)
	}
	waitFor(t, "probe", func() bool { s := p.Status(); return s.LastProbeOK != nil && *s.LastProbeOK })
	waitFor(t, "helper output", func() bool { l, _ := p.LogTail(10); return strings.Contains(l, "helper up") })

	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, Stopped)
	if st := p.Status(); *st.StateReason != "Stopped manually" || st.PID != nil {
		t.Fatalf("after stop %+v", st)
	}
	waitFor(t, "process exit", func() bool { return processGone(pid) })
	if _, err := os.Stat(cfg.PidFile("kiwix")); !os.IsNotExist(err) {
		t.Fatalf("pid file left behind: %v", err)
	}
	// A manual stop survives Want until Start.
	p.Want(true, "")
	if p.State() != Stopped {
		t.Fatalf("restarted after manual stop: %s", p.State())
	}
	if err := p.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, Running)

	p.SetSpec(nil, "")
	waitState(t, p, Unavailable)

	var states []string
	for len(ch) > 0 {
		ev := <-ch
		states = append(states, ev.Data.(model.Service).State)
	}
	want := "stopped starting running stopping stopped starting running stopping unavailable"
	if got := strings.Join(compact(states), " "); got != want {
		t.Fatalf("events %q, want %q", got, want)
	}

	log, err := p.LogTail(100)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "[harbord] starting") || !strings.Contains(log, "helper up") {
		t.Fatalf("log:\n%s", log)
	}
}

func compact(s []string) []string {
	var out []string
	for _, v := range s {
		if len(out) == 0 || out[len(out)-1] != v {
			out = append(out, v)
		}
	}
	return out
}

func TestCrashLoopBacksOffThenFails(t *testing.T) {
	var mu sync.Mutex
	var backoffs []int
	s, _, _, al := newTestSupervisor(t, Options{Backoff: func(n int) time.Duration {
		mu.Lock()
		backoffs = append(backoffs, n)
		mu.Unlock()
		return 5 * time.Millisecond
	}})
	p := s.Register(Info{ID: "ollama", Title: "Ollama"})
	p.SetSpec(helperSpec("crash", nil), "")
	p.Want(true, "")
	waitState(t, p, Failed)

	st := p.Status()
	if st.Restarts != 5 || st.LastError == nil || !strings.Contains(*st.LastError, "exit status 3") {
		t.Fatalf("failed status %+v", st)
	}
	mu.Lock()
	if got := fmt.Sprint(backoffs); got != "[1 2 3 4]" {
		t.Fatalf("backoff calls %s", got)
	}
	mu.Unlock()
	if raised, _ := al.counts(); raised != 1 || al.raised[0] != "service_failed:ollama" {
		t.Fatalf("alerts %v", al.raised)
	}
	// It stays down until started by hand.
	time.Sleep(50 * time.Millisecond)
	if p.State() != Failed {
		t.Fatalf("state %s", p.State())
	}
	p.Want(true, "")
	if p.State() != Failed {
		t.Fatalf("Want restarted a failed service")
	}
	if err := p.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := p.Status(); st.Restarts != 0 || (st.State != Starting && st.State != Failed) {
		t.Fatalf("after start %+v", st)
	}
	if _, resolved := al.counts(); resolved != 1 {
		t.Fatalf("alert not resolved")
	}
	waitState(t, p, Failed)
}

func TestDefaultBackoff(t *testing.T) {
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	for i, w := range want {
		if got := DefaultBackoff(i + 1); got != w {
			t.Fatalf("backoff(%d) = %s, want %s", i+1, got, w)
		}
	}
	if got := DefaultBackoff(9); got != 256*time.Second {
		t.Fatalf("backoff(9) = %s", got)
	}
	for _, n := range []int{10, 11, 50} {
		if got := DefaultBackoff(n); got != 5*time.Minute {
			t.Fatalf("backoff(%d) = %s", n, got)
		}
	}
}

func TestFailedProbesRestart(t *testing.T) {
	s, _, _, _ := newTestSupervisor(t, Options{Backoff: func(int) time.Duration { return 5 * time.Millisecond }})
	var sick atomic.Bool
	p := s.Register(Info{ID: "kiwix", Title: "Kiwix"})
	p.SetSpec(helperSpec("sleep", func(context.Context) error {
		if sick.Load() {
			return errors.New("sick")
		}
		return nil
	}), "")
	p.Want(true, "")
	waitState(t, p, Running)
	pid := *p.Status().PID

	sick.Store(true)
	waitState(t, p, Unhealthy)
	waitFor(t, "restart", func() bool { st := p.Status(); return st.Restarts == 1 })
	waitFor(t, "old process gone", func() bool { return processGone(pid) })
	sick.Store(false)
	waitState(t, p, Running)
	st := p.Status()
	if *st.PID == pid || st.LastError == nil || !strings.Contains(*st.LastError, "failed probes") {
		t.Fatalf("after probe restart %+v", st)
	}
}

func TestStopEscalatesToKill(t *testing.T) {
	s, _, _, _ := newTestSupervisor(t, Options{Grace: 200 * time.Millisecond})
	p := s.Register(Info{ID: "stubborn", Title: "Stubborn"})
	p.SetSpec(helperSpec("ignore-term", nil), "")
	p.Want(true, "")
	waitState(t, p, Running)
	waitFor(t, "helper ready", func() bool { l, _ := p.LogTail(10); return strings.Contains(l, "ignoring SIGTERM") })
	pid := *p.Status().PID
	start := time.Now()
	_ = p.Stop(context.Background())
	waitState(t, p, Stopped)
	if !processGone(pid) {
		t.Fatal("process survived")
	}
	if time.Since(start) < 200*time.Millisecond {
		t.Fatal("killed before the grace period")
	}
}

func TestKillOrphans(t *testing.T) {
	s, cfg, _, _ := newTestSupervisor(t, Options{})
	start := func() (*exec.Cmd, chan struct{}) {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), helperEnv+"=sleep")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return cmd, done
	}
	orphan, orphanDone := start()
	other, otherDone := start()
	if err := writePidFile(cfg.PidFile("kiwix"), orphan.Process.Pid, os.Args[0]); err != nil {
		t.Fatal(err)
	}
	// A pid reused by another program is left alone.
	if err := writePidFile(cfg.PidFile("ollama"), other.Process.Pid, "/usr/local/bin/ollama"); err != nil {
		t.Fatal(err)
	}
	s.KillOrphans()
	select {
	case <-orphanDone:
	case <-time.After(5 * time.Second):
		t.Fatal("orphan still running")
	}
	select {
	case <-otherDone:
		t.Fatal("killed a process that wasn't ours")
	case <-time.After(100 * time.Millisecond):
	}
	for _, name := range []string{"kiwix", "ollama"} {
		if _, err := os.Stat(cfg.PidFile(name)); !os.IsNotExist(err) {
			t.Fatalf("%s pid file not removed", name)
		}
	}

	// Starting a service also clears its own orphan.
	orphan2, orphan2Done := start()
	if err := writePidFile(cfg.PidFile("kiwix"), orphan2.Process.Pid, os.Args[0]); err != nil {
		t.Fatal(err)
	}
	p := s.Register(Info{ID: "kiwix", Title: "Kiwix"})
	p.SetSpec(helperSpec("sleep", nil), "")
	p.Want(true, "")
	select {
	case <-orphan2Done:
	case <-time.After(5 * time.Second):
		t.Fatal("orphan not killed on start")
	}
	waitState(t, p, Running)
}

func TestLogRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "svc.log")
	r := NewLogFile(path, 100, 3)
	for i := range 20 {
		fmt.Fprintf(r, "line %02d %s\n", i, strings.Repeat("x", 20))
	}
	r.Close()
	for i, want := range []bool{true, true, true, false} {
		name := path
		if i > 0 {
			name = fmt.Sprintf("%s.%d", path, i)
		}
		_, err := os.Stat(name)
		if (err == nil) != want {
			t.Fatalf("%s exists=%v, want %v", name, err == nil, want)
		}
		if err == nil {
			if st, _ := os.Stat(name); st.Size() > 100 {
				t.Fatalf("%s is %d bytes", name, st.Size())
			}
		}
	}
	tail, err := r.Tail(5)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(tail), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[0], "line 15") || !strings.HasPrefix(lines[4], "line 19") {
		t.Fatalf("tail %q", tail)
	}
	// Reopening continues the current file's size.
	r2 := NewLogFile(path, 100, 3)
	fmt.Fprintf(r2, "more\n")
	r2.Close()
	if tail, _ := r2.Tail(1); tail != "more\n" {
		t.Fatalf("tail after reopen %q", tail)
	}
}

func TestHTTPProbe(t *testing.T) {
	code := atomic.Int32{}
	code.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(code.Load()))
	}))
	defer srv.Close()
	probe := HTTPProbe(nil, srv.URL+"/health")
	if err := probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	code.Store(503)
	if err := probe(context.Background()); err == nil {
		t.Fatal("503 passed")
	}
}
