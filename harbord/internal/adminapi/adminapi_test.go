package adminapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/docks"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifestsvc"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/settings"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

type fixture struct {
	srv  *Server
	http *httptest.Server
	c    *apitest.Contract
	cfg  *config.Config
	al   *alerts.Manager
	bus  *events.Bus
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	repo, _ := filepath.Abs("../../../catalog")
	if _, err := os.Stat(filepath.Join(repo, "items")); err != nil {
		t.Skip("repository manifest not found")
	}
	cfg := &config.Config{StateDir: dir, LogDir: filepath.Join(dir, "logs"), GatewayPort: 18080}
	if err := os.MkdirAll(cfg.LogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "harbor.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	bus := events.NewBus()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	set, err := settings.Open(ctx, db, "https://example.invalid/catalog/v1/")
	if err != nil {
		t.Fatal(err)
	}
	cs := &manifest.Store{LocalDir: repo, Dir: filepath.Join(dir, "manifest")}
	if err := cs.Load(); err != nil {
		t.Fatal(err)
	}
	al := alerts.New(db, bus, log)
	csvc := manifestsvc.New(cs, db, bus, al, set, log)
	if err := csvc.Load(ctx); err != nil {
		t.Fatal(err)
	}
	disc := &docks.DevDiscoverer{Dirs: []string{filepath.Join(dir, "stores")}, Capacity: 500e9, Free: 200e9}
	vm := docks.NewManager(disc, db, bus, log, nil, set.Reserve)
	if err := vm.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := vm.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	s := New(Deps{Config: cfg, DB: db, Bus: bus, Log: log, Manifest: csvc, Docks: vm, Alerts: al, Settings: set})
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	return &fixture{srv: s, http: hs, c: apitest.Admin(t), cfg: cfg, al: al, bus: bus}
}

func (f *fixture) do(t *testing.T, method, path, body string) (*http.Response, []byte) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, f.http.URL+Prefix+path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b := f.c.Check(t, Prefix, resp)
	return resp, b
}

func want(t *testing.T, resp *http.Response, code int, body []byte) {
	t.Helper()
	if resp.StatusCode != code {
		t.Fatalf("%s %s: status %d, want %d: %s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, code, body)
	}
}

func TestReadOperations(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/health", "/system", "/settings", "/docks", "/manifest", "/manifest/categories",
		"/manifest/supplies", "/manifest/supplies?include_hidden=true", "/manifest/supplies?category=maps&q=overture",
		"/manifest/supplies?stowed=false&phase=mvp", "/manifest/supplies/overture-region", "/manifest/loadouts",
		"/manifest/custom-cargo", "/regions?q=united", "/alerts", "/alerts?state=all&limit=5"} {
		resp, b := f.do(t, "GET", p, "")
		want(t, resp, 200, b)
	}
	resp, b := f.do(t, "GET", "/manifest/supplies/nope", "")
	want(t, resp, 404, b)
	resp, b = f.do(t, "GET", "/regions?country=usa", "")
	want(t, resp, 422, b)
	resp, b = f.do(t, "PUT", "/manifest/supplies/overture-region/credentials", `{"password":"x"}`)
	want(t, resp, 501, b)
}

func TestRegionRank(t *testing.T) {
	alaska := manifest.RegionEntry{ID: "d-ak", Name: "Alaska"}
	kalasin := manifest.RegionEntry{ID: "d-ka", Name: "Kalasin Province", LocalName: "จังหวัดกาฬสินธุ์"}
	newYork := manifest.RegionEntry{ID: "d-ny", Name: "New York"}
	bavaria := manifest.RegionEntry{ID: "d-by", Name: "Bavaria", LocalName: "Bayern"}
	baden := manifest.RegionEntry{ID: "d-bw", Name: "Baden-Württemberg"}
	tests := []struct {
		e      manifest.RegionEntry
		q      string
		rank   int
		wantOK bool
	}{
		{alaska, "alaska", 0, true},
		{alaska, "alas", 1, true},
		{kalasin, "alas", 0, false},
		{kalasin, "prov", 2, true},
		{newYork, "york", 2, true},
		{newYork, "ew", 0, false},
		{bavaria, "bayern", 0, true},
		{bavaria, "bay", 1, true},
		{bavaria, "germany", 0, false},
		{baden, "württ", 2, true},
		{baden, "d-bw", 0, true},
	}
	for _, tt := range tests {
		if rank, ok := regionRank(tt.e, tt.q); ok != tt.wantOK || (ok && rank != tt.rank) {
			t.Errorf("regionRank(%s, %q) = %d, %v; want %d, %v", tt.e.Name, tt.q, rank, ok, tt.rank, tt.wantOK)
		}
	}
}

func TestLoadoutsSmallestFirst(t *testing.T) {
	f := newFixture(t)
	resp, b := f.do(t, "GET", "/manifest/loadouts", "")
	want(t, resp, 200, b)
	var out struct {
		Loadouts []loadoutView `json:"loadouts"`
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out.Loadouts) == 0 {
		t.Fatalf("%v %s", err, b)
	}
	for i, k := range out.Loadouts {
		if k.ApproxBytes <= 0 {
			t.Errorf("loadout %s has no size", k.ID)
		}
		if i > 0 && k.DriveBytes < out.Loadouts[i-1].DriveBytes {
			t.Errorf("loadouts out of order: %s before %s", out.Loadouts[i-1].ID, k.ID)
		}
	}
	resp, b = f.do(t, "GET", "/manifest/loadouts/"+out.Loadouts[0].ID, "")
	want(t, resp, 200, b)
}

func TestModelFitAndPhases(t *testing.T) {
	f := newFixture(t)
	resp, b := f.do(t, "GET", "/manifest/supplies?include_hidden=true", "")
	want(t, resp, 200, b)
	var out struct {
		Items []itemSummary `json:"items"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	var sawModel, sawShipped bool
	for _, it := range out.Items {
		item, _ := f.srv.d.Manifest.Store.Snapshot().Supply(it.ID)
		shipped := manifest.ServiceShipped(item)
		if shipped && it.Phase != "mvp" {
			sawShipped = true
			if !it.Status.Available {
				t.Errorf("%s: an item whose service ships should be available, got %+v", it.ID, it.Status)
			}
		}
		if it.Phase != "mvp" && !shipped && (it.Status.Available || it.Status.UnavailableReason == nil || *it.Status.UnavailableReason != "later_phase") {
			t.Errorf("%s: later-phase item status %+v", it.ID, it.Status)
		}
		if len(it.Status.ModelFit) > 0 {
			sawModel = true
		}
	}
	if !sawModel {
		t.Error("no item reported model_fit")
	}
	if !sawShipped {
		t.Error("no later-phase item with a shipped service")
	}
}

func TestSettingsAndDocks(t *testing.T) {
	f := newFixture(t)
	resp, b := f.do(t, "PATCH", "/settings", `{"storage":{"reserve_percent":20}}`)
	want(t, resp, 200, b)
	resp, b = f.do(t, "PATCH", "/settings", `{"storage":{"reserve_percent":90}}`)
	want(t, resp, 422, b)
	resp, b = f.do(t, "PATCH", "/settings", `{"nope":1}`)
	want(t, resp, 422, b)

	resp, b = f.do(t, "GET", "/docks", "")
	want(t, resp, 200, b)
	var vs struct {
		Docks []model.Dock `json:"docks"`
	}
	_ = json.Unmarshal(b, &vs)
	if len(vs.Docks) != 1 {
		t.Fatalf("docks: %s", b)
	}
	id := vs.Docks[0].ID
	if vs.Docks[0].ReserveBytes != 100e9 {
		t.Fatalf("reserve after settings change: %d", vs.Docks[0].ReserveBytes)
	}
	resp, b = f.do(t, "PATCH", "/docks/"+id, `{"reserve_override_bytes":5000000000}`)
	want(t, resp, 200, b)
	resp, b = f.do(t, "PATCH", "/docks/"+id, `{"primary":false}`)
	want(t, resp, 422, b)
	resp, b = f.do(t, "POST", "/docks/"+id+"/adopt", `{"primary":true}`)
	want(t, resp, 200, b)
	resp, b = f.do(t, "GET", "/docks/vol-missing", "")
	want(t, resp, 404, b)
}

func TestCustomCargo(t *testing.T) {
	f := newFixture(t)
	in := `{"title":"Field Manual","category":"survival","adapter":"http-file",
		"config":{"url":"https://example.org/manual.pdf"},"licence":{"name":"Public domain"},
		"attribution":"US Army","rights_confirmed":true}`
	resp, b := f.do(t, "POST", "/manifest/custom-cargo", in)
	want(t, resp, 201, b)
	var d itemDetail
	_ = json.Unmarshal(b, &d)
	if d.Item.ID != "custom-field-manual" || !d.Custom {
		t.Fatalf("created %s", b)
	}
	resp, b = f.do(t, "GET", "/manifest/supplies/custom-field-manual", "")
	want(t, resp, 200, b)
	resp, b = f.do(t, "PUT", "/manifest/custom-cargo/custom-field-manual", strings.Replace(in, "Field Manual", "Field Manual 2", 1))
	want(t, resp, 200, b)
	resp, b = f.do(t, "GET", "/manifest/custom-cargo", "")
	want(t, resp, 200, b)
	if !strings.Contains(string(b), "Field Manual 2") {
		t.Fatalf("list: %s", b)
	}
	resp, b = f.do(t, "POST", "/manifest/custom-cargo", strings.Replace(in, `"rights_confirmed":true`, `"rights_confirmed":false`, 1))
	want(t, resp, 422, b)
	resp, b = f.do(t, "DELETE", "/manifest/custom-cargo/custom-field-manual", "")
	want(t, resp, 204, b)
	resp, b = f.do(t, "DELETE", "/manifest/custom-cargo/custom-field-manual", "")
	want(t, resp, 404, b)
}

func TestAlerts(t *testing.T) {
	f := newFixture(t)
	a := f.al.Raise(context.Background(), "internet_lost", "warning", "Internet lost", "No internet.", model.Subject{})
	resp, b := f.do(t, "GET", "/alerts", "")
	want(t, resp, 200, b)
	if !strings.Contains(string(b), a.ID) {
		t.Fatalf("alert missing: %s", b)
	}
	resp, b = f.do(t, "POST", "/alerts/"+a.ID+"/ack", "")
	want(t, resp, 200, b)
	resp, b = f.do(t, "GET", "/alerts", "")
	want(t, resp, 200, b)
	if strings.Contains(string(b), a.ID) {
		t.Fatalf("acknowledged alert still open: %s", b)
	}
}

func TestEventsStream(t *testing.T) {
	f := newFixture(t)
	f.bus.Publish(events.ManifestUpdated, map[string]any{"version": "x"})
	first := f.bus.Seq()
	f.bus.Publish(events.AlertRaised, map[string]any{"id": "a"})

	req, _ := http.NewRequest("GET", f.http.URL+Prefix+"/events?types=alert,dock.changed", nil)
	req.Header.Set("Last-Event-ID", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	rd := bufio.NewReader(resp.Body)
	next := func() (id, typ, data string) {
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case line == "" && typ != "":
				return
			case strings.HasPrefix(line, "id: "):
				id = line[4:]
			case strings.HasPrefix(line, "event: "):
				typ = line[7:]
			case strings.HasPrefix(line, "data: "):
				data = line[6:]
			}
		}
	}
	_, typ, _ := next()
	if typ != "alert" {
		t.Fatalf("replayed %s (first seq %d)", typ, first)
	}
	f.bus.Publish(events.ManifestUpdated, nil)
	f.bus.Publish(events.DockChanged, map[string]any{"id": "v"})
	_, typ, data := next()
	if typ != "dock.changed" || !strings.Contains(data, `"type":"dock.changed"`) {
		t.Fatalf("got %s %s", typ, data)
	}

	req, _ = http.NewRequest("GET", f.http.URL+Prefix+"/events", nil)
	req.Header.Set("Last-Event-ID", "99999")
	resp2, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	rd = bufio.NewReader(resp2.Body)
	if _, typ, _ := next(); typ != "resync" {
		t.Fatalf("want resync, got %s", typ)
	}

	resp3, b := f.do(t, "GET", "/events?types=bogus", "")
	want(t, resp3, 422, b)
}

func TestLogs(t *testing.T) {
	f := newFixture(t)
	lines := []string{
		`time=2026-01-01T00:00:00Z level=INFO msg=old component=gateway`,
		`time=2026-01-02T00:00:00Z level=INFO msg=boot`,
		`time=2026-01-03T00:00:00Z level=INFO msg=served component=gateway`,
	}
	if err := os.WriteFile(f.cfg.LogFile("harbord"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.cfg.LogFile("kiwix")+".1", []byte("rotated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.cfg.LogFile("kiwix"), []byte("current\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, b := f.do(t, "GET", "/logs?source=harbord&tail=2", "")
	want(t, resp, 200, b)
	if string(b) != lines[1]+"\n"+lines[2]+"\n" {
		t.Fatalf("tail: %q", b)
	}
	resp, b = f.do(t, "GET", "/logs?source=gateway&since=2026-01-02T00:00:00Z", "")
	want(t, resp, 200, b)
	if string(b) != lines[2]+"\n" {
		t.Fatalf("gateway since: %q", b)
	}
	resp, b = f.do(t, "GET", "/logs?source=kiwix", "")
	want(t, resp, 200, b)
	if string(b) != "rotated\ncurrent\n" {
		t.Fatalf("rotated order: %q", b)
	}
	resp, b = f.do(t, "GET", "/logs?source=nope", "")
	want(t, resp, 422, b)
	resp, b = f.do(t, "GET", "/logs/bundle", "")
	want(t, resp, 200, b)
	if len(b) < 100 || string(b[:2]) != "PK" {
		t.Fatalf("bundle is not a zip: %d bytes", len(b))
	}
}

func TestUnixSocket(t *testing.T) {
	f := newFixture(t)
	sock := filepath.Join(os.TempDir(), "harbor-test-"+time.Now().Format("150405.000")+".sock")
	t.Cleanup(func() { os.Remove(sock) })
	l, err := Listen(sock, "", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(sock); st.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v", st.Mode().Perm())
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.srv.d.Config.SocketGroup = "nonexistent-resupply-group"
	done := make(chan error, 1)
	go func() { done <- f.srv.Serve(ctx, l) }()
	cl := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	resp, err := cl.Get("http://localhost/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("own user rejected: %d", resp.StatusCode)
	}
	if _, err := Listen(sock, "", slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("second listener on a live socket")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestListenWithoutRightsToTheGroup(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can give the socket any group")
	}
	dir, err := os.MkdirTemp("", "rs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	group := foreignGroup(t, dir)
	var logs bytes.Buffer
	sock := filepath.Join(dir, "admin.sock")
	l, err := Listen(sock, group, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if st, _ := os.Stat(sock); st.Mode().Perm() != 0o666 {
		t.Fatalf("socket mode %v", st.Mode().Perm())
	}
	if !strings.Contains(logs.String(), "admin socket group not set") {
		t.Fatalf("no warning logged: %q", logs.String())
	}
}

// foreignGroup names a group that neither the test's user nor dir belongs to, so the test can't give a file that group.
func foreignGroup(t *testing.T, dir string) string {
	t.Helper()
	own := map[int]bool{os.Getegid(): true}
	if st, err := os.Stat(dir); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			own[int(sys.Gid)] = true
		}
	}
	gids, _ := os.Getgroups()
	for _, gid := range gids {
		own[gid] = true
	}
	for _, name := range []string{"wheel", "daemon", "kmem", "sys", "operator", "nogroup", "nobody"} {
		g, err := user.LookupGroup(name)
		if err != nil {
			continue
		}
		if gid, _ := strconv.Atoi(g.Gid); !own[gid] {
			return name
		}
	}
	t.Skip("every candidate group is the test user's")
	return ""
}
