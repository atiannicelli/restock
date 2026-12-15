package lan

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/bonjour"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/connectivity"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	c    *fakeClock
	at   time.Time
	f    func()
	done bool
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) connectivity.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{c: c, at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return t
}

func (t *fakeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := !t.done
	t.done = true
	return was
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*fakeTimer
	for _, t := range c.timers {
		if !t.done && !t.at.After(c.now) {
			t.done = true
			due = append(due, t)
		}
	}
	c.mu.Unlock()
	for _, t := range due {
		t.f()
	}
}

type fakeGW struct {
	mu      sync.Mutex
	lan     bool
	port    int
	lanErr  error
	portErr error
	setLAN  int
	ports   []int
}

func (g *fakeGW) SetLAN(on bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if on && g.lanErr != nil {
		return g.lanErr
	}
	g.lan = on
	g.setLAN++
	return nil
}

func (g *fakeGW) SetPort(p int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.portErr != nil {
		return g.portErr
	}
	g.port = p
	g.ports = append(g.ports, p)
	return nil
}

func (g *fakeGW) Port() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.port
}

func (g *fakeGW) ActiveClients(time.Duration) int { return 3 }

func (g *fakeGW) on() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lan
}

type fakeAdv struct {
	mu     sync.Mutex
	st     bonjour.Status
	name   string
	port   int
	addrs  []bonjour.Addr
	starts int
}

func (a *fakeAdv) Start(name string, port int, addrs []bonjour.Addr) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.name, a.port, a.addrs = name, port, addrs
	a.starts++
	a.st = bonjour.Status{Name: bonjour.Host(name), Registered: true}
	return nil
}

func (a *fakeAdv) Update(addrs []bonjour.Addr) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.addrs = addrs
}

func (a *fakeAdv) Stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.name, a.port, a.st = "", 0, bonjour.Status{}
}

func (a *fakeAdv) Status() bonjour.Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st
}

func (a *fakeAdv) snapshot() (string, int, []bonjour.Addr, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.name, a.port, a.addrs, a.starts
}

type fakeMon struct {
	mu   sync.Mutex
	cur  connectivity.Status
	subs []func(prev, cur connectivity.Status)
	at   func(connectivity.Status) *time.Time
}

func (m *fakeMon) Subscribe(fn func(prev, cur connectivity.Status)) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subs = append(m.subs, fn)
	return func() {}
}

func (m *fakeMon) SetAutoShareAt(fn func(connectivity.Status) *time.Time) {
	m.mu.Lock()
	m.at = fn
	m.mu.Unlock()
}

func (m *fakeMon) Status() connectivity.Status {
	m.mu.Lock()
	st, fn := m.cur, m.at
	m.mu.Unlock()
	if fn != nil && st.State != "" {
		st.AutoShareAt = fn(st)
	}
	return st
}

func (m *fakeMon) push(state string, since time.Time, ifs []connectivity.Interface) {
	m.mu.Lock()
	prev := m.cur
	m.cur = connectivity.Status{State: state, Since: since, CheckedAt: since, Interfaces: ifs}
	cur, subs := m.cur, slices.Clone(m.subs)
	m.mu.Unlock()
	for _, fn := range subs {
		fn(prev, cur)
	}
}

type fakeNet struct {
	mu  sync.Mutex
	ifs []connectivity.Interface
}

func (n *fakeNet) Interfaces(context.Context) ([]connectivity.Interface, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ifs, nil
}

func (n *fakeNet) Router(context.Context) (netip.Addr, bool) {
	return netip.MustParseAddr("192.168.1.1"), true
}

func (n *fakeNet) Reachable(context.Context, netip.Addr) bool { return true }

type fakeKV struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (k *fakeKV) GetKV(_ context.Context, key string, v any) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	b, ok := k.m[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, v)
}

func (k *fakeKV) PutKV(_ context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.m[key] = b
	return nil
}

type fakeAlerts struct {
	mu     sync.Mutex
	active map[string]string
}

func (a *fakeAlerts) Raise(_ context.Context, code, _, _, msg string, _ model.Subject) *model.Alert {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.active[code] = msg
	return &model.Alert{}
}

func (a *fakeAlerts) Resolve(_ context.Context, code string, _ model.Subject) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.active, code)
}

func (a *fakeAlerts) get(code string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m, ok := a.active[code]
	return m, ok
}

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func iface(name, ip string, index int) connectivity.Interface {
	return connectivity.Interface{Name: name, Kind: connectivity.KindWiFi, IPv4: &ip, Index: index}
}

type rig struct {
	m      *Manager
	clock  *fakeClock
	gw     *fakeGW
	adv    *fakeAdv
	mon    *fakeMon
	net    *fakeNet
	kv     *fakeKV
	alerts *fakeAlerts
	bus    *events.Bus
	lanEvs <-chan events.Event
	mux    *http.ServeMux
	// addr and addrErr are what the Mac's current IPv4 address lookup returns.
	addr    string
	addrErr error
	// network and netErr are what the current network lookup returns.
	netMu   sync.Mutex
	network connectivity.Network
	netErr  error
}

var homeNet = connectivity.Network{ID: connectivity.NetworkID("aa:bb:cc:dd:ee:01", "192.168.1.0/24"), Interface: "en0",
	Subnet: "192.168.1.0/24", RouterIPv4: "192.168.1.1", RouterMAC: "aa:bb:cc:dd:ee:01"}

var awayNet = connectivity.Network{ID: connectivity.NetworkID("aa:bb:cc:dd:ee:02", "10.0.0.0/24"), Interface: "en0",
	Subnet: "10.0.0.0/24", RouterIPv4: "10.0.0.1", RouterMAC: "aa:bb:cc:dd:ee:02"}

// homeKV is a store in which homeNet is marked as home.
func homeKV() *fakeKV {
	b, _ := json.Marshal([]HomeNetwork{{ID: homeNet.ID, Subnet: homeNet.Subnet, RouterMAC: homeNet.RouterMAC, MarkedAt: t0}})
	return &fakeKV{m: map[string][]byte{homeKey: b}}
}

// outageKV is homeKV with share_mode outage, the mode most tests here exercise.
func outageKV() *fakeKV {
	kv := homeKV()
	kv.m[settingsKey] = []byte(`{"share_mode":"outage"}`)
	return kv
}

func (r *rig) setNetwork(n connectivity.Network, err error) {
	r.netMu.Lock()
	defer r.netMu.Unlock()
	r.network, r.netErr = n, err
}

func (r *rig) lookup(context.Context) (connectivity.Network, error) {
	r.netMu.Lock()
	defer r.netMu.Unlock()
	return r.network, r.netErr
}

// newRig starts a Manager on homeNet. A nil kv is outageKV.
func newRig(t *testing.T, kv *fakeKV) *rig {
	t.Helper()
	if kv == nil {
		kv = outageKV()
	}
	r := &rig{
		clock:   &fakeClock{now: t0},
		gw:      &fakeGW{port: 18080},
		adv:     &fakeAdv{},
		mon:     &fakeMon{},
		net:     &fakeNet{ifs: []connectivity.Interface{iface("en0", "192.168.1.20", 4)}},
		kv:      kv,
		alerts:  &fakeAlerts{active: map[string]string{}},
		bus:     events.NewBus(),
		mux:     http.NewServeMux(),
		addr:    "192.168.1.20",
		network: homeNet,
	}
	ch, _, _, cancel := r.bus.Subscribe([]string{events.LanState}, 0)
	t.Cleanup(cancel)
	r.lanEvs = ch
	r.m = New(Options{
		Config: &config.Config{GatewayPort: 18080, GatewayFallbackPort: 18081}, KV: r.kv, Bus: r.bus, Alerts: r.alerts,
		Gateway: r.gw, Bonjour: r.adv, Monitor: r.mon, Net: r.net, Clock: r.clock,
		Address: func(context.Context) (string, error) { return r.addr, r.addrErr },
		Network: r.lookup,
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := r.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.m.Stop)
	Handlers{M: r.m}.Mount(r.mux, "/v1")
	return r
}

func (r *rig) do(t *testing.T, method, path, body string) (*http.Response, []byte) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.mux.ServeHTTP(w, req)
	resp := w.Result()
	resp.Request = req
	b := apitest.Admin(t).Check(t, "/v1", resp)
	return resp, b
}

func (r *rig) drain() []State {
	var out []State
	for {
		select {
		case ev := <-r.lanEvs:
			out = append(out, ev.Data.(State))
		default:
			return out
		}
	}
}

func (r *rig) autoAt() *time.Time { return r.mon.Status().AutoShareAt }

func TestManualToggle(t *testing.T) {
	r := newRig(t, nil)
	if evs := r.drain(); len(evs) != 1 || evs[0].Sharing {
		t.Fatalf("start events: %+v", evs)
	}
	resp, body := r.do(t, "GET", "/v1/lan", "")
	var st State
	_ = json.Unmarshal(body, &st)
	if resp.StatusCode != 200 || st.Sharing || st.EnabledBy != nil || st.Port != 18080 || st.ActiveClients != 3 ||
		!slices.Equal(st.URLs, []string{"http://harbor.local:18080/", "http://192.168.1.20:18080/"}) ||
		st.Bonjour != (bonjour.Status{Name: "harbor.local"}) || len(st.Interfaces) != 1 {
		t.Fatalf("initial: %d %s", resp.StatusCode, body)
	}

	resp, body = r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":true}`)
	st = State{}
	_ = json.Unmarshal(body, &st)
	if resp.StatusCode != 200 || !st.Sharing || st.EnabledBy == nil || *st.EnabledBy != ByUser || st.EnabledAt == nil ||
		!st.Bonjour.Registered || !r.gw.on() {
		t.Fatalf("on: %d %s", resp.StatusCode, body)
	}
	name, port, addrs, _ := r.adv.snapshot()
	if name != "harbor" || port != 18080 || len(addrs) != 1 || addrs[0] != (bonjour.Addr{Index: 4, IP: netip.MustParseAddr("192.168.1.20")}) {
		t.Fatalf("bonjour: %s %d %v", name, port, addrs)
	}
	if evs := r.drain(); len(evs) != 1 || !evs[0].Sharing {
		t.Fatalf("on events: %+v", evs)
	}
	if !strings.Contains(string(r.kv.m[sharingKey]), `"on":true`) {
		t.Fatalf("not persisted: %s", r.kv.m[sharingKey])
	}
	if _, body := r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":true}`); !strings.Contains(string(body), `"enabled_by":"user"`) {
		t.Fatalf("repeat on: %s", body)
	}

	resp, body = r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":false}`)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"sharing":false,"enabled_by":null,"enabled_at":null`) || r.gw.on() {
		t.Fatalf("off: %d %s", resp.StatusCode, body)
	}
	if name, _, _, _ := r.adv.snapshot(); name != "" {
		t.Fatal("bonjour still registered")
	}

	for _, b := range []string{``, `{}`, `{"enabled":null}`, `{"enabled":"yes"}`, `{"enabled":true,"x":1}`} {
		if resp, body := r.do(t, "PUT", "/v1/lan/sharing", b); resp.StatusCode != 422 {
			t.Errorf("PUT %q: %d %s", b, resp.StatusCode, body)
		}
	}
	r.gw.lanErr = errors.New("port in use")
	if resp, body := r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":true}`); resp.StatusCode != 500 || !strings.Contains(string(body), "port in use") || r.m.Sharing() {
		t.Errorf("bind failure: %d %s", resp.StatusCode, body)
	}
}

func TestAutoEnable(t *testing.T) {
	r := newRig(t, nil)
	ifs := r.net.ifs
	r.mon.push(connectivity.Online, t0, ifs)
	if r.autoAt() != nil {
		t.Fatal("auto_share_at while online")
	}
	r.clock.Advance(time.Minute)
	since := r.clock.Now()
	r.mon.push(connectivity.Offline, since, ifs)
	if at := r.autoAt(); at == nil || !at.Equal(since.Add(5*time.Minute)) {
		t.Fatalf("auto_share_at = %v", at)
	}
	r.clock.Advance(4*time.Minute + 59*time.Second)
	r.mon.push(connectivity.Offline, since, ifs)
	if r.m.Sharing() {
		t.Fatal("shared too early")
	}
	r.drain()
	r.clock.Advance(time.Second)
	if !r.m.Sharing() || !r.gw.on() {
		t.Fatal("not shared after 5 minutes offline")
	}
	st := r.m.State(context.Background())
	if *st.EnabledBy != ByAuto || !st.EnabledAt.Equal(since.Add(5*time.Minute)) {
		t.Fatalf("state: %+v", st)
	}
	if msg, ok := r.alerts.get(alerts.SharingAutoEnabled); !ok || !strings.Contains(msg, "5 minutes") || !strings.Contains(msg, "http://harbor.local:18080/") {
		t.Fatalf("alert: %q %v", msg, ok)
	}
	if evs := r.drain(); len(evs) != 1 || !evs[0].Sharing {
		t.Fatalf("events: %+v", evs)
	}
	if err := apitest.Admin(t).ValidateValue("LanState", st); err != nil {
		t.Fatal(err)
	}
	if r.autoAt() != nil {
		t.Fatal("auto_share_at while sharing")
	}

	r.mon.push(connectivity.Online, r.clock.Now(), ifs)
	if !r.m.Sharing() {
		t.Fatal("auto_disable is off, sharing should stay on")
	}
}

func TestAutoEnableImmediateAndStates(t *testing.T) {
	r := newRig(t, nil)
	ifs := r.net.ifs
	for _, state := range []string{connectivity.NoNetwork, connectivity.Captive, connectivity.Degraded} {
		r.mon.push(state, t0, ifs)
		if at := r.autoAt(); at != nil {
			t.Errorf("%s: auto_share_at %v", state, at)
		}
		r.clock.Advance(time.Hour)
		r.mon.push(state, t0, ifs)
		if r.m.Sharing() {
			t.Fatalf("%s turned sharing on", state)
		}
	}
	r.mon.push(connectivity.Offline, r.clock.Now().Add(-10*time.Minute), ifs)
	if !r.m.Sharing() {
		t.Fatal("offline for longer than offline_minutes should share at once")
	}
}

func TestAutoDisableAndUserOverride(t *testing.T) {
	r := newRig(t, nil)
	ifs := r.net.ifs
	if resp, body := r.do(t, "PATCH", "/v1/lan/settings", `{"auto_disable":true,"offline_minutes":2}`); resp.StatusCode != 200 ||
		!strings.Contains(string(body), `"auto_disable":true`) {
		t.Fatalf("patch: %d %s", resp.StatusCode, body)
	}
	r.mon.push(connectivity.Offline, t0, ifs)
	r.clock.Advance(2 * time.Minute)
	if !r.m.Sharing() {
		t.Fatal("not auto-enabled")
	}
	r.mon.push(connectivity.Online, r.clock.Now(), ifs)
	if r.m.Sharing() || r.gw.on() {
		t.Fatal("not auto-disabled")
	}
	if _, ok := r.alerts.get(alerts.SharingAutoEnabled); ok {
		t.Fatal("alert still open")
	}

	since := r.clock.Now()
	r.mon.push(connectivity.Offline, since, ifs)
	r.clock.Advance(2 * time.Minute)
	if !r.m.Sharing() {
		t.Fatal("not auto-enabled the second time")
	}
	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":true}`)
	if st := r.m.State(context.Background()); *st.EnabledBy != ByUser {
		t.Fatalf("user didn't take over: %v", *st.EnabledBy)
	}
	if _, ok := r.alerts.get(alerts.SharingAutoEnabled); ok {
		t.Fatal("alert still open after the user took over")
	}
	r.mon.push(connectivity.Online, r.clock.Now(), ifs)
	if !r.m.Sharing() {
		t.Fatal("user-enabled sharing was auto-disabled")
	}
}

func TestUserOffSuppressesAutoEnable(t *testing.T) {
	r := newRig(t, nil)
	ifs := r.net.ifs
	r.mon.push(connectivity.Offline, t0, ifs)
	r.clock.Advance(5 * time.Minute)
	if !r.m.Sharing() {
		t.Fatal("not auto-enabled")
	}
	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":false}`)
	if r.autoAt() != nil {
		t.Fatal("auto_share_at after the user turned sharing off")
	}
	r.clock.Advance(time.Hour)
	r.mon.push(connectivity.Offline, t0, ifs)
	if r.m.Sharing() {
		t.Fatal("re-enabled in the same outage")
	}
	r.mon.push(connectivity.Online, r.clock.Now(), ifs)
	since := r.clock.Now().Add(time.Minute)
	r.clock.Advance(time.Minute)
	r.mon.push(connectivity.Offline, since, ifs)
	if at := r.autoAt(); at == nil || !at.Equal(since.Add(5*time.Minute)) {
		t.Fatalf("new outage auto_share_at = %v", at)
	}
	r.clock.Advance(5 * time.Minute)
	if !r.m.Sharing() {
		t.Fatal("not auto-enabled in a new outage")
	}
}

func TestAutoShareOnlyOnHomeNetworks(t *testing.T) {
	r := newRig(t, &fakeKV{m: map[string][]byte{}})
	ifs := r.net.ifs
	st := r.m.State(context.Background())
	if st.Network == nil || st.Network.ID != homeNet.ID || st.Network.Home {
		t.Fatalf("network before marking: %+v", st.Network)
	}
	r.mon.push(connectivity.Offline, t0, ifs)
	if r.autoAt() != nil {
		t.Fatal("auto_share_at on a network not marked as home")
	}
	r.clock.Advance(time.Hour)
	if r.m.Sharing() {
		t.Fatal("shared automatically on a network not marked as home")
	}

	resp, body := r.do(t, "PUT", "/v1/lan/network/home", `{"home":true}`)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"home":true`) {
		t.Fatalf("mark: %d %s", resp.StatusCode, body)
	}
	if !r.m.Sharing() || !r.m.OnHomeNetwork() {
		t.Fatal("marking home after an hour offline didn't share")
	}
	if !strings.Contains(string(r.kv.m[homeKey]), homeNet.ID) {
		t.Fatalf("home networks not saved: %s", r.kv.m[homeKey])
	}

	r.setNetwork(awayNet, nil)
	r.mon.push(connectivity.Offline, t0, ifs)
	if r.m.Sharing() {
		t.Fatal("automatic sharing stayed on after leaving the home network")
	}
	if r.autoAt() != nil {
		t.Fatal("auto_share_at away from home")
	}
	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":true}`)
	if !r.m.Sharing() {
		t.Fatal("manual sharing refused away from home")
	}
	r.setNetwork(homeNet, nil)
	r.mon.push(connectivity.Offline, t0, ifs)
	if !r.m.Sharing() {
		t.Fatal("manual sharing turned off on a network change")
	}

	if resp, body := r.do(t, "PUT", "/v1/lan/network/home", `{"home":false}`); resp.StatusCode != 200 ||
		!strings.Contains(string(body), `"home":false`) || r.m.OnHomeNetwork() {
		t.Fatalf("unmark: %d %s", resp.StatusCode, body)
	}
	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":false}`)
	r.mon.push(connectivity.Offline, r.clock.Now(), ifs)
	if r.autoAt() != nil {
		t.Fatal("auto_share_at after unmarking")
	}
}

func TestShareModeHome(t *testing.T) {
	kv := homeKV()
	r := newRig(t, kv)
	ifs := r.net.ifs
	st := r.m.State(context.Background())
	if !st.Sharing || *st.EnabledBy != ByAuto || !r.gw.on() {
		t.Fatalf("home mode didn't share on a home network at start: %+v", st)
	}
	if _, ok := r.alerts.get(alerts.SharingAutoEnabled); ok {
		t.Fatal("home mode raised the outage alert")
	}
	for _, state := range []string{connectivity.Online, connectivity.Offline, connectivity.Online} {
		r.clock.Advance(time.Hour)
		r.mon.push(state, r.clock.Now(), ifs)
		if !r.m.Sharing() {
			t.Fatalf("home mode stopped sharing when %s", state)
		}
	}

	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":false}`)
	r.mon.push(connectivity.Offline, r.clock.Now(), ifs)
	if r.m.Sharing() || r.autoAt() != nil {
		t.Fatal("turned back on after the user turned it off")
	}
	r.m.Stop()
	r = newRig(t, kv)
	if r.m.Sharing() {
		t.Fatal("the user's off didn't survive a restart")
	}

	r.setNetwork(awayNet, nil)
	r.mon.push(connectivity.Online, r.clock.Now(), ifs)
	if r.m.Sharing() {
		t.Fatal("shared on a network not marked as home")
	}
	r.setNetwork(homeNet, nil)
	r.mon.push(connectivity.Online, r.clock.Now(), ifs)
	if !r.m.Sharing() {
		t.Fatal("not shared on coming back to the home network")
	}

	r.do(t, "PUT", "/v1/lan/network/home", `{"home":false}`)
	if r.m.Sharing() {
		t.Fatal("automatic sharing stayed on after unmarking the network")
	}
	r.do(t, "PUT", "/v1/lan/network/home", `{"home":true}`)
	if !r.m.Sharing() {
		t.Fatal("marking home didn't share at once")
	}

	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":false}`)
	r.do(t, "PATCH", "/v1/lan/settings", `{"share_mode":"outage"}`)
	r.do(t, "PATCH", "/v1/lan/settings", `{"share_mode":"home"}`)
	if !r.m.Sharing() {
		t.Fatal("changing the mode didn't release the user's off")
	}
}

func TestShareModeOff(t *testing.T) {
	r := newRig(t, homeKV())
	if !r.m.Sharing() {
		t.Fatal("not shared in home mode")
	}
	if resp, body := r.do(t, "PATCH", "/v1/lan/settings", `{"share_mode":"off"}`); resp.StatusCode != 200 ||
		!strings.Contains(string(body), `"share_mode":"off"`) || r.m.Sharing() || r.gw.on() {
		t.Fatalf("off didn't stop automatic sharing: %d %s", resp.StatusCode, body)
	}
	r.mon.push(connectivity.Offline, t0, r.net.ifs)
	r.clock.Advance(time.Hour)
	if r.m.Sharing() || r.autoAt() != nil {
		t.Fatal("shared by itself in off mode")
	}
	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":true}`)
	r.do(t, "PATCH", "/v1/lan/settings", `{"share_mode":"home"}`)
	r.do(t, "PATCH", "/v1/lan/settings", `{"share_mode":"off"}`)
	if !r.m.Sharing() {
		t.Fatal("off mode stopped sharing the user turned on")
	}
}

func TestShareModeMigration(t *testing.T) {
	for saved, want := range map[string]string{
		`{"auto_enable":true,"offline_minutes":9}`:    ModeHome,
		`{"auto_enable":false}`:                       ModeOff,
		`{"offline_minutes":9}`:                       ModeHome,
		`{"share_mode":"outage","auto_enable":false}`: ModeOutage,
	} {
		kv := &fakeKV{m: map[string][]byte{settingsKey: []byte(saved)}}
		r := newRig(t, kv)
		if s := r.m.Settings(); s.ShareMode != want {
			t.Errorf("%s: share_mode %q, want %q", saved, s.ShareMode, want)
		}
		_, body := r.do(t, "GET", "/v1/lan/settings", "")
		if strings.Contains(string(body), "auto_enable") {
			t.Errorf("%s: auto_enable still reported: %s", saved, body)
		}
	}
}

func TestHomeNetworkErrors(t *testing.T) {
	r := newRig(t, nil)
	for _, body := range []string{`{}`, `{"home":"yes"}`, `not json`} {
		if resp, out := r.do(t, "PUT", "/v1/lan/network/home", body); resp.StatusCode != 422 && resp.StatusCode != 400 {
			t.Fatalf("%s: %d %s", body, resp.StatusCode, out)
		}
	}

	part := homeNet
	part.ID, part.RouterMAC = "", ""
	r.setNetwork(part, connectivity.ErrRouterMACUnknown)
	r.mon.push(connectivity.Online, t0, r.net.ifs)
	if st := r.m.State(context.Background()); st.Network == nil || st.Network.ID != homeNet.ID || !st.Network.Home {
		t.Fatalf("cached network not kept: %+v", st.Network)
	}

	part.Subnet = "192.168.2.0/24"
	r.setNetwork(part, connectivity.ErrRouterMACUnknown)
	r.mon.push(connectivity.Offline, t0, r.net.ifs)
	st := r.m.State(context.Background())
	if st.Network != nil || r.autoAt() != nil {
		t.Fatalf("unknown network: %+v auto %v", st.Network, r.autoAt())
	}
	if err := apitest.Admin(t).ValidateValue("LanState", st); err != nil {
		t.Fatal(err)
	}
	resp, body := r.do(t, "PUT", "/v1/lan/network/home", `{"home":true}`)
	if resp.StatusCode != 409 || !strings.Contains(string(body), "network_unknown") {
		t.Fatalf("unknown: %d %s", resp.StatusCode, body)
	}

	r.setNetwork(connectivity.Network{}, connectivity.ErrNoRouter)
	if resp, body := r.do(t, "PUT", "/v1/lan/network/home", `{"home":true}`); resp.StatusCode != 409 {
		t.Fatalf("no router: %d %s", resp.StatusCode, body)
	}
}

func TestSettingsChangesReschedule(t *testing.T) {
	r := newRig(t, nil)
	ifs := r.net.ifs
	r.mon.push(connectivity.Offline, t0, ifs)
	r.do(t, "PATCH", "/v1/lan/settings", `{"share_mode":"off"}`)
	if r.autoAt() != nil {
		t.Fatal("auto_share_at with share_mode off")
	}
	r.clock.Advance(10 * time.Minute)
	if r.m.Sharing() {
		t.Fatal("shared with share_mode off")
	}
	r.do(t, "PATCH", "/v1/lan/settings", `{"share_mode":"outage","offline_minutes":30}`)
	if at := r.autoAt(); at == nil || !at.Equal(t0.Add(30*time.Minute)) {
		t.Fatalf("auto_share_at = %v", at)
	}
	r.do(t, "PATCH", "/v1/lan/settings", `{"offline_minutes":10}`)
	if !r.m.Sharing() {
		t.Fatal("lowering offline_minutes below the outage length should share at once")
	}
}

func TestSettingsPatch(t *testing.T) {
	r := newRig(t, &fakeKV{m: map[string][]byte{}})
	resp, body := r.do(t, "GET", "/v1/lan/settings", "")
	if resp.StatusCode != 200 || string(body) != `{"share_mode":"home","offline_minutes":5,"auto_disable":false,"port":18080,"bonjour_name":"harbor","fixed_address_confirmed":false,"fixed_address_ipv4":null}`+"\n" {
		t.Fatalf("defaults: %s", body)
	}
	if resp, body := r.do(t, "PATCH", "/v1/lan/settings", `{}`); resp.StatusCode != 200 || !strings.Contains(string(body), `"offline_minutes":5`) {
		t.Fatalf("empty patch: %d %s", resp.StatusCode, body)
	}
	for _, b := range []string{
		``, `null`, `[]`, `{"share_mode":null}`, `{"share_mode":"always"}`, `{"share_mode":true}`, `{"auto_enable":true}`,
		`{"offline_minutes":0}`, `{"offline_minutes":121}`,
		`{"offline_minutes":1.5}`, `{"port":0}`, `{"port":65536}`, `{"bonjour_name":"Snug Harbor"}`, `{"bonjour_name":"-x"}`,
		`{"bonjour_name":"x-"}`, `{"bonjour_name":"` + strings.Repeat("a", 64) + `"}`, `{"bonjour_name":null}`, `{"extra":1}`,
		`{"fixed_address_confirmed":null}`, `{"fixed_address_confirmed":"yes"}`, `{"fixed_address_ipv4":"192.168.1.20"}`,
	} {
		if resp, body := r.do(t, "PATCH", "/v1/lan/settings", b); resp.StatusCode != 422 {
			t.Errorf("PATCH %s: %d %s", b, resp.StatusCode, body)
		}
	}
	if s := r.m.Settings(); s != DefaultSettings(&config.Config{GatewayPort: 18080}) {
		t.Fatalf("invalid patches changed settings: %+v", s)
	}

	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":true}`)
	_, _, _, starts := r.adv.snapshot()
	if resp, body := r.do(t, "PATCH", "/v1/lan/settings", `{"port":18090,"bonjour_name":"kitchen"}`); resp.StatusCode != 200 {
		t.Fatalf("patch: %d %s", resp.StatusCode, body)
	}
	name, port, _, starts2 := r.adv.snapshot()
	if r.gw.Port() != 18090 || name != "kitchen" || port != 18090 || starts2 != starts+1 {
		t.Fatalf("after patch: gw %d bonjour %s:%d starts %d", r.gw.Port(), name, port, starts2)
	}
	st := r.m.State(context.Background())
	if st.URLs[0] != "http://kitchen.local:18090/" {
		t.Fatalf("urls: %v", st.URLs)
	}
	if !strings.Contains(string(r.kv.m[settingsKey]), `"bonjour_name":"kitchen"`) {
		t.Fatalf("not persisted: %s", r.kv.m[settingsKey])
	}
	r.do(t, "PATCH", "/v1/lan/settings", `{"offline_minutes":7}`)
	if _, _, _, n := r.adv.snapshot(); n != starts2 {
		t.Fatal("bonjour re-registered for an unrelated setting")
	}

	r.gw.portErr = errors.New("address already in use")
	if resp, body := r.do(t, "PATCH", "/v1/lan/settings", `{"port":18100}`); resp.StatusCode != 422 || !strings.Contains(string(body), "/port") {
		t.Fatalf("bind failure: %d %s", resp.StatusCode, body)
	}
	if r.m.Settings().Port != 18090 {
		t.Fatal("port changed after a bind failure")
	}
}

func TestFixedAddressConfirmation(t *testing.T) {
	kv := &fakeKV{m: map[string][]byte{}}
	r := newRig(t, kv)
	resp, body := r.do(t, "PATCH", "/v1/lan/settings", `{"fixed_address_confirmed":true}`)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"fixed_address_confirmed":true,"fixed_address_ipv4":"192.168.1.20"`) {
		t.Fatalf("confirm: %d %s", resp.StatusCode, body)
	}
	r.m.Stop()
	r = newRig(t, kv)
	if a := r.m.ConfirmedAddress(); a != "192.168.1.20" {
		t.Fatalf("not restored: %q", a)
	}

	r.addr = "192.168.1.30"
	if resp, body := r.do(t, "PATCH", "/v1/lan/settings", `{"fixed_address_confirmed":true}`); resp.StatusCode != 200 ||
		!strings.Contains(string(body), `"fixed_address_ipv4":"192.168.1.30"`) {
		t.Fatalf("reconfirm: %d %s", resp.StatusCode, body)
	}
	r.addrErr = errors.New("no default route")
	if resp, body := r.do(t, "PATCH", "/v1/lan/settings", `{"fixed_address_confirmed":true}`); resp.StatusCode != 422 ||
		!strings.Contains(string(body), "/fixed_address_confirmed") {
		t.Fatalf("no address: %d %s", resp.StatusCode, body)
	}
	if s := r.m.Settings(); *s.FixedAddressIPv4 != "192.168.1.30" {
		t.Fatalf("failed confirmation changed settings: %+v", s)
	}
	if resp, body := r.do(t, "PATCH", "/v1/lan/settings", `{"fixed_address_confirmed":false}`); resp.StatusCode != 200 ||
		!strings.Contains(string(body), `"fixed_address_confirmed":false,"fixed_address_ipv4":null`) || r.m.ConfirmedAddress() != "" {
		t.Fatalf("clear: %d %s", resp.StatusCode, body)
	}
}

func TestRestoreAfterRestart(t *testing.T) {
	kv := &fakeKV{m: map[string][]byte{}}
	r := newRig(t, kv)
	r.do(t, "PATCH", "/v1/lan/settings", `{"port":18095,"bonjour_name":"cabin","offline_minutes":9}`)
	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":true}`)
	enabledAt := r.m.State(context.Background()).EnabledAt
	r.m.Stop()

	r2 := newRig(t, kv)
	st := r2.m.State(context.Background())
	if !st.Sharing || *st.EnabledBy != ByUser || !st.EnabledAt.Equal(*enabledAt) || !r2.gw.on() || r2.gw.Port() != 18095 {
		t.Fatalf("restored state: %+v gw %v:%d", st, r2.gw.on(), r2.gw.Port())
	}
	if name, port, _, _ := r2.adv.snapshot(); name != "cabin" || port != 18095 {
		t.Fatalf("bonjour: %s:%d", name, port)
	}
	if s := r2.m.Settings(); s.OfflineMinutes != 9 {
		t.Fatalf("settings: %+v", s)
	}

	kv.m[settingsKey] = []byte(`{"port":0}`)
	kv.m[sharingKey] = []byte(`{"on":true,"enabled_by":"user"}`)
	r3 := newRig(t, kv)
	if s := r3.m.Settings(); s.Port != 18080 {
		t.Fatalf("invalid saved settings used: %+v", s)
	}
}

func TestRestoreFailure(t *testing.T) {
	kv := &fakeKV{m: map[string][]byte{sharingKey: []byte(`{"on":true,"enabled_by":"auto"}`)}}
	r := &rig{}
	gw := &fakeGW{port: 18080, lanErr: errors.New("in use")}
	r.m = New(Options{KV: kv, Gateway: gw, Bonjour: &fakeAdv{}, Net: &fakeNet{}, Network: r.lookup,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := r.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer r.m.Stop()
	if r.m.Sharing() || !strings.Contains(string(kv.m[sharingKey]), `"on":false`) {
		t.Fatalf("sharing after a failed restore: %v %s", r.m.Sharing(), kv.m[sharingKey])
	}
}

func TestInterfaceChanges(t *testing.T) {
	r := newRig(t, nil)
	r.mon.push(connectivity.Online, t0, r.net.ifs)
	r.do(t, "PUT", "/v1/lan/sharing", `{"enabled":true}`)
	r.drain()
	r.mon.push(connectivity.Online, t0, r.net.ifs)
	if evs := r.drain(); len(evs) != 0 {
		t.Fatalf("events without a change: %d", len(evs))
	}
	v6 := iface("en1", "10.0.0.5", 7)
	v6.IPv6 = []string{"2001:db8::5"}
	r.net.ifs = []connectivity.Interface{v6}
	r.mon.push(connectivity.Online, t0, r.net.ifs)
	_, _, addrs, _ := r.adv.snapshot()
	want := []bonjour.Addr{{Index: 7, IP: netip.MustParseAddr("10.0.0.5")}, {Index: 7, IP: netip.MustParseAddr("2001:db8::5")}}
	if !slices.Equal(addrs, want) {
		t.Fatalf("bonjour addrs: %v", addrs)
	}
	evs := r.drain()
	if len(evs) != 1 || !slices.Equal(evs[0].URLs, []string{"http://harbor.local:18080/", "http://10.0.0.5:18080/"}) {
		t.Fatalf("events: %+v", evs)
	}
	if err := apitest.Admin(t).ValidateValue("LanState", evs[0]); err != nil {
		t.Fatal(err)
	}

	r.adv.mu.Lock()
	r.adv.st = bonjour.Status{Name: "harbor-2.local", Registered: true, Conflict: true}
	r.adv.mu.Unlock()
	if st := r.m.State(context.Background()); st.URLs[0] != "http://harbor-2.local:18080/" {
		t.Fatalf("urls after a conflict: %v", st.URLs)
	}
}

func TestPort80URLs(t *testing.T) {
	r := newRig(t, nil)
	r.gw.port = 80
	if st := r.m.State(context.Background()); !slices.Equal(st.URLs, []string{"http://harbor.local/", "http://192.168.1.20/"}) {
		t.Fatalf("urls: %v", st.URLs)
	}
}

func TestWithRealMonitor(t *testing.T) {
	clock := &fakeClock{now: t0}
	bus := events.NewBus()
	ch, _, _, cancel := bus.Subscribe([]string{events.Connectivity}, 0)
	defer cancel()
	nt := &fakeNet{ifs: []connectivity.Interface{iface("en0", "192.168.1.20", 4)}}
	mon := connectivity.New(connectivity.Options{Net: nt, ForceOffline: true, Clock: clock, Bus: bus,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	gw := &fakeGW{port: 18080}
	m := New(Options{KV: outageKV(), Gateway: gw, Bonjour: &fakeAdv{}, Monitor: mon, Net: nt, Clock: clock, Bus: bus,
		Network: func(context.Context) (connectivity.Network, error) { return homeNet, nil },
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	st := mon.Check(context.Background())
	if st.State != connectivity.Offline || st.AutoShareAt == nil || !st.AutoShareAt.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("status: %+v", st)
	}
	ev := <-ch
	if got := ev.Data.(connectivity.Status).AutoShareAt; got == nil || !got.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("event auto_share_at: %v", got)
	}
	clock.Advance(5 * time.Minute)
	if !m.Sharing() || !gw.on() {
		t.Fatal("not shared")
	}
	if st := mon.Check(context.Background()); st.AutoShareAt != nil {
		t.Fatalf("auto_share_at while sharing: %v", st.AutoShareAt)
	}
}
