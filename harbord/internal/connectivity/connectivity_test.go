package connectivity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) AfterFunc(time.Duration, func()) Timer { panic("not used") }

type fakeNet struct {
	mu        sync.Mutex
	ifs       []Interface
	router    netip.Addr
	reachable bool
}

func (n *fakeNet) set(ifs []Interface, router string, reachable bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.ifs = ifs
	n.router = netip.Addr{}
	if router != "" {
		n.router = netip.MustParseAddr(router)
	}
	n.reachable = reachable
}

func (n *fakeNet) Interfaces(context.Context) ([]Interface, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ifs, nil
}

func (n *fakeNet) Router(context.Context) (netip.Addr, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.router, n.router.IsValid()
}

func (n *fakeNet) Reachable(context.Context, netip.Addr) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.reachable
}

type fakeResolver struct{ ok atomic.Bool }

func (r *fakeResolver) LookupHost(ctx context.Context, host string) ([]string, error) {
	if r.ok.Load() {
		return []string{"192.0.2.1"}, nil
	}
	return nil, errors.New("no such host")
}

type fakeAlerts struct {
	mu     sync.Mutex
	active map[string]bool
	raised []string
}

func (a *fakeAlerts) Raise(_ context.Context, code, _, _, _ string, _ model.Subject) *model.Alert {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.active[code] = true
	a.raised = append(a.raised, code)
	return &model.Alert{}
}

func (a *fakeAlerts) Resolve(_ context.Context, code string, _ model.Subject) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.active, code)
}

func (a *fakeAlerts) isActive(code string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.active[code]
}

// internet fakes the three probe endpoints. mode is "up", "down", "captive" or "one".
type internet struct {
	mode atomic.Value
	srv  *httptest.Server
}

func newInternet(t *testing.T) *internet {
	in := &internet{}
	in.mode.Store("up")
	in.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := in.mode.Load().(string)
		switch {
		case mode == "down":
			hj, _ := w.(http.Hijacker)
			c, _, _ := hj.Hijack()
			c.Close()
		case mode == "captive":
			http.Redirect(w, r, "http://portal.example/login", http.StatusFound)
		case r.URL.Path == "/hotspot-detect.html":
			io.WriteString(w, "<HTML><HEAD><TITLE>Success</TITLE></HEAD><BODY>Success</BODY></HTML>")
		case r.URL.Path == "/generate_204":
			if mode == "one" {
				http.Error(w, "nope", http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/cdn-cgi/trace":
			if mode == "one" {
				http.Error(w, "nope", http.StatusBadGateway)
				return
			}
			io.WriteString(w, "fl=1\nh=1.1.1.1\nip=192.0.2.9\n")
		}
	}))
	t.Cleanup(in.srv.Close)
	return in
}

func (in *internet) probes() []Probe {
	ps := DefaultProbes()
	paths := []string{"/hotspot-detect.html", "/generate_204", "/cdn-cgi/trace"}
	for i := range ps {
		ps[i].URL = in.srv.URL + paths[i]
	}
	return ps
}

var en0 = []Interface{{Name: "en0", Kind: KindWiFi, IPv4: ptr("192.168.1.20"), Router: ptr("192.168.1.1")}}

type rig struct {
	m     *Monitor
	in    *internet
	net   *fakeNet
	clock *fakeClock
	al    *fakeAlerts
	res   *fakeResolver
	bus   *events.Bus
}

func newRig(t *testing.T) *rig {
	r := &rig{in: newInternet(t), net: &fakeNet{}, clock: &fakeClock{now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)},
		al: &fakeAlerts{active: map[string]bool{}}, res: &fakeResolver{}, bus: events.NewBus()}
	r.net.set(en0, "192.168.1.1", true)
	r.res.ok.Store(true)
	r.m = New(Options{Probes: r.in.probes(), DNSNames: []string{"example.com"}, Resolver: r.res, Net: r.net,
		Clock: r.clock, Bus: r.bus, Alerts: r.al, Log: slog.New(slog.DiscardHandler), ProbeTimeout: 2 * time.Second})
	return r
}

func TestStates(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	st := r.m.Check(ctx)
	if st.State != Online || !st.DNSOK || !st.Router.Reachable || *st.Router.Address != "192.168.1.1" {
		t.Fatalf("up: %+v", st)
	}
	for _, p := range st.Probes {
		if !p.OK || p.StatusCode == nil || p.LatencyMS == nil || p.Error != nil {
			t.Errorf("probe %+v", p)
		}
	}
	if r.al.isActive(alerts.InternetRestored) || r.al.isActive(alerts.InternetLost) {
		t.Error("no alert expected on an online start")
	}

	r.in.mode.Store("one")
	if st := r.m.Check(ctx); st.State != Degraded {
		t.Errorf("one probe: %s", st.State)
	}

	r.in.mode.Store("captive")
	st = r.m.Check(ctx)
	if st.State != Captive || st.Probes[0].OK || st.Probes[0].Error == nil {
		t.Errorf("captive: %+v", st)
	}

	r.in.mode.Store("down")
	r.res.ok.Store(false)
	st = r.m.Check(ctx)
	if st.State != Offline || st.DNSOK {
		t.Errorf("down: %+v", st)
	}

	r.net.set(nil, "", false)
	st = r.m.Check(ctx)
	if st.State != NoNetwork || st.Router.Address != nil || st.Router.Reachable {
		t.Errorf("no network: %+v", st)
	}
}

func TestSinceAndAlerts(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	t0 := r.clock.Now()

	st := r.m.Check(ctx)
	if !st.Since.Equal(t0) || !st.CheckedAt.Equal(t0) {
		t.Fatalf("since %v checked %v", st.Since, st.CheckedAt)
	}
	r.clock.Advance(time.Minute)
	st = r.m.Check(ctx)
	if !st.Since.Equal(t0) || !st.CheckedAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("same state keeps since: %v %v", st.Since, st.CheckedAt)
	}

	r.in.mode.Store("down")
	r.clock.Advance(time.Minute)
	st = r.m.Check(ctx)
	if !st.Since.Equal(t0.Add(2 * time.Minute)) {
		t.Errorf("state change resets since: %v", st.Since)
	}
	if !r.al.isActive(alerts.InternetLost) {
		t.Error("internet_lost not raised")
	}
	r.clock.Advance(time.Minute)
	r.m.Check(ctx)
	if n := count(r.al.raised, alerts.InternetLost); n != 1 {
		t.Errorf("internet_lost raised %d times", n)
	}

	r.in.mode.Store("up")
	r.m.Check(ctx)
	if r.al.isActive(alerts.InternetLost) || !r.al.isActive(alerts.InternetRestored) {
		t.Errorf("after recovery: %v", r.al.active)
	}
	r.in.mode.Store("down")
	r.m.Check(ctx)
	if !r.al.isActive(alerts.InternetLost) || r.al.isActive(alerts.InternetRestored) {
		t.Errorf("after second loss: %v", r.al.active)
	}
}

func TestStartOffline(t *testing.T) {
	r := newRig(t)
	r.in.mode.Store("down")
	r.m.Check(context.Background())
	if !r.al.isActive(alerts.InternetLost) {
		t.Error("internet_lost should be raised when the daemon starts offline")
	}
}

func TestForceOffline(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	n := &fakeNet{}
	n.set(en0, "192.168.1.1", true)
	res := &fakeResolver{}
	res.ok.Store(true)
	m := New(Options{Probes: ProbesFromURLs([]string{srv.URL}), Net: n, Resolver: res, ForceOffline: true,
		Log: slog.New(slog.DiscardHandler)})
	st := m.Check(context.Background())
	if st.State != Offline || hits.Load() != 0 || st.DNSOK || st.Probes[0].Error == nil {
		t.Errorf("forced offline: %+v hits=%d", st, hits.Load())
	}
}

func TestProbesFromURLs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}
	}))
	defer srv.Close()
	n := &fakeNet{}
	n.set(en0, "", false)
	m := New(Options{Probes: ProbesFromURLs([]string{srv.URL + "/ok"}), Net: n, Resolver: &fakeResolver{},
		Log: slog.New(slog.DiscardHandler)})
	if st := m.Check(context.Background()); st.State != Online || st.Probes[0].ID != "127.0.0.1" {
		t.Errorf("single custom probe: %+v", st)
	}
	m = New(Options{Probes: ProbesFromURLs([]string{srv.URL + "/redirect", srv.URL + "/ok"}), Net: n,
		Resolver: &fakeResolver{}, Log: slog.New(slog.DiscardHandler)})
	if st := m.Check(context.Background()); st.State != Captive {
		t.Errorf("redirecting custom probe: %s", st.State)
	}
}

func TestSubscribeAndEvents(t *testing.T) {
	r := newRig(t)
	ch, _, _, cancelEv := r.bus.Subscribe([]string{events.Connectivity}, 0)
	defer cancelEv()
	var got []string
	cancel := r.m.Subscribe(func(prev, cur Status) { got = append(got, prev.State+">"+cur.State) })
	ctx := context.Background()
	r.m.Check(ctx)
	r.in.mode.Store("down")
	r.m.Check(ctx)
	cancel()
	r.m.Check(ctx)
	if len(got) != 2 || got[0] != ">online" || got[1] != "online>offline" {
		t.Errorf("subscriber saw %v", got)
	}
	for range 3 {
		select {
		case ev := <-ch:
			if _, ok := ev.Data.(Status); !ok {
				t.Errorf("event data %T", ev.Data)
			}
		case <-time.After(time.Second):
			t.Fatal("missing connectivity event")
		}
	}
}

func TestAutoShareAt(t *testing.T) {
	r := newRig(t)
	at := r.clock.Now().Add(5 * time.Minute)
	r.m.SetAutoShareAt(func(st Status) *time.Time {
		if st.State == Offline {
			return &at
		}
		return nil
	})
	if st := r.m.Check(context.Background()); st.AutoShareAt != nil {
		t.Error("online has no auto_share_at")
	}
	r.in.mode.Store("down")
	if st := r.m.Check(context.Background()); st.AutoShareAt == nil || !st.AutoShareAt.Equal(at) {
		t.Errorf("auto_share_at %v", st.AutoShareAt)
	}
}

func TestRunKick(t *testing.T) {
	r := newRig(t)
	r.m.o.Interval = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checks := make(chan string, 10)
	r.m.Subscribe(func(_, cur Status) { checks <- cur.State })
	go r.m.Run(ctx)
	wait := func() string {
		select {
		case s := <-checks:
			return s
		case <-time.After(5 * time.Second):
			t.Fatal("no check")
		}
		return ""
	}
	if s := wait(); s != Online {
		t.Errorf("first check: %s", s)
	}
	r.in.mode.Store("down")
	r.m.Kick()
	if s := wait(); s != Offline {
		t.Errorf("kicked check: %s", s)
	}
}

func TestHandlersContract(t *testing.T) {
	r := newRig(t)
	mux := http.NewServeMux()
	Handlers{M: r.m}.Mount(mux, "/v1")
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := apitest.Admin(t)

	resp, err := http.Get(srv.URL + "/v1/connectivity")
	if err != nil {
		t.Fatal(err)
	}
	c.Check(t, "/v1", resp)

	r.in.mode.Store("down")
	r.net.set(en0, "", false)
	resp, err = http.Post(srv.URL+"/v1/connectivity/check", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := c.Check(t, "/v1", resp)
	var st map[string]any
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if st["state"] != Offline || resp.StatusCode != http.StatusOK {
		t.Errorf("check: %d %v", resp.StatusCode, st)
	}
	if rt := st["router"].(map[string]any); rt["address"] != nil {
		t.Errorf("router %v", rt)
	}
}

func TestParseHardwarePorts(t *testing.T) {
	out := `
Hardware Port: Ethernet Adapter (en4)
Device: en4
Ethernet Address: 00:11:22:33:44:55

Hardware Port: Wi-Fi
Device: en0
Ethernet Address: 66:77:88:99:aa:bb

Hardware Port: Thunderbolt Bridge
Device: bridge0
Ethernet Address: N/A

Hardware Port: USB 10/100/1000 LAN
Device: en7
Ethernet Address: 00:11:22:33:44:66

Hardware Port: iPhone USB
Device: en9
`
	got := parseHardwarePorts(out)
	want := map[string]string{"en4": KindEthernet, "en0": KindWiFi, "bridge0": KindOther, "en7": KindEthernet, "en9": KindOther}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}
}

func TestClassify(t *testing.T) {
	p := func(ok, captive bool) ProbeResult { return ProbeResult{OK: ok, Captive: captive} }
	cases := []struct {
		probes []ProbeResult
		lan    bool
		want   string
	}{
		{[]ProbeResult{p(true, false), p(true, false), p(false, false)}, true, Online},
		{[]ProbeResult{p(true, false), p(false, false), p(false, false)}, true, Degraded},
		{[]ProbeResult{p(true, false), p(false, true), p(false, false)}, true, Captive},
		{[]ProbeResult{p(false, false), p(false, false), p(false, false)}, true, Offline},
		{[]ProbeResult{p(false, false), p(false, false), p(false, false)}, false, NoNetwork},
		{[]ProbeResult{p(true, false)}, true, Online},
	}
	for i, c := range cases {
		if got := classify(c.probes, c.lan); got != c.want {
			t.Errorf("case %d: %s, want %s", i, got, c.want)
		}
	}
}

// TestSystemNet exercises the real interface and route readers. It only checks that they agree with each other,
// since the test machine's network is unknown.
func TestSystemNet(t *testing.T) {
	n := SystemNet()
	ifs, err := n.Interfaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range ifs {
		if i.Name == "" || (i.IPv4 == nil && len(i.IPv6) == 0) || i.Index == 0 {
			t.Errorf("interface %+v", i)
		}
		if err := apitest.Admin(t).ValidateValue("LanState", map[string]any{
			"sharing": false, "enabled_by": nil, "enabled_at": nil, "port": 80, "urls": []string{},
			"bonjour": map[string]any{"name": "harbor.local", "registered": false}, "interfaces": []Interface{i},
			"active_clients": 0, "network": nil,
		}); err != nil {
			t.Error(err)
		}
	}
	if nw, err := CurrentNetwork(context.Background()); err == nil {
		t.Logf("network %+v", nw)
		if nw.ID != NetworkID(nw.RouterMAC, nw.Subnet) || nw.Interface == "" {
			t.Errorf("network %+v", nw)
		}
	} else {
		t.Logf("network: %v", err)
	}
	if r, ok := n.Router(context.Background()); ok {
		t.Logf("router %s", r)
		found := false
		for _, i := range ifs {
			found = found || (i.Router != nil && *i.Router == r.String())
		}
		if !found {
			t.Logf("router %s not attached to a listed interface (it may be on a skipped interface)", r)
		}
	}
	t.Logf("interfaces: %+v", ifs)
}

func count(list []string, s string) int {
	n := 0
	for _, x := range list {
		if x == s {
			n++
		}
	}
	return n
}
