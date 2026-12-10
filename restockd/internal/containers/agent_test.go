package containers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeRuntime struct {
	mu        sync.Mutex
	system    bool
	startErr  error
	kernel    string
	images    map[string]bool
	archives  map[string][]string
	networks  map[string]bool
	volumes   map[string]string
	running   map[string]Container
	stopped   map[string]bool
	ips       map[string]string
	next      int
	calls     []string
	runErr    map[string]error
	execOut   string
	execInput []byte
}

func newFake() *fakeRuntime {
	return &fakeRuntime{images: map[string]bool{}, archives: map[string][]string{}, networks: map[string]bool{},
		volumes: map[string]string{}, running: map[string]Container{}, stopped: map[string]bool{}, ips: map[string]string{},
		runErr: map[string]error{}}
}

func (f *fakeRuntime) log(s string) { f.calls = append(f.calls, s) }

func (f *fakeRuntime) SystemRunning(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.system
}
func (f *fakeRuntime) SystemStart(_ context.Context, root string, k bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log(fmt.Sprintf("system start %s kernel-install=%v", root, k))
	if f.startErr != nil {
		return f.startErr
	}
	f.system = true
	return nil
}
func (f *fakeRuntime) SystemStop(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("system stop")
	f.system = false
	return nil
}
func (f *fakeRuntime) SetKernel(_ context.Context, p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("kernel " + p)
	f.kernel = p
	return nil
}
func (f *fakeRuntime) HasImage(_ context.Context, r string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[r]
}
func (f *fakeRuntime) LoadImages(_ context.Context, p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("load " + p)
	for _, r := range f.archives[p] {
		f.images[r] = true
	}
	return nil
}
func (f *fakeRuntime) HasNetwork(_ context.Context, n string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.networks[n]
}
func (f *fakeRuntime) CreateNetwork(_ context.Context, n Network) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("network " + n.Name + " " + n.Subnet)
	f.networks[n.Name] = true
	return nil
}
func (f *fakeRuntime) Volumes(context.Context) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for k, v := range f.volumes {
		out[k] = v
	}
	return out, nil
}
func (f *fakeRuntime) CreateVolume(_ context.Context, v Volume) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("volume " + v.Name + " " + v.Size)
	f.volumes[v.Name] = "/img/" + v.Name
	return nil
}
func (f *fakeRuntime) List(context.Context) ([]ContainerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ContainerState
	for n := range f.running {
		out = append(out, ContainerState{Name: n, State: StateRunning, IP: f.ips[n]})
	}
	for n := range f.stopped {
		out = append(out, ContainerState{Name: n, State: "stopped"})
	}
	slices.SortFunc(out, func(a, b ContainerState) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
func (f *fakeRuntime) Run(_ context.Context, c Container) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("run " + c.Name + " " + strings.Join(c.Env, ","))
	if err := f.runErr[c.Name]; err != nil {
		return err
	}
	if _, ok := f.running[c.Name]; ok {
		return errors.New("exists")
	}
	f.next++
	f.running[c.Name] = c
	f.ips[c.Name] = fmt.Sprintf("192.168.70.%d", f.next+1)
	return nil
}
func (f *fakeRuntime) Stop(_ context.Context, n string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("stop " + n)
	if _, ok := f.running[n]; ok {
		delete(f.running, n)
		f.stopped[n] = true
	}
	return nil
}
func (f *fakeRuntime) Remove(_ context.Context, n string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("rm " + n)
	delete(f.running, n)
	delete(f.stopped, n)
	return nil
}
func (f *fakeRuntime) Exec(_ context.Context, n string, args []string, in io.Reader, out io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("exec " + n + " " + strings.Join(args, " "))
	if in != nil {
		f.execInput, _ = io.ReadAll(in)
	}
	if out != nil {
		_, _ = io.WriteString(out, f.execOut)
	}
	return nil
}

func (f *fakeRuntime) kill(n string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.running, n)
	f.stopped[n] = true
}

func (f *fakeRuntime) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeRuntime) resetCalls() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

func testStack(probe string) *Stack {
	return &Stack{
		Kernel:   "/stock/kernel/vmlinux",
		Archives: []Archive{{Path: "/stock/images.tar", Images: []string{"redis:9", "app:1"}}},
		Network:  &Network{Name: "int", Subnet: "192.168.70.0/24"},
		Volumes:  []Volume{{Name: "pg", Size: "20G"}},
		Containers: []Container{
			{Name: "redis", Image: "redis:9"},
			{Name: "app", Image: "app:1", Env: []string{"REDIS={{ip:redis}}"}},
		},
		Probe:        probe,
		StartTimeout: Duration(2 * time.Second),
	}
}

func newTestAgent(t *testing.T, rt Runtime, loggedIn bool) *Agent {
	t.Helper()
	return NewAgent(AgentOptions{Runtime: rt, AppRoot: t.TempDir(), StackFile: filepath.Join(t.TempDir(), "stack.json"),
		LoggedIn: func() bool { return loggedIn }, Settle: 5 * time.Millisecond, Retry: time.Millisecond,
		Watch: time.Millisecond})
}

func TestAgentStartsStackInOrder(t *testing.T) {
	var up atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	rt := newFake()
	rt.archives["/stock/images.tar"] = []string{"redis:9", "app:1"}
	a := newTestAgent(t, rt, true)
	if err := a.SetStack(testStack(srv.URL)); err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(30 * time.Millisecond); up.Store(true) }()
	a.opMu.Lock()
	a.step(context.Background())
	a.opMu.Unlock()
	st := a.Status()
	if st.State != StateRunning || st.Generation == "" || st.Generation != st.Wanted {
		t.Fatalf("status = %+v", st)
	}
	want := []string{
		"system start " + a.appRoot + " kernel-install=false",
		"kernel /stock/kernel/vmlinux",
		"load /stock/images.tar",
		"network int 192.168.70.0/24",
		"volume pg 20G",
		"run redis ",
		"run app REDIS=192.168.70.2",
	}
	if got := rt.callLog(); !slices.Equal(got, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if rt.running["app"].Network != "int" {
		t.Fatalf("app network = %q", rt.running["app"].Network)
	}

	// A steady step only probes.
	rt.resetCalls()
	a.opMu.Lock()
	a.step(context.Background())
	a.opMu.Unlock()
	if got := rt.callLog(); len(got) != 0 {
		t.Fatalf("steady step calls: %v", got)
	}

	// A container that dies is recreated with the whole stack, the later ones stopped first.
	rt.kill("redis")
	rt.resetCalls()
	a.opMu.Lock()
	a.step(context.Background())
	a.opMu.Unlock()
	got := rt.callLog()
	if !slices.Equal(got[:3], []string{"stop app", "rm app", "rm redis"}) || a.Status().State != StateRunning {
		t.Fatalf("recreate calls: %v, state %s", got, a.Status().State)
	}

	// Stopping removes the containers and stops the runtime.
	rt.resetCalls()
	_ = a.SetStack(nil)
	a.opMu.Lock()
	a.step(context.Background())
	a.opMu.Unlock()
	if got := rt.callLog(); !slices.Equal(got, []string{"stop app", "rm app", "stop redis", "rm redis", "system stop"}) {
		t.Fatalf("down calls: %v", got)
	}
	if st := a.Status(); st.State != StateStopped || st.Wanted != "" {
		t.Fatalf("status after down = %+v", st)
	}
	if _, err := os.Stat(a.stackFile); !os.IsNotExist(err) {
		t.Fatalf("stack file left behind: %v", err)
	}
}

func TestAgentWatchdogRecreatesAfterMisses(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	rt := newFake()
	rt.archives["/stock/images.tar"] = []string{"redis:9", "app:1"}
	a := newTestAgent(t, rt, true)
	_ = a.SetStack(testStack(srv.URL))
	step := func() {
		a.opMu.Lock()
		a.step(context.Background())
		a.opMu.Unlock()
	}
	step()
	up.Store(false)
	step()
	step()
	if st := a.Status(); st.State != StateUnhealthy || !strings.Contains(st.Reason, "2 of 3") {
		t.Fatalf("status = %+v", st)
	}
	step()
	if a.running != "" {
		t.Fatal("third miss should mark the stack for recreation")
	}
	up.Store(true)
	rt.resetCalls()
	step()
	if got := rt.callLog(); !slices.Contains(got, "rm redis") || !slices.Contains(got, "run redis ") {
		t.Fatalf("calls = %v", got)
	}
	if a.Status().State != StateRunning {
		t.Fatalf("state = %s", a.Status().State)
	}
}

func TestAgentWaitsForLogin(t *testing.T) {
	rt := newFake()
	rt.startErr = errors.New("XPC connection error")
	for _, tc := range []struct {
		loggedIn bool
		state    string
	}{{false, StateWaitingForLogin}, {true, StateFailed}} {
		a := newTestAgent(t, rt, tc.loggedIn)
		_ = a.SetStack(testStack(""))
		a.opMu.Lock()
		next := a.step(context.Background())
		a.opMu.Unlock()
		if st := a.Status(); st.State != tc.state || !strings.Contains(st.Reason, "XPC") {
			t.Fatalf("logged in %v: status = %+v", tc.loggedIn, st)
		}
		if next != a.retry {
			t.Fatalf("next = %s", next)
		}
	}
}

func TestAgentResumesSavedStackAndRejectsBadOnes(t *testing.T) {
	rt := newFake()
	rt.archives["/stock/images.tar"] = []string{"redis:9", "app:1"}
	a := newTestAgent(t, rt, true)
	s := testStack("")
	if err := a.SetStack(s); err != nil {
		t.Fatal(err)
	}
	b := NewAgent(AgentOptions{Runtime: rt, AppRoot: a.appRoot, StackFile: a.stackFile})
	b.load()
	if _, g := b.wanted(); g != s.Generation() {
		t.Fatalf("resumed generation %q, want %q", g, s.Generation())
	}
	if err := a.SetStack(&Stack{Containers: []Container{{Name: "x", Image: "i"}, {Name: "x", Image: "i"}}}); err == nil {
		t.Fatal("duplicate names accepted")
	}
}

func TestAgentAPIExecAndVolumeCopy(t *testing.T) {
	rt := newFake()
	rt.archives["/stock/images.tar"] = []string{"redis:9", "app:1"}
	rt.execOut = "-- dump --\n"
	a := newTestAgent(t, rt, true)
	c := NewClientWith(a.Handler())
	ctx := context.Background()
	if _, err := c.SetStack(ctx, testStack("")); err != nil {
		t.Fatal(err)
	}
	dump := filepath.Join(t.TempDir(), "immich.sql")
	if err := c.Exec(ctx, ExecRequest{Container: "app", Args: []string{"pg_dump"}, Output: dump}); !errors.Is(err, ErrBusy) {
		t.Fatalf("exec before start: %v", err)
	}
	a.opMu.Lock()
	a.step(ctx)
	a.opMu.Unlock()
	if err := c.Exec(ctx, ExecRequest{Container: "app", Args: []string{"pg_dump", "-U", "postgres"}, Output: dump}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dump); string(b) != "-- dump --\n" {
		t.Fatalf("dump = %q", b)
	}
	if err := c.Exec(ctx, ExecRequest{Container: "app", Args: []string{"psql"}, Input: dump}); err != nil {
		t.Fatal(err)
	}
	if string(rt.execInput) != "-- dump --\n" {
		t.Fatalf("exec input = %q", rt.execInput)
	}

	img := a.VolumeImage("pg")
	_ = os.MkdirAll(filepath.Dir(img), 0o700)
	_ = os.WriteFile(img, []byte("v1"), 0o600)
	backup := filepath.Join(t.TempDir(), "b", "pg.img")
	if err := c.BackupVolume(ctx, "pg", backup); !errors.Is(err, ErrBusy) {
		t.Fatalf("backup while running: %v", err)
	}
	if _, err := c.SetStack(ctx, nil); err != nil {
		t.Fatal(err)
	}
	a.opMu.Lock()
	a.step(ctx)
	a.opMu.Unlock()
	if err := c.BackupVolume(ctx, "pg", backup); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(img, []byte("v2"), 0o600)
	if err := c.RestoreVolume(ctx, "pg", backup); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(img); string(b) != "v1" {
		t.Fatalf("restored image = %q", b)
	}
	if err := c.BackupVolume(ctx, "../x", backup); err == nil {
		t.Fatal("bad volume name accepted")
	}
	st, err := c.Status(ctx)
	if err != nil || st.State != StateStopped {
		t.Fatalf("status %+v, %v", st, err)
	}
}

func TestParseList(t *testing.T) {
	for _, in := range []string{
		`[{"configuration":{"id":"pg"},"status":"running","networks":[{"ipv4Address":"192.168.70.3/24"}]}]`,
		`[{"configuration":{"id":"pg"},"status":{"state":"running","networks":[{"ipv4Address":"192.168.70.3/24"}]}}]`,
	} {
		got, err := parseList([]byte(in))
		if err != nil || len(got) != 1 || got[0] != (ContainerState{Name: "pg", State: "running", IP: "192.168.70.3"}) {
			t.Fatalf("parseList(%s) = %+v, %v", in, got, err)
		}
	}
}

func TestLauncherPlistAndEnsure(t *testing.T) {
	dir := t.TempDir()
	var calls []string
	loaded := false
	l := &Launcher{Label: "io.example.containers", Program: "/usr/local/bin/restockd", Args: []string{"containers", "--run-dir", "/x & y"},
		Plist: filepath.Join(dir, "agent.plist"), Log: filepath.Join(dir, "agent.log"), Env: map[string]string{"PATH": "/usr/bin"}, UID: 401,
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, strings.Join(args, " "))
			switch args[0] {
			case "print":
				if !loaded {
					return nil, errors.New("not found")
				}
			case "bootstrap":
				loaded = true
			case "bootout":
				loaded = false
			}
			return nil, nil
		}}
	p := string(l.PlistBytes())
	for _, s := range []string{"<string>Background</string>", "<string>/x &amp; y</string>", "<key>SuccessfulExit</key>", "<key>PATH</key>"} {
		if !strings.Contains(p, s) {
			t.Fatalf("plist lacks %s:\n%s", s, p)
		}
	}
	ctx := context.Background()
	if err := l.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := l.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	l.Args = append(l.Args, "--new")
	if err := l.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := l.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"print user/401/io.example.containers", "bootstrap user/401 " + l.Plist,
		"print user/401/io.example.containers",
		"print user/401/io.example.containers", "bootout user/401/io.example.containers", "bootstrap user/401 " + l.Plist,
		"print user/401/io.example.containers", "bootout user/401/io.example.containers",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}
	if _, err := os.Stat(l.Plist); !os.IsNotExist(err) {
		t.Fatal("plist left behind")
	}
}
