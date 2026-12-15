package readiness

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

func fakeExec(outputs map[string]string) func(context.Context, string, ...string) (string, error) {
	return func(_ context.Context, name string, args ...string) (string, error) {
		return outputs[filepath.Base(name)+" "+strings.Join(args, " ")], nil
	}
}

var serverOK = map[string]string{
	"fdesetup status": "FileVault is Off.\n",
	"pmset -g":        "System-wide power settings:\nCurrently in use:\n standby              0\n autorestart          1\n sleep                0 (sleep prevented by harbord)\n disksleep            0\n womp                 1\n",
	"pmset -g batt":   "Now drawing from 'AC Power'\n -Back-UPS ES 700 (id=123)\t100%; charged; 0:45 remaining present: true\n",
	"pmset -g ups":    "UPS Power:\n haltlevel            20\n haltremain           10\n",
	"defaults read /Library/Preferences/SystemConfiguration/autodiskmount AutomountDisksWithoutUserLogin": "1\n",
	"socketfilterfw --getglobalstate":             "Firewall is enabled. (State = 1)\n",
	"socketfilterfw --getappblocked /opt/harbord": "The application /opt/harbord is permitted\n",
	"route -n get default":                        "  interface: en0\n",
	"ipconfig getsummary en0":                     summary("Manual"),
}

func summary(method string) string {
	return "<dictionary> {\n  IPv4 : <array> {\n    0 : <dictionary> {\n      Addresses : <array> {\n        0 : 192.168.1.20\n      }\n" +
		"      ConfigMethod : " + method + "\n    }\n  }\n}\n"
}

var serverLaptop = map[string]string{
	"fdesetup status":                 "FileVault is On.\n",
	"pmset -g":                        " sleep                1\n disksleep            10\n",
	"pmset -g batt":                   "Now drawing from 'AC Power'\n -InternalBattery-0 (id=1)\t100%; charged; present: true\n",
	"socketfilterfw --getglobalstate": "Firewall is enabled. (State = 1)\n",
	"socketfilterfw --getappblocked /opt/harbord": "The application /opt/harbord is blocked\n",
}

func results(cs []Check) map[string]Check {
	m := map[string]Check{}
	for _, c := range cs {
		m[c.ID] = c
	}
	return m
}

func TestServerChecks(t *testing.T) {
	vols := func() []model.Volume {
		return []model.Volume{{ID: "vol_a", Name: "HarborA", Kind: "external", State: "online", Adopted: true}}
	}
	s := &Server{Exec: fakeExec(serverOK), Executable: "/opt/harbord", LaunchDaemon: func() bool { return true }}
	for id, c := range results(s.Checks(context.Background(), vols)) {
		if c.Result != Pass {
			t.Errorf("%s = %s (%v), want %s", id, c.Result, deref(c.Message), Pass)
		}
	}

	s = &Server{Exec: fakeExec(serverLaptop), Executable: "/opt/harbord", LaunchDaemon: func() bool { return false }}
	vols = func() []model.Volume {
		return []model.Volume{{ID: "vol_a", Name: "HarborA", Kind: "external", State: "offline", Adopted: true}}
	}
	got := results(s.Checks(context.Background(), vols))
	for id, want := range map[string][2]string{
		"server.filevault":       {Fail, ""},
		"server.autorestart":     {Warn, ""},
		"server.sleep":           {Fail, "no_sleep"},
		"server.automount":       {Fail, "automount"},
		"server.ups":             {Warn, ""},
		"server.background_item": {Warn, "background_item"},
		"server.firewall":        {Fail, "firewall_allow"},
		"server.drives":          {Fail, ""},
		"server.fixed_address":   {Skipped, ""},
	} {
		c := got[id]
		if c.Result != want[0] || deref(c.FixAction) != want[1] {
			t.Errorf("%s = %s/%s, want %s/%s", id, c.Result, deref(c.FixAction), want[0], want[1])
		}
	}
	if m := deref(got["server.sleep"].Message); m != "The Mac sleeps after 1 minutes and drives sleep after 10 minutes." {
		t.Errorf("sleep message = %q", m)
	}
}

func TestFixedAddress(t *testing.T) {
	route := "  interface: en0\n"
	for _, tc := range []struct {
		name, method, confirmed, route, result, action string
	}{
		{"manual", "Manual", "", route, Pass, ""},
		{"manual address with DHCP", "INFORM", "", route, Pass, ""},
		{"unconfirmed lease", "DHCP", "", route, Warn, "confirm_fixed_address"},
		{"confirmed lease", "DHCP", "192.168.1.20", route, Pass, ""},
		{"address changed", "DHCP", "192.168.1.9", route, Warn, "confirm_fixed_address"},
		{"no default route", "DHCP", "192.168.1.20", "", Skipped, ""},
		{"unknown method", "PPP", "", route, Skipped, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{ConfirmedAddress: func() string { return tc.confirmed },
				Exec: fakeExec(map[string]string{"route -n get default": tc.route, "ipconfig getsummary en0": summary(tc.method)})}
			c := s.fixedAddress(context.Background())
			if tc.result != c.Result || deref(c.FixAction) != tc.action {
				t.Errorf("= %s/%s (%s), want %s/%s", c.Result, deref(c.FixAction), deref(c.Message), tc.result, tc.action)
			}
			if err := apitest.Admin(t).ValidateValue("ReadinessCheck", c); err != nil {
				t.Errorf("check doesn't match the contract: %v", err)
			}
			if tc.name == "address changed" && !strings.Contains(deref(c.Message), "changed from 192.168.1.9 to 192.168.1.20") {
				t.Errorf("message = %q", deref(c.Message))
			}
		})
	}
}

func deref[T any](p *T) T {
	var z T
	if p == nil {
		return z
	}
	return *p
}

type fixture struct {
	r       *Runner
	db      *store.DB
	bus     *events.Bus
	root    string
	entry   model.StockEntry
	offline atomic.Bool
	sharing atomic.Bool
	gw      *httptest.Server
}

func newFixture(t *testing.T, portal fstest.MapFS) *fixture {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := &fixture{db: db, bus: events.NewBus(), root: t.TempDir()}
	e := model.StockEntry{ID: ids.New(ids.Stock), ItemID: "appropedia", Title: "Appropedia", VolumeID: "vol_internal",
		State: model.StockReady, Bytes: model.Ptr[int64](10)}
	e.Internal.Path = "library/" + e.ID + "/2026-11"
	e.Internal.Files = []string{"appropedia.zim"}
	dir := filepath.Join(f.root, e.Internal.Path)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "appropedia.zim"), make([]byte, 10), 0o644)
	f.entry = e

	f.gw = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:")
			io.WriteString(w, "<html></html>")
		case "/api/v1/status":
			io.WriteString(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.gw.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ok := true
	var portalFS = portal
	if portalFS == nil {
		portalFS = fstest.MapFS{"index.html": {Data: []byte(`<script src="/assets/app.js"></script><a href="https://overturemaps.org">Overture</a>`)}}
	}
	f.r = New(ctx, Config{
		DB: db, Bus: f.bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Server: &Server{Exec: fakeExec(serverOK), Executable: "/opt/harbord", LaunchDaemon: func() bool { return true }},
		Services: func(context.Context) []model.Service {
			return []model.Service{
				{ID: "gateway", Title: "Gateway", Kind: "builtin", Phase: "mvp", State: "running"},
				{ID: "kiwix", Title: "Library server", Kind: "supervised", Phase: "mvp", State: "running", Serving: 1, LastProbeOK: &ok},
				{ID: "ollama", Title: "Ollama", Kind: "supervised", Phase: "mvp", State: "stopped"},
				{ID: "kolibri", Title: "Kolibri", Kind: "supervised", Phase: "2", State: "unavailable"},
			}
		},
		Stock:      func(context.Context) ([]model.StockEntry, error) { return []model.StockEntry{f.entry}, nil },
		VolumeRoot: func(string) (string, bool) { return f.root, true },
		Gateway:    func() string { return f.gw.URL },
		Endpoints: func(context.Context) []Endpoint {
			return []Endpoint{
				{ID: "portal.status", Group: "portal", Title: "Status API", Path: "/api/v1/status"},
				{ID: "content.appropedia.main", Group: "content", Title: "Appropedia opens", Path: "/library/content/appropedia/"},
			}
		},
		Portal: portalFS,
		Probes: []Probe{{Level: Full, Run: func(context.Context) []Check {
			return []Check{{ID: "maps.x", Group: "maps", Title: "Tiles", Result: Pass}}
		}}},
		Connectivity: func() string { return map[bool]string{true: "offline", false: "online"}[f.offline.Load()] },
		AutoShare:    func() (bool, time.Duration) { return true, 0 },
		Sharing:      f.sharing.Load,
		Poll:         5 * time.Millisecond,
	})
	return f
}

func (f *fixture) waitState(t *testing.T, id string, states ...string) *Run {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		run, err := f.r.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range states {
			if run.State == s {
				return run
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	run, _ := f.r.Get(context.Background(), id)
	t.Fatalf("run state = %s, want %v", run.State, states)
	return nil
}

func TestQuickAndFull(t *testing.T) {
	f := newFixture(t, nil)
	run, err := f.r.Start(Quick)
	if err != nil {
		t.Fatal(err)
	}
	run = f.waitState(t, run.ID, Passed, Warned, Failed)
	got := results(run.Checks)
	if run.State != Passed || got["content."+f.entry.ID+".files"].Result != Pass || got["services.kiwix"].Result != Pass ||
		got["services.ollama"].Result != Skipped || got["maps.x"].Result != "" {
		t.Fatalf("quick run = %s %+v", run.State, run.Summary)
	}
	if _, ok := got["services.kolibri"]; ok {
		t.Error("phase 2 service checked")
	}

	os.Truncate(filepath.Join(f.root, f.entry.Internal.Path, "appropedia.zim"), 5)
	run, _ = f.r.Start(Full)
	run = f.waitState(t, run.ID, Passed, Warned, Failed)
	got = results(run.Checks)
	for id, want := range map[string]string{
		"content." + f.entry.ID + ".files": Fail,
		"portal.csp":                       Pass,
		"portal.status":                    Pass,
		"content.appropedia.main":          Fail,
		"portal.no_remote":                 Pass,
		"maps.x":                           Pass,
	} {
		if got[id].Result != want {
			t.Errorf("%s = %s (%s), want %s", id, got[id].Result, deref(got[id].Message), want)
		}
	}
	if run.State != Failed || run.Summary.Fail != 2 || run.FinishedAt == nil {
		t.Errorf("full run = %s %+v", run.State, run.Summary)
	}
	if latest := f.r.Latest(context.Background()); latest == nil || latest.ID != run.ID {
		t.Errorf("latest = %v", latest)
	}
}

func TestPortalRemoteReferences(t *testing.T) {
	f := newFixture(t, fstest.MapFS{
		"index.html":     {Data: []byte(`<link rel="stylesheet" href="https://fonts.googleapis.com/css2">`)},
		"assets/app.css": {Data: []byte(`body{background:url("//cdn.example.com/bg.png")}`)},
		"assets/app.js":  {Data: []byte(`const ns="http://www.w3.org/2000/svg";import("https://esm.sh/x")`)},
	})
	c := f.r.portalAssets()[0]
	if c.Result != Fail {
		t.Fatalf("result = %s", c.Result)
	}
	for _, want := range []string{"fonts.googleapis.com", "cdn.example.com", "esm.sh"} {
		if !strings.Contains(*c.Message, want) {
			t.Errorf("message %q lacks %s", *c.Message, want)
		}
	}
	if strings.Contains(*c.Message, "w3.org") {
		t.Errorf("flagged an SVG namespace: %s", *c.Message)
	}
	if !remoteCSP("default-src 'self'; img-src https:") || remoteCSP("default-src 'self'; connect-src 'self' http://127.0.0.1:8080") {
		t.Error("remoteCSP")
	}
}

func TestOfflineDrill(t *testing.T) {
	f := newFixture(t, nil)
	sub, _, _, cancel := f.bus.Subscribe([]string{events.ReadinessUpdated}, 0)
	defer cancel()
	run, err := f.r.Start(OfflineDrill)
	if err != nil {
		t.Fatal(err)
	}
	run = f.waitState(t, run.ID, WaitingForUser)
	if deref(run.Step) != StepDisconnect || run.Prompt == nil {
		t.Fatalf("drill = %+v", run)
	}
	if _, err := f.r.Start(Quick); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("second start err = %v", err)
	}
	if _, err := f.r.Continue(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if run, _ = f.r.Get(context.Background(), run.ID); deref(run.Step) != StepWaitingOffline {
		t.Fatalf("step = %v", deref(run.Step))
	}
	if _, err := f.r.Continue(context.Background(), run.ID); err == nil {
		t.Error("continue while running succeeded")
	}
	f.offline.Store(true)
	time.Sleep(30 * time.Millisecond)
	f.sharing.Store(true)
	run = f.waitState(t, run.ID, WaitingForUser)
	if deref(run.Step) != StepReconnect {
		t.Fatalf("step = %v", deref(run.Step))
	}
	f.r.Continue(context.Background(), run.ID)
	run = f.waitState(t, run.ID, Passed, Warned, Failed)
	got := results(run.Checks)
	if got["offline.detected"].Result != Pass || got["lan.auto_share"].Result != Pass || got["maps.x"].Result != Pass {
		t.Errorf("drill checks = %+v", got)
	}
	if deref(run.Step) != StepDone {
		t.Errorf("final step = %v", deref(run.Step))
	}
	if _, err := f.r.Cancel(context.Background(), run.ID); err == nil {
		t.Error("cancel after finish succeeded")
	}
	n := 0
	for len(sub) > 0 {
		<-sub
		n++
	}
	if n < 6 {
		t.Errorf("only %d readiness.updated events", n)
	}
}

func TestCancelAndRecover(t *testing.T) {
	f := newFixture(t, nil)
	run, _ := f.r.Start(OfflineDrill)
	f.waitState(t, run.ID, WaitingForUser)
	if run, err := f.r.Cancel(context.Background(), run.ID); err != nil || run.State != Cancelled {
		t.Fatalf("cancel = %v %v", run, err)
	}
	if f.r.Current() != nil {
		t.Error("run still active")
	}

	stale := Run{ID: ids.New(ids.Readiness), Level: Full, State: Running, StartedAt: time.Now().UTC(), Checks: []Check{}}
	f.db.Put(context.Background(), store.KindReadiness, stale.ID, stale)
	if err := f.r.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := f.r.Get(context.Background(), stale.ID)
	if got.State != Cancelled || got.FinishedAt == nil {
		t.Errorf("recovered = %+v", got)
	}
}

func TestAdminContract(t *testing.T) {
	f := newFixture(t, nil)
	mux := http.NewServeMux()
	f.r.Mount(mux, "/v1")
	hs := httptest.NewServer(mux)
	defer hs.Close()
	c := apitest.Admin(t)
	do := func(method, p, body string, code int) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(method, hs.URL+"/v1"+p, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b := c.Check(t, "/v1", resp)
		if resp.StatusCode != code {
			t.Fatalf("%s %s = %d, want %d: %s", method, p, resp.StatusCode, code, b)
		}
		var m map[string]any
		json.Unmarshal(b, &m)
		return m
	}
	do("GET", "/readiness", "", 200)
	run := do("POST", "/readiness/run", `{"level":"offline_drill"}`, 202)
	id := run["id"].(string)
	f.waitState(t, id, WaitingForUser)
	if p := do("POST", "/readiness/run", `{"level":"quick"}`, 409); p["run_id"] != id {
		t.Errorf("conflict = %v", p)
	}
	do("POST", "/readiness/run", `{"level":"slow"}`, 422)
	o := do("GET", "/readiness", "", 200)
	if o["running"] == nil || o["offline_drill"] == nil {
		t.Errorf("overview = %v", o)
	}
	do("GET", "/readiness/runs/"+id, "", 200)
	do("POST", "/readiness/runs/"+id+"/continue", "", 202)
	do("POST", "/readiness/runs/"+id+"/cancel", "", 202)
	do("POST", "/readiness/runs/"+id+"/cancel", "", 409)
	do("GET", "/readiness/runs/"+ids.New(ids.Readiness), "", 404)
	do("GET", "/readiness/runs/nope", "", 404)
	run = do("POST", "/readiness/run", `{"level":"full"}`, 202)
	f.waitState(t, run["id"].(string), Passed, Warned, Failed)
	do("GET", "/readiness/runs/"+run["id"].(string), "", 200)
	if l := do("GET", "/readiness/runs?limit=1", "", 200); len(l["runs"].([]any)) != 1 || l["next_cursor"] == nil {
		t.Errorf("list = %v", l)
	}
	l := do("GET", "/readiness/runs?level=offline_drill", "", 200)
	if runs := l["runs"].([]any); len(runs) != 1 || runs[0].(map[string]any)["id"] != id {
		t.Errorf("drills = %v", l)
	}
	if l := do("GET", "/readiness/runs?level=quick", "", 200); len(l["runs"].([]any)) != 0 {
		t.Errorf("quick runs = %v", l)
	}
	do("GET", "/readiness/runs?level=slow", "", 422)
}

func TestAutoShareSkippedAwayFromHome(t *testing.T) {
	r := &Runner{c: Config{
		AutoShare:   func() (bool, time.Duration) { return true, 0 },
		Sharing:     func() bool { return false },
		HomeNetwork: func() bool { return false },
	}}
	if c := r.autoShare(context.Background(), true); c.Result != Skipped || !strings.Contains(deref(c.Message), "home") {
		t.Fatalf("check = %+v", c)
	}
}
