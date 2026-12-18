package kolibri

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

const (
	storePython  = "stk_01JD0000000000000000000001"
	storeKolibri = "stk_01JD0000000000000000000002"
	storeKhan    = "stk_01JD0000000000000000000003"
	storeStory   = "stk_01JD0000000000000000000004"

	chanKhan  = "c9d7f950ab6b5a1199e3d6c10d7f0103"
	chanStory = "f9d3e0e46ea25789bbed672ff6a399ed"
)

type memKV struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (k *memKV) GetKV(_ context.Context, key string, v any) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	b, ok := k.m[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, v)
}

func (k *memKV) PutKV(_ context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string][]byte{}
	}
	k.m[key] = b
	k.mu.Unlock()
	return nil
}

type runCall struct {
	binary string
	args   []string
	env    []string
}

type harness struct {
	t    *testing.T
	cfg  *config.Config
	svc  *Service
	kv   *memKV
	mux  *http.ServeMux
	dir  string
	mu   sync.Mutex
	runs []runCall
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case RootPath + "/api/public/info/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"application":"kolibri","kolibri_version":"0.19.5"}`))
			return
		case RootPath + "/api/auth/facility/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{
		StateDir:       filepath.Join(dir, "state"),
		LogDir:         filepath.Join(dir, "logs"),
		BindHost:       "127.0.0.1",
		GatewayPort:    80,
		KolibriPort:    18703,
		KolibriZipPort: 18707,
	}
	sup := supervisor.New(cfg, nil, nil, nil, supervisor.Options{
		ProbeInterval: 50 * time.Millisecond, StartPoll: 10 * time.Millisecond, Grace: time.Second,
	})
	h := &harness{t: t, cfg: cfg, kv: &memKV{}, dir: dir, mux: http.NewServeMux()}
	h.svc = New(Options{
		Config:     cfg,
		Supervisor: sup,
		KV:         h.kv,
		BaseURL:    srv.URL,
		Run: func(_ context.Context, binary string, args, env []string, _ string) ([]byte, error) {
			h.mu.Lock()
			h.runs = append(h.runs, runCall{binary: binary, args: args, env: env})
			h.mu.Unlock()
			return []byte("kolibri 0.17.0"), nil
		},
	})
	t.Cleanup(func() {
		h.svc.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		sup.Shutdown(ctx)
	})
	h.svc.MountPortal(h.mux, "/api/v1", func(ctx context.Context) (bool, string, error) {
		ok, reason := h.svc.SectionState(ctx, nil)
		return ok, reason, nil
	}, func(section, reason string) error {
		return problem.New(http.StatusServiceUnavailable, "section_unavailable", section+": "+reason)
	})
	return h
}

func (h *harness) python() core.Served {
	h.t.Helper()
	d := filepath.Join(h.dir, "python", "3.12.16")
	bin := filepath.Join(d, "python", "bin", "python3")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		h.t.Fatal(err)
	}
	// Dump env to a file inside KOLIBRI_HOME when started, then sleep until terminated.
	script := "#!/bin/sh\nenv > \"$KOLIBRI_HOME/last.env\"\nexec sleep 60\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		h.t.Fatal(err)
	}
	ver := "3.12.16"
	return core.Served{
		Entry: &model.StoreEntry{ID: storePython, SupplyID: PythonItem, Version: &ver},
		Item:  &manifest.Supply{ID: PythonItem, Category: "runtime", Serve: manifest.Serve{Service: "runtime"}},
		Dir:   d,
	}
}

func (h *harness) runtime() core.Served {
	h.t.Helper()
	d := filepath.Join(h.dir, "kolibri-rt", "0.17.0")
	if err := os.MkdirAll(d, 0o755); err != nil {
		h.t.Fatal(err)
	}
	pex := filepath.Join(d, "kolibri-0.17.0.pex")
	if err := os.WriteFile(pex, []byte("pex"), 0o644); err != nil {
		h.t.Fatal(err)
	}
	ver := "0.17.0"
	return core.Served{
		Entry: &model.StoreEntry{ID: storeKolibri, SupplyID: RuntimeItem, Version: &ver},
		Item:  &manifest.Supply{ID: RuntimeItem, Category: "runtime", Serve: manifest.Serve{Service: ServiceID}},
		Dir:   d,
	}
}

func (h *harness) channel(storeID, supplyID, channelID, title, desc string) core.Served {
	h.t.Helper()
	d := filepath.Join(h.dir, "channels", supplyID, "v1")
	dbDir := filepath.Join(d, "content", "databases")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	dbPath := filepath.Join(dbDir, channelID+".sqlite3")
	db, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE content_channelmetadata (id TEXT PRIMARY KEY, name TEXT, description TEXT)`); err != nil {
		h.t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO content_channelmetadata VALUES (?, ?, ?)`, channelID, title, desc); err != nil {
		h.t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		h.t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]string{"channel_id": channelID})
	ver := "v1"
	return core.Served{
		Entry: &model.StoreEntry{ID: storeID, SupplyID: supplyID, Title: title, Version: &ver},
		Item: &manifest.Supply{
			ID:        supplyID,
			Title:     title,
			Summary:   desc,
			Languages: []string{"en"},
			Source:    manifest.Source{Adapter: "kolibri-channel", Config: cfg},
			Serve:     manifest.Serve{Service: ServiceID, Section: "learn"},
		},
		Dir: d,
	}
}

func waitState(t *testing.T, p *supervisor.Process, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p.State() == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("state = %s, want %s (%+v)", p.State(), want, p.Status())
}

func waitScan(t *testing.T, h *harness, wantCount int) []runCall {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		var scans []runCall
		for _, r := range h.runs {
			for _, a := range r.args {
				if a == "scanforcontent" {
					scans = append(scans, r)
					break
				}
			}
		}
		h.mu.Unlock()
		if len(scans) >= wantCount {
			return scans
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected at least %d scanforcontent calls", wantCount)
	return nil
}

func TestKolibriLifecycleAndPortal(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.svc.Process()

	// Not stowed yet -> 503.
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/learn", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("before stow status = %d, want 503", rec.Code)
	}

	py := h.python()
	rt := h.runtime()
	if err := h.svc.Activate(ctx, py); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Health(ctx, py); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Activate(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Health(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if st := p.Status(); st.State != supervisor.Stopped || deref(st.StateReason) != reasonNoChannels {
		t.Fatalf("status = %s %v", st.State, deref(st.StateReason))
	}

	khan := h.channel(storeKhan, "kolibri-khan-academy-en", chanKhan, "Khan Academy (English)", "Videos and exercises.")
	if err := h.svc.Activate(ctx, khan); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Health(ctx, khan); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, supervisor.Running)

	// Provisioning file written with 0600 and central-account settings.
	provPath := filepath.Join(h.cfg.KolibriDir(), "automatic_provision.json")
	fi, err := os.Stat(provPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("provision file mode = %v, %v", fi, err)
	}
	var prov map[string]any
	if b, err := os.ReadFile(provPath); err != nil || json.Unmarshal(b, &prov) != nil {
		t.Fatalf("read provision file: %v", err)
	}
	if prov["facility_name"] != "Snug Harbor" {
		t.Fatalf("provision file facility_name = %v, want Snug Harbor", prov["facility_name"])
	}
	user, pass, ok := h.svc.AdminCredentials(ctx)
	if !ok || user != adminUser || pass == "" {
		t.Fatalf("AdminCredentials = %q %q %v", user, pass, ok)
	}

	// scanforcontent ran with KOLIBRI_CONTENT_FALLBACK_DIRS and zipcontent proxy env vars.
	scans := waitScan(t, h, 1)
	joinedEnv := strings.Join(scans[0].env, "\n")
	wantDir := filepath.Join(khan.Dir, "content")
	if !strings.Contains(joinedEnv, "KOLIBRI_CONTENT_FALLBACK_DIRS="+wantDir) {
		t.Errorf("scan env missing fallback dir %q:\n%s", wantDir, joinedEnv)
	}
	for _, want := range []string{
		"KOLIBRI_URL_PATH_PREFIX=/learn/",
		"KOLIBRI_ZIP_CONTENT_URL_PATH_PREFIX=/learn-zip/",
		"KOLIBRI_ZIP_CONTENT_PORT=18707",
		"KOLIBRI_DISABLE_PING=true",
	} {
		if !strings.Contains(joinedEnv, want) {
			t.Errorf("scan env missing %q:\n%s", want, joinedEnv)
		}
	}
	if strings.Contains(joinedEnv, "KOLIBRI_ZIP_CONTENT_ORIGIN=") {
		t.Errorf("KOLIBRI_ZIP_CONTENT_ORIGIN must stay unset (Kolibri 0.19.5 CSP crashes on integer port):\n%s", joinedEnv)
	}
	// Empty /api/auth/facility/ triggered automatic facility repair before scanforcontent.
	h.mu.Lock()
	repaired := false
	for _, r := range h.runs {
		if strings.Contains(strings.Join(r.args, " "), "manage --skip-update shell -c") {
			repaired = true
		}
	}
	h.mu.Unlock()
	if !repaired {
		t.Error("expected ensureFacility to repair empty facility list")
	}
	// Spec passes --zip-port (hyphen, not underscore) as Kolibri's click CLI expects.
	if spec := h.svc.spec(h.svc.python, h.svc.runtime, nil); !strings.Contains(strings.Join(spec.Args, " "), "--zip-port 18707") {
		t.Errorf("spec args = %v, want --zip-port 18707", spec.Args)
	}

	// Portal GET /api/v1/learn matches the OpenAPI contract.
	rec = httptest.NewRecorder()
	h.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/learn", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/learn = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Channels []PortalChannel `json:"channels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Channels) != 1 || out.Channels[0].ID != chanKhan || out.Channels[0].URL != "/learn/en/learn/#/topics/"+chanKhan {
		t.Fatalf("channels = %+v", out.Channels)
	}
	contract := apitest.Portal(t)
	if err := contract.ValidateValue("LearnChannel", out.Channels[0]); err != nil {
		t.Errorf("LearnChannel contract: %v", err)
	}

	// Second channel updates KOLIBRI_CONTENT_FALLBACK_DIRS with semicolon separator.
	story := h.channel(storeStory, "kolibri-african-storybook", chanStory, "African Storybook", "Early readers.")
	if err := h.svc.Activate(ctx, story); err != nil {
		t.Fatal(err)
	}
	scans = waitScan(t, h, 2)
	joinedEnv = strings.Join(scans[len(scans)-1].env, "\n")
	wantBoth := filepath.Join(khan.Dir, "content") + ";" + filepath.Join(story.Dir, "content")
	if !strings.Contains(joinedEnv, "KOLIBRI_CONTENT_FALLBACK_DIRS="+wantBoth) {
		t.Errorf("second scan env want %q:\n%s", wantBoth, joinedEnv)
	}

	// Dock goes offline -> Refresh stops Kolibri cleanly.
	if err := os.Rename(khan.Dir, khan.Dir+".offline"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(story.Dir, story.Dir+".offline"); err != nil {
		t.Fatal(err)
	}
	if ok, reason := h.svc.SectionState(ctx, nil); ok || reason != "dock_offline" {
		t.Errorf("section = %v %s, want false dock_offline", ok, reason)
	}
	if err := h.svc.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, supervisor.Stopped)
	if got := deref(p.Status().StateReason); got != reasonOffline {
		t.Errorf("state reason = %q, want %q", got, reasonOffline)
	}
}
