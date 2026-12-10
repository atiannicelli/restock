package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrBusy is returned for requests that need the stack in another state.
var ErrBusy = errors.New("containers: busy")

// Agent keeps the runtime and the wanted stack running. It is the only caller of the runtime in its app root.
type Agent struct {
	rt      Runtime
	appRoot string
	// stackFile keeps the wanted stack, so a restarted agent carries on without waiting for restockd.
	stackFile string
	probe     *http.Client
	log       *slog.Logger
	now       func() time.Time
	loggedIn  func() bool
	session   string

	retry       time.Duration
	watch       time.Duration
	probeMisses int
	settle      time.Duration

	mu     sync.Mutex
	want   *Stack
	status Status
	wake   chan struct{}
	// opMu serialises convergence with exec and volume copies.
	opMu sync.Mutex

	// Owned by the loop, under opMu.
	running string
	last    *Stack
	kernel  string
	misses  int
}

// AgentOptions configure an Agent.
type AgentOptions struct {
	Runtime Runtime
	// AppRoot is the runtime's state folder.
	AppRoot string
	// StackFile keeps the wanted stack across agent restarts.
	StackFile string
	Log       *slog.Logger
	Now       func() time.Time
	// LoggedIn reports whether someone is logged in at the Mac. By default, whether /dev/console belongs to a user.
	LoggedIn func() bool
	// Session is launchd's session name for the agent, reported in its status.
	Session string
	// Retry is how often a failed start is retried (15 s); Watch how often a running stack is probed (30 s);
	// ProbeMisses how many failed probes in a row recreate the stack (3); Settle how often the start-up probe
	// polls (2 s).
	Retry, Watch, Settle time.Duration
	ProbeMisses          int
}

// NewAgent returns an agent. Run starts it.
func NewAgent(o AgentOptions) *Agent {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.LoggedIn == nil {
		o.LoggedIn = ConsoleUserLoggedIn
	}
	if o.Retry <= 0 {
		o.Retry = 15 * time.Second
	}
	if o.Watch <= 0 {
		o.Watch = 30 * time.Second
	}
	if o.Settle <= 0 {
		o.Settle = 2 * time.Second
	}
	if o.ProbeMisses <= 0 {
		o.ProbeMisses = 3
	}
	a := &Agent{
		rt: o.Runtime, appRoot: o.AppRoot, stackFile: o.StackFile, log: o.Log, now: o.Now, loggedIn: o.LoggedIn,
		session: o.Session, retry: o.Retry, watch: o.Watch, settle: o.Settle, probeMisses: o.ProbeMisses,
		probe: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}},
		wake:  make(chan struct{}, 1),
	}
	a.status = Status{State: StateStopped, Since: a.now().UTC(), Session: o.Session, PID: os.Getpid()}
	return a
}

// ConsoleUserLoggedIn reports whether a user (not the login window, which runs as root) owns the console.
func ConsoleUserLoggedIn() bool {
	st, err := os.Stat("/dev/console")
	if err != nil {
		return true
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return s.Uid != 0
	}
	return true
}

// Status returns the agent's status.
func (a *Agent) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.status
	s.Containers = slices.Clone(s.Containers)
	s.Wanted = a.want.Generation()
	return s
}

// SetStack sets the wanted stack; nil stops everything.
func (a *Agent) SetStack(s *Stack) error {
	if s != nil {
		if err := validate(s); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.want = s
	a.mu.Unlock()
	if err := a.save(s); err != nil {
		a.log.Warn("containers: save the wanted stack", "err", err)
	}
	a.Wake()
	return nil
}

func validate(s *Stack) error {
	seen := map[string]bool{}
	for _, c := range s.Containers {
		if c.Name == "" || c.Image == "" {
			return fmt.Errorf("containers: a container needs a name and an image")
		}
		if seen[c.Name] {
			return fmt.Errorf("containers: two containers called %s", c.Name)
		}
		seen[c.Name] = true
	}
	if len(s.Containers) == 0 {
		return fmt.Errorf("containers: a stack needs a container")
	}
	return nil
}

// Wake makes the loop look at the stack now.
func (a *Agent) Wake() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *Agent) wanted() (*Stack, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.want, a.want.Generation()
}

func (a *Agent) set(state, reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status.State != state || a.status.Reason != reason {
		a.status.Since = a.now().UTC()
		if state != a.status.State {
			a.log.Info("containers: "+state, "reason", reason)
		}
	}
	a.status.State, a.status.Reason, a.status.Generation = state, reason, a.running
}

func (a *Agent) setContainers(cs []ContainerState) {
	a.mu.Lock()
	a.status.Containers = cs
	a.mu.Unlock()
}

func (a *Agent) save(s *Stack) error {
	if a.stackFile == "" {
		return nil
	}
	if s == nil {
		err := os.Remove(a.stackFile)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := a.stackFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, a.stackFile)
}

func (a *Agent) load() {
	if a.stackFile == "" {
		return
	}
	b, err := os.ReadFile(a.stackFile)
	if err != nil {
		return
	}
	var s Stack
	if err := json.Unmarshal(b, &s); err != nil || validate(&s) != nil {
		a.log.Warn("containers: ignoring a bad saved stack", "file", a.stackFile, "err", err)
		return
	}
	a.mu.Lock()
	a.want = &s
	a.mu.Unlock()
}

// Run converges until ctx ends, then stops the stack and the runtime.
func (a *Agent) Run(ctx context.Context) {
	a.load()
	for {
		a.opMu.Lock()
		next := a.step(ctx)
		a.opMu.Unlock()
		select {
		case <-ctx.Done():
			a.shutdown()
			return
		case <-a.wake:
		case <-time.After(next):
		}
	}
}

func (a *Agent) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	a.opMu.Lock()
	defer a.opMu.Unlock()
	if a.running != "" || a.rt.SystemRunning(ctx) {
		a.set(StateStopping, "The agent is stopping")
		a.down(ctx, true)
	}
	a.set(StateStopped, "")
}

// step does one round of convergence and returns when to look again.
func (a *Agent) step(ctx context.Context) time.Duration {
	want, gen := a.wanted()
	if want == nil {
		if a.running != "" || a.rt.SystemRunning(ctx) {
			a.set(StateStopping, "")
			a.down(ctx, true)
		}
		a.set(StateStopped, "")
		return time.Hour
	}
	if !a.rt.SystemRunning(ctx) {
		a.running, a.kernel = "", ""
		a.set(StateStarting, "Starting the container runtime")
		if err := a.rt.SystemStart(ctx, a.appRoot, want.Kernel == ""); err != nil {
			if !a.loggedIn() {
				a.set(StateWaitingForLogin, "The container runtime won't start until someone logs in to this Mac: "+short(err))
			} else {
				a.set(StateFailed, "The container runtime didn't start: "+short(err))
			}
			return a.retry
		}
	}
	if want.Kernel != "" && a.kernel != want.Kernel {
		if err := a.rt.SetKernel(ctx, want.Kernel); err != nil {
			a.set(StateFailed, "Couldn't install the stocked kernel: "+short(err))
			return a.retry
		}
		a.kernel = want.Kernel
	}
	if err := a.prepare(ctx, want); err != nil {
		a.set(StateFailed, err.Error())
		return a.retry
	}
	list, err := a.rt.List(ctx)
	if err != nil {
		a.set(StateFailed, "Couldn't list the containers: "+short(err))
		return a.retry
	}
	a.setContainers(list)
	if a.running != gen || !allRunning(list, want) {
		if a.running == gen {
			a.log.Warn("containers: a container stopped; recreating the stack")
		}
		return a.up(ctx, want, gen, list)
	}
	if a.check(ctx, want) {
		a.misses = 0
		a.set(StateRunning, "")
		return a.watch
	}
	a.misses++
	if a.misses >= a.probeMisses {
		a.log.Warn("containers: the stack stopped answering; recreating it", "misses", a.misses)
		a.running = ""
		a.set(StateUnhealthy, "Not answering; restarting")
		return 0
	}
	a.set(StateUnhealthy, fmt.Sprintf("Not answering (%d of %d checks)", a.misses, a.probeMisses))
	return a.watch
}

// prepare loads missing images and creates the network and volumes.
func (a *Agent) prepare(ctx context.Context, want *Stack) error {
	for _, ar := range want.Archives {
		missing := slices.ContainsFunc(ar.Images, func(ref string) bool { return !a.rt.HasImage(ctx, ref) })
		if !missing {
			continue
		}
		a.set(StateStarting, "Loading images from "+filepath.Base(ar.Path))
		if err := a.rt.LoadImages(ctx, ar.Path); err != nil {
			return fmt.Errorf("Couldn't load the images in %s: %s", filepath.Base(ar.Path), short(err))
		}
		for _, ref := range ar.Images {
			if !a.rt.HasImage(ctx, ref) {
				return fmt.Errorf("%s doesn't contain %s", filepath.Base(ar.Path), ref)
			}
		}
	}
	for _, c := range want.Containers {
		if !a.rt.HasImage(ctx, c.Image) {
			return fmt.Errorf("The image %s isn't stocked", c.Image)
		}
	}
	if n := want.Network; n != nil && !a.rt.HasNetwork(ctx, n.Name) {
		if err := a.rt.CreateNetwork(ctx, *n); err != nil {
			return fmt.Errorf("Couldn't create the network %s: %s", n.Name, short(err))
		}
	}
	if len(want.Volumes) > 0 {
		have, err := a.rt.Volumes(ctx)
		if err != nil {
			return fmt.Errorf("Couldn't list the volumes: %s", short(err))
		}
		for _, v := range want.Volumes {
			if _, ok := have[v.Name]; ok {
				continue
			}
			if err := a.rt.CreateVolume(ctx, v); err != nil {
				return fmt.Errorf("Couldn't create the volume %s: %s", v.Name, short(err))
			}
		}
	}
	return nil
}

func allRunning(list []ContainerState, want *Stack) bool {
	for _, c := range want.Containers {
		i := slices.IndexFunc(list, func(s ContainerState) bool { return s.Name == c.Name })
		if i < 0 || list[i].State != StateRunning {
			return false
		}
	}
	return true
}

// up recreates the containers of want and waits for the probe.
func (a *Agent) up(ctx context.Context, want *Stack, gen string, list []ContainerState) time.Duration {
	a.running = ""
	a.set(StateStarting, "Starting the containers")
	a.removeContainers(ctx, want, list)
	a.last = want
	ips := map[string]string{}
	for _, c := range want.Containers {
		if want.Network != nil {
			c.Network = want.Network.Name
		}
		c.Env = slices.Clone(c.Env)
		for i, e := range c.Env {
			c.Env[i] = expandIPs(e, ips)
		}
		a.set(StateStarting, "Starting "+c.Name)
		if err := a.rt.Run(ctx, c); err != nil {
			a.set(StateFailed, "Couldn't start "+c.Name+": "+short(err))
			return a.retry
		}
		ip, err := a.waitIP(ctx, c.Name)
		if err != nil {
			a.set(StateFailed, err.Error())
			return a.retry
		}
		ips[c.Name] = ip
	}
	a.running = gen
	a.misses = 0
	if want.Probe == "" {
		a.set(StateRunning, "")
		return a.watch
	}
	a.set(StateStarting, "Waiting for the app to answer")
	timeout := time.Duration(want.StartTimeout)
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	deadline := a.now().Add(timeout)
	lastList := a.now()
	for !a.check(ctx, want) {
		if _, g := a.wanted(); g != gen || ctx.Err() != nil {
			return 0
		}
		if a.now().After(deadline) {
			a.running = ""
			a.set(StateFailed, fmt.Sprintf("The app didn't answer within %s", timeout))
			return a.retry
		}
		if a.now().Sub(lastList) >= 10*a.settle {
			lastList = a.now()
			if l, err := a.rt.List(ctx); err == nil {
				a.setContainers(l)
				if !allRunning(l, want) {
					a.running = ""
					a.set(StateFailed, "A container stopped while starting: "+stoppedNames(l, want))
					return a.retry
				}
			}
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(a.settle):
		}
	}
	if l, err := a.rt.List(ctx); err == nil {
		a.setContainers(l)
	}
	a.set(StateRunning, "")
	return a.watch
}

func stoppedNames(list []ContainerState, want *Stack) string {
	var out []string
	for _, c := range want.Containers {
		i := slices.IndexFunc(list, func(s ContainerState) bool { return s.Name == c.Name })
		if i < 0 || list[i].State != StateRunning {
			out = append(out, c.Name)
		}
	}
	return strings.Join(out, ", ")
}

func (a *Agent) waitIP(ctx context.Context, name string) (string, error) {
	for range 30 {
		l, err := a.rt.List(ctx)
		if err == nil {
			for _, s := range l {
				if s.Name == name && s.IP != "" {
					return s.IP, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(a.settle / 2):
		}
	}
	return "", fmt.Errorf("%s has no IP address", name)
}

// expandIPs replaces {{ip:NAME}} with the IP of container NAME.
func expandIPs(s string, ips map[string]string) string {
	for name, ip := range ips {
		s = strings.ReplaceAll(s, "{{ip:"+name+"}}", ip)
	}
	return s
}

func (a *Agent) check(ctx context.Context, want *Stack) bool {
	if want.Probe == "" {
		return true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, want.Probe, nil)
	if err != nil {
		return false
	}
	resp, err := a.probe.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	return resp.StatusCode/100 == 2
}

// removeContainers stops and removes the containers of want and of the last stack, the later ones first, then any
// other container in the list: the agent owns this runtime.
func (a *Agent) removeContainers(ctx context.Context, want *Stack, list []ContainerState) {
	var order []string
	for _, s := range []*Stack{a.last, want} {
		if s == nil {
			continue
		}
		for i := len(s.Containers) - 1; i >= 0; i-- {
			if n := s.Containers[i].Name; !slices.Contains(order, n) {
				order = append(order, n)
			}
		}
	}
	for _, s := range list {
		if !slices.Contains(order, s.Name) {
			order = append(order, s.Name)
		}
	}
	for _, n := range order {
		i := slices.IndexFunc(list, func(s ContainerState) bool { return s.Name == n })
		if i < 0 {
			continue
		}
		if list[i].State == StateRunning {
			if err := a.rt.Stop(ctx, n); err != nil {
				a.log.Warn("containers: stop", "container", n, "err", err)
			}
		}
		if err := a.rt.Remove(ctx, n); err != nil {
			a.log.Warn("containers: remove", "container", n, "err", err)
		}
	}
}

// down removes every container and, with system, stops the runtime.
func (a *Agent) down(ctx context.Context, system bool) {
	if a.rt.SystemRunning(ctx) {
		list, err := a.rt.List(ctx)
		if err != nil {
			a.log.Warn("containers: list", "err", err)
		}
		a.removeContainers(ctx, nil, list)
		if system {
			if err := a.rt.SystemStop(ctx); err != nil {
				a.log.Warn("containers: stop the runtime", "err", err)
			}
		}
	}
	a.running, a.kernel, a.misses = "", "", 0
	a.setContainers(nil)
}

// Exec runs a command in a running container of the stack.
func (a *Agent) Exec(ctx context.Context, r ExecRequest) error {
	a.opMu.Lock()
	defer a.opMu.Unlock()
	if a.running == "" || a.last == nil || !slices.ContainsFunc(a.last.Containers, func(c Container) bool { return c.Name == r.Container }) {
		return fmt.Errorf("%w: %s isn't running", ErrBusy, r.Container)
	}
	var in io.Reader
	if r.Input != "" {
		f, err := os.Open(r.Input)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	if r.Output == "" {
		return a.rt.Exec(ctx, r.Container, r.Args, in, nil)
	}
	tmp := r.Output + ".partial"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = a.rt.Exec(ctx, r.Container, r.Args, in, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, r.Output)
}

// VolumeImage is a named volume's disk image in the app root.
func (a *Agent) VolumeImage(name string) string {
	return filepath.Join(a.appRoot, "volumes", name, "volume.img")
}

// CopyVolume copies a volume's disk image to (backup) or from (restore) v.Path, cloning it where the filesystem
// allows. The stack must be stopped, so the image is consistent.
func (a *Agent) CopyVolume(ctx context.Context, v VolumeCopy, restore bool) error {
	a.opMu.Lock()
	defer a.opMu.Unlock()
	if want, _ := a.wanted(); want != nil || a.running != "" {
		return fmt.Errorf("%w: stop the stack first", ErrBusy)
	}
	if strings.ContainsAny(v.Volume, "/\\") || v.Volume == "" || v.Volume == "." || v.Volume == ".." {
		return fmt.Errorf("containers: bad volume name %q", v.Volume)
	}
	img := a.VolumeImage(v.Volume)
	src, dst := img, v.Path
	if restore {
		src, dst = v.Path, img
	}
	if _, err := os.Stat(src); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := dst + ".partial"
	_ = os.Remove(tmp)
	// cp -c clones on APFS; across volumes it fails, so copy normally.
	if err := exec.CommandContext(ctx, "/bin/cp", "-c", src, tmp).Run(); err != nil {
		_ = os.Remove(tmp)
		if out, err := exec.CommandContext(ctx, "/bin/cp", src, tmp).CombinedOutput(); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("copy %s: %v: %s", src, err, strings.TrimSpace(string(out)))
		}
	}
	return os.Rename(tmp, dst)
}

func short(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, "\n"); i >= 0 && len(s)-i > 20 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
