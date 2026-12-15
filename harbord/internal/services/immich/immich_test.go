package immich

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/containers"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/jellyfin"
)

type mapKV struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (k *mapKV) GetKV(_ context.Context, key string, v any) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	b, ok := k.m[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, v)
}

func (k *mapKV) PutKV(_ context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.m[key] = b
	return nil
}

// fakeAgent runs a stack the moment it gets one, unless login is set: then it waits for a login.
type fakeAgent struct {
	mu       sync.Mutex
	down     bool
	login    bool
	stack    *containers.Stack
	stacks   int
	execs    []containers.ExecRequest
	backups  []string
	restores []string
}

func (a *fakeAgent) status() containers.Status {
	st := containers.Status{State: containers.StateStopped}
	if a.stack != nil {
		st.Wanted = "immich"
		st.State = containers.StateRunning
		if a.login {
			st.State = containers.StateWaitingForLogin
		}
		for _, c := range a.stack.Containers {
			st.Containers = append(st.Containers, containers.ContainerState{Name: c.Name, State: "running"})
		}
	}
	return st
}

func (a *fakeAgent) Status(context.Context) (containers.Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.down {
		return containers.Status{}, errors.New("connection refused")
	}
	return a.status(), nil
}

func (a *fakeAgent) SetStack(_ context.Context, s *containers.Stack) (containers.Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.down {
		return containers.Status{}, errors.New("connection refused")
	}
	a.stack = s
	a.stacks++
	return a.status(), nil
}

func (a *fakeAgent) Exec(_ context.Context, r containers.ExecRequest) error {
	a.mu.Lock()
	a.execs = append(a.execs, r)
	a.mu.Unlock()
	return os.WriteFile(r.Output, []byte("-- dump\n"), 0o600)
}

func (a *fakeAgent) BackupVolume(_ context.Context, volume, path string) error {
	a.mu.Lock()
	a.backups = append(a.backups, volume)
	a.mu.Unlock()
	return os.WriteFile(path, []byte("ext4"), 0o600)
}

func (a *fakeAgent) RestoreVolume(_ context.Context, volume, path string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stack != nil {
		return errors.New("the stack still runs")
	}
	a.restores = append(a.restores, volume+"="+path)
	return nil
}

func (a *fakeAgent) current() *containers.Stack {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stack
}

type fakeLauncher struct {
	mu              sync.Mutex
	ensured, remove int
}

func (l *fakeLauncher) Ensure(context.Context) error {
	l.mu.Lock()
	l.ensured++
	l.mu.Unlock()
	return nil
}

func (l *fakeLauncher) Remove(context.Context) error {
	l.mu.Lock()
	l.remove++
	l.mu.Unlock()
	return nil
}

// fakeImmich is the part of Immich's API harbord uses.
type fakeImmich struct {
	mu      sync.Mutex
	version string
	admin   map[string]string // email, password
	keys    map[string]bool
	config  map[string]any
	users   map[string]*fakeUser
	nextID  int
}

type fakeUser struct {
	ID, Email, Name, Password string
	Deleted                   bool
}

func newFakeImmich() *fakeImmich {
	return &fakeImmich{version: "3.4.2", keys: map[string]bool{}, users: map[string]*fakeUser{},
		config: map[string]any{"newVersionCheck": map[string]any{"enabled": true}, "user": map[string]any{"deleteDelay": 7.0},
			"map": map[string]any{"enabled": true, "lightStyle": "https://tiles.immich.cloud/v1/style/light.json"}}}
}

func (f *fakeImmich) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api")
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	str := func(k string) string { s, _ := body[k].(string); return s }
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(code int) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"message":"no"}`))
	}
	authed := f.keys[r.Header.Get("x-api-key")]
	switch {
	case path == "/server/version":
		var v [3]int
		_, _ = fmt.Sscanf(f.version, "%d.%d.%d", &v[0], &v[1], &v[2])
		reply(map[string]int{"major": v[0], "minor": v[1], "patch": v[2]})
	case path == "/server/config":
		m, _ := f.config["map"].(map[string]any)
		reply(map[string]any{"isInitialized": f.admin != nil, "mapLightStyleUrl": m["lightStyle"]})
	case path == "/auth/admin-sign-up":
		if f.admin != nil {
			fail(400)
			return
		}
		f.admin = map[string]string{str("email"): str("password")}
		reply(map[string]any{})
	case path == "/auth/login":
		if f.admin[str("email")] != str("password") {
			fail(401)
			return
		}
		reply(map[string]string{"accessToken": "tok"})
	case path == "/auth/logout":
		reply(map[string]any{})
	case path == "/api-keys":
		if r.Header.Get("Authorization") != "Bearer tok" {
			fail(401)
			return
		}
		k := fmt.Sprintf("key%d", len(f.keys)+1)
		f.keys[k] = true
		reply(map[string]string{"secret": k})
	case !authed:
		fail(401)
	case path == "/users/me":
		reply(map[string]any{})
	case path == "/system-config" && r.Method == http.MethodGet:
		reply(f.config)
	case path == "/system-config":
		f.config = body
		reply(body)
	case path == "/admin/users" && r.Method == http.MethodGet:
		out := []map[string]any{}
		for _, u := range f.users {
			var del any
			if u.Deleted {
				del = "2026-01-01T00:00:00Z"
			}
			out = append(out, map[string]any{"id": u.ID, "email": u.Email, "name": u.Name, "deletedAt": del})
		}
		reply(out)
	case path == "/admin/users":
		f.nextID++
		u := &fakeUser{ID: fmt.Sprintf("u%d", f.nextID), Email: str("email"), Name: str("name"), Password: str("password")}
		f.users[u.ID] = u
		reply(map[string]any{"id": u.ID, "email": u.Email, "name": u.Name})
	case strings.HasPrefix(path, "/admin/users/"):
		id, rest, _ := strings.Cut(strings.TrimPrefix(path, "/admin/users/"), "/")
		u := f.users[id]
		if u == nil {
			fail(400)
			return
		}
		switch {
		case rest == "restore":
			u.Deleted = false
		case r.Method == http.MethodDelete:
			u.Deleted = true
		case r.Method == http.MethodPut:
			u.Password = str("password")
		}
		reply(map[string]any{"id": u.ID, "email": u.Email})
	default:
		fail(404)
	}
}

type harness struct {
	t        *testing.T
	dir      string
	cfg      *config.Config
	svc      *Service
	agent    *fakeAgent
	launcher *fakeLauncher
	immich   *fakeImmich
	alerts   *fakeAlerts
	restocks []string

	mu     sync.Mutex
	online bool
	tm     jellyfin.TimeMachine
	maps   bool
}

type fakeAlerts struct {
	mu     sync.Mutex
	raised map[string]string // code → severity
}

func (a *fakeAlerts) Raise(_ context.Context, code, severity, _, _ string, _ model.Subject) *model.Alert {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.raised[code] = severity
	return nil
}

func (a *fakeAlerts) Resolve(_ context.Context, code string, _ model.Subject) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.raised, code)
}

func (a *fakeAlerts) get(code string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.raised[code]
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	h := &harness{t: t, dir: dir, agent: &fakeAgent{}, launcher: &fakeLauncher{}, immich: newFakeImmich(),
		alerts: &fakeAlerts{raised: map[string]string{}}, online: true, maps: true,
		tm: jellyfin.TimeMachine{State: jellyfin.TMOK, Excluded: []string{}}}
	srv := httptest.NewServer(h.immich)
	t.Cleanup(srv.Close)
	h.cfg = &config.Config{StateDir: filepath.Join(dir, "state"), BindHost: "127.0.0.1", ImmichPort: 18706,
		PhotosPort: 12283, ContainerPath: filepath.Join(dir, "bin", "container")}
	h.svc = New(Options{
		Config: h.cfg, KV: &mapKV{m: map[string][]byte{}}, BaseURL: srv.URL, Agent: h.agent, Launcher: h.launcher,
		Alerts: h.alerts, TZ: "Europe/Paris",
		VolumeRoot: func(id string) (string, bool) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return filepath.Join(dir, "vol", id, "Snug Harbor"), h.online
		},
		Volume: func(id string) (model.Volume, bool) {
			return model.Volume{ID: id, Name: "Media", Kind: "external", State: "online", CapacityBytes: 4e12, FreeBytes: 3e12}, true
		},
		Restock: func(_ context.Context, id string) error {
			h.mu.Lock()
			h.restocks = append(h.restocks, id)
			h.mu.Unlock()
			return nil
		},
		LanURLs: func() []string { return []string{"http://harbor.local/", "http://192.168.1.20:8080/"} },
		MapStyle: func() (string, string, bool) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return "http://harbor.local/api/v1/maps/styles/light.json", "http://harbor.local/api/v1/maps/styles/dark.json", h.maps
		},
		TimeMachine: func(context.Context, []string) jellyfin.TimeMachine {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.tm
		},
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "/bin/chmod" {
				return nil, nil
			}
			return defaultRun(ctx, name, args...)
		},
	})
	return h
}

// imagesTar writes an OCI layout tar whose index names Immich's four images at version.
func imagesTar(t *testing.T, path, version string, names ...string) {
	t.Helper()
	if names == nil {
		names = []string{"ghcr.io/immich-app/immich-server:" + version, "ghcr.io/immich-app/immich-machine-learning:" + version,
			"ghcr.io/immich-app/postgres:14-vectorchord0.4.3-pgvectors0.2.0", "docker.io/valkey/valkey:9"}
	}
	var idx struct {
		Manifests []map[string]any `json:"manifests"`
	}
	for _, n := range names {
		idx.Manifests = append(idx.Manifests, map[string]any{"mediaType": "application/vnd.oci.image.index.v1+json",
			"annotations": map[string]string{"org.opencontainers.image.ref.name": n}})
	}
	b, _ := json.Marshal(idx)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "index.json", Mode: 0o644, Size: int64(len(b))})
	_, _ = tw.Write(b)
	_ = tw.Close()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) served(item, version, dir string) core.Served {
	v := version
	return core.Served{Item: nil, Dir: dir,
		Entry: &model.StockEntry{ID: "stk_" + item + "_" + version, ItemID: item, Version: &v, VolumeID: "vol_a"}}
}

func (h *harness) server(version string) core.Served {
	h.t.Helper()
	dir := filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "services", "immich", version)
	imagesTar(h.t, filepath.Join(dir, "images.tar"), "v"+version)
	return h.served(ServerItem, "v"+version, dir)
}

func (h *harness) vm() core.Served {
	h.t.Helper()
	dir := filepath.Join(h.dir, "vm")
	if err := os.MkdirAll(filepath.Join(dir, "kernel"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kernel", "vmlinux"), []byte("k"), 0o644); err != nil {
		h.t.Fatal(err)
	}
	imagesTar(h.t, filepath.Join(dir, "images.tar"), "", "ghcr.io/apple/containerization/vminit:0.21.1")
	return h.served(VMItem, "0.21.1", dir)
}

func (h *harness) installRuntime() {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(h.cfg.ContainerPath), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.cfg.ContainerPath, []byte("#!/bin/sh\necho 'container CLI version 1.7.1 (build: release, commit: a15b460)'\n"), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

// start stocks everything and runs Immich's setup.
func (h *harness) start(version string) {
	h.t.Helper()
	ctx := context.Background()
	h.installRuntime()
	rt := h.served(RuntimeItem, "1.7.1", filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "runtimes", "runtime-container"))
	rt.Files = []string{"container-1.7.1-installer-signed.pkg"}
	for _, sv := range []core.Served{rt, h.vm(), h.server(version)} {
		if err := h.svc.Activate(ctx, sv); err != nil {
			h.t.Fatal(err)
		}
	}
	h.svc.tick(ctx)
	if e := h.svc.setupErr; e != "" {
		h.t.Fatalf("setup: %s", e)
	}
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func isProblem(err error, code string) bool {
	var p *problem.Error
	return errors.As(err, &p) && p.Code == code
}

func TestStackAndSetup(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	// Stocked but no runtime: nothing is loaded, and Status says why.
	if err := h.svc.Activate(ctx, h.server("3.4.2")); err != nil {
		t.Fatal(err)
	}
	if st, reason := h.svc.SupervisorState(); st != "stopped" || reason != reasonNoRuntime {
		t.Fatalf("without the runtime: %s %q", st, reason)
	}
	if h.launcher.ensured != 0 || h.agent.current() != nil {
		t.Fatal("the agent was loaded without the runtime")
	}

	h.start("3.4.2")
	stack := h.agent.current()
	if stack == nil || h.launcher.ensured == 0 {
		t.Fatal("no stack sent to the agent")
	}
	names := []string{}
	for _, c := range stack.Containers {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{ValkeyName, PostgresName, MLName, ServerName}) {
		t.Fatalf("containers %v", names)
	}
	srv := stack.Containers[3]
	if len(srv.Publish) != 1 || srv.Publish[0] != "127.0.0.1:18706:2283" {
		t.Fatalf("server publishes %v; only 127.0.0.1:18706 should be published", srv.Publish)
	}
	for _, c := range stack.Containers[:3] {
		if len(c.Publish) != 0 {
			t.Errorf("%s publishes %v", c.Name, c.Publish)
		}
	}
	if stack.Kernel != filepath.Join(h.dir, "vm", "kernel", "vmlinux") || len(stack.Archives) != 2 {
		t.Fatalf("kernel %q, archives %+v", stack.Kernel, stack.Archives)
	}
	st := h.svc.state(ctx)
	if len(st.Secrets.DBPassword) < 32 || st.Secrets.DBPassword == st.Secrets.ValkeyPassword {
		t.Fatalf("secrets %+v", st.Secrets)
	}
	if !slices.Contains(stack.Containers[1].Env, "POSTGRES_PASSWORD="+st.Secrets.DBPassword) {
		t.Fatalf("postgres env %v", stack.Containers[1].Env)
	}
	lib := filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "Media", "Photos")
	if fi, err := os.Stat(lib); err != nil || !fi.IsDir() {
		t.Fatalf("photo library: %v", err)
	}

	// Setup: Snug Harbor's admin, an API key, the server settings and the map style.
	if pw := h.immich.admin[AdminEmail]; pw == "" || pw != st.AdminPassword || st.APIKey == "" || st.SetupAt == nil {
		t.Fatalf("setup state %+v, Immich admin %v", st, h.immich.admin)
	}
	cfg := h.immich.config
	if cfg["newVersionCheck"].(map[string]any)["enabled"] != false || cfg["user"].(map[string]any)["deleteDelay"] != float64(deleteDelayDays) {
		t.Fatalf("config %v", cfg)
	}
	if m := cfg["map"].(map[string]any); m["lightStyle"] != "http://harbor.local/api/v1/maps/styles/light.json" ||
		m["darkStyle"] != "http://harbor.local/api/v1/maps/styles/dark.json" {
		t.Fatalf("map %v", m)
	}
	// A style the admin set in Immich since is left alone.
	h.immich.mu.Lock()
	h.immich.config["map"].(map[string]any)["lightStyle"] = "https://example.com/style.json"
	h.immich.mu.Unlock()
	h.svc.ensureSetup(ctx)
	if got := h.immich.config["map"].(map[string]any)["lightStyle"]; got != "https://example.com/style.json" {
		t.Fatalf("the admin's map style was replaced with %v", got)
	}

	// A lost API key is replaced.
	h.immich.mu.Lock()
	h.immich.keys = map[string]bool{}
	h.immich.mu.Unlock()
	h.svc.ensureSetup(ctx)
	if h.svc.setupErr != "" || !h.immich.keys[h.svc.state(ctx).APIKey] {
		t.Fatalf("key not replaced: %s", h.svc.setupErr)
	}

	if s, _ := h.svc.SupervisorState(); s != "running" || !h.svc.Running() {
		t.Fatalf("state %s", s)
	}
	if err := h.svc.Health(ctx, h.server("3.4.2")); err != nil {
		t.Fatal(err)
	}
	if got := h.svc.ServerURLs(); !slices.Equal(got, []string{"http://harbor.local:12283", "http://192.168.1.20:12283"}) {
		t.Fatalf("server URLs %v", got)
	}

	// Stopping from Services holds until started again.
	if err := h.svc.Control(ctx, "stop"); err != nil || h.agent.current() != nil {
		t.Fatalf("stop: %v", err)
	}
	h.svc.tick(ctx)
	if h.agent.current() != nil {
		t.Fatal("tick restarted a stopped Immich")
	}
	if err := h.svc.Control(ctx, "start"); err != nil || h.agent.current() == nil {
		t.Fatalf("start: %v", err)
	}

	// The agent restarted without its stack: the next tick sends it again.
	h.agent.mu.Lock()
	h.agent.stack = nil
	h.agent.mu.Unlock()
	h.svc.tick(ctx)
	if h.agent.current() == nil {
		t.Fatal("stack not re-sent")
	}

	// The drive goes offline: the stack stops.
	h.mu.Lock()
	h.online = false
	h.mu.Unlock()
	h.svc.Refresh(ctx)
	if h.agent.current() != nil {
		t.Fatal("still running with the drive offline")
	}
	if ok, reason := h.svc.SectionState(ctx, nil); ok || reason != "volume_offline" {
		t.Fatalf("section %v %s", ok, reason)
	}

	// Unstocking unloads the agent.
	if err := h.svc.Deactivate(ctx, h.server("3.4.2")); err != nil {
		t.Fatal(err)
	}
	if h.launcher.remove == 0 {
		t.Fatal("agent not unloaded")
	}
}

func TestModelRevision(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.start("3.4.2")

	// Without models stocked, Immich's own default revision applies: don't pin a stale one.
	if got := mlRevision(h); got != "" {
		t.Fatalf("revision set with no models stocked: %q", got)
	}

	// The adapter records the revision that named the cache folders; it is what Immich must be told to read.
	dir := filepath.Join(h.dir, "models")
	writeModel(t, filepath.Join(dir, "clip", "ViT-B-32__openai"), "v3")
	sv := h.served(ModelsItem, "v3-abc", dir)
	sv.Entry.Internal.Meta = map[string]string{"revision": "v3"}
	if err := h.svc.Activate(ctx, sv); err != nil {
		t.Fatal(err)
	}
	if got := mlRevision(h); got != "v3" {
		t.Fatalf("revision %q; want the adapter's v3", got)
	}

	// An entry without the recorded revision falls back to the folder name the models carry.
	dir2 := filepath.Join(h.dir, "models2")
	writeModel(t, filepath.Join(dir2, "ocr", "PP-OCRv5_mobile"), "v4")
	if err := h.svc.Activate(ctx, h.served(ModelsItem, "v4-def", dir2)); err != nil {
		t.Fatal(err)
	}
	if got := mlRevision(h); got != "v4" {
		t.Fatalf("revision %q; want the folder's v4", got)
	}
}

// writeModel makes the stock layout of one model: <modelDir>/<revision>/model.onnx.
func writeModel(t *testing.T, modelDir, revision string) {
	t.Helper()
	dir := filepath.Join(modelDir, revision)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model.onnx"), []byte("m"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mlRevision returns the revision the machine-learning container was handed, or "".
func mlRevision(h *harness) string {
	st := h.agent.current()
	if st == nil {
		h.t.Fatal("no stack sent to the agent")
	}
	for _, e := range st.Containers[2].Env {
		if v, ok := strings.CutPrefix(e, "MACHINE_LEARNING_MODEL_REVISION="); ok {
			return v
		}
	}
	return ""
}

func TestWaitingForLogin(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.agent.login = true
	h.start("3.4.2")
	if st, reason := h.svc.SupervisorState(); st != "stopped" || reason != ReasonWaitingForLogin {
		t.Fatalf("state %s %q", st, reason)
	}
	if ok, reason := h.svc.SectionState(ctx, nil); ok || reason != "waiting_for_login" {
		t.Fatalf("section %v %s", ok, reason)
	}
	if h.svc.RuntimeState() != containers.StateWaitingForLogin {
		t.Fatal(h.svc.RuntimeState())
	}
	ctx2, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := h.svc.Health(ctx2, h.server("3.4.2")); err != nil {
		t.Fatalf("health while waiting for a login: %v", err)
	}
	if h.svc.state(ctx).SetupAt != nil {
		t.Fatal("setup ran while waiting for a login")
	}
}

func TestUpgradeBackupRollback(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.start("3.4.2")

	// Minor versions go ahead; a major one waits for approval.
	if why := h.svc.HoldUpgrade(h.server("3.5.0"), "v3.4.2", "v3.5.0"); why != "" {
		t.Fatalf("minor held: %s", why)
	}
	next := h.server("4.0.0")
	if why := h.svc.HoldUpgrade(next, "v3.4.2", "v4.0.0"); !strings.Contains(why, "major") {
		t.Fatalf("major not held: %q", why)
	}
	if h.alerts.get("media_upgrade_waiting") == "" {
		t.Fatal("no upgrade alert")
	}
	if err := h.svc.ApproveUpgrade(ctx, "v4.0.0"); err != nil || len(h.restocks) != 1 {
		t.Fatalf("approve: %v, restocks %v", err, h.restocks)
	}
	if why := h.svc.HoldUpgrade(next, "v3.4.2", "v4.0.0"); why != "" {
		t.Fatalf("still held after approval: %s", why)
	}

	// The switch dumps the database while it runs and copies the volume once stopped.
	if err := h.svc.Activate(ctx, next); err != nil {
		t.Fatal(err)
	}
	if len(h.agent.execs) != 1 || h.agent.execs[0].Container != PostgresName || h.agent.execs[0].Args[0] != "pg_dump" {
		t.Fatalf("execs %+v", h.agent.execs)
	}
	bdir := filepath.Join(h.cfg.ImmichBackupsDir(), "v3.4.2")
	for _, f := range []string{dumpFile, volumeFile} {
		if _, err := os.Stat(filepath.Join(bdir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if img := h.agent.current().Containers[3].Image; img != "ghcr.io/immich-app/immich-server:v4.0.0" {
		t.Fatalf("server image %s", img)
	}
	if s := h.svc.Status(ctx); s.Backup == nil || !s.Backup.CanRollBack || s.Backup.Dump == nil {
		t.Fatalf("backup status %+v", s.Backup)
	}

	// Rolling back restores the volume and runs the old images, which the runtime still has.
	h.immich.mu.Lock()
	h.immich.version = "3.4.2"
	h.immich.mu.Unlock()
	if err := h.svc.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.agent.restores) != 1 || !strings.HasPrefix(h.agent.restores[0], PGVolume+"=") {
		t.Fatalf("restores %v", h.agent.restores)
	}
	stack := h.agent.current()
	if stack == nil || stack.Containers[3].Image != "ghcr.io/immich-app/immich-server:v3.4.2" || len(stack.Archives) != 1 {
		t.Fatalf("after rollback %+v", stack)
	}
	if err := h.svc.Health(ctx, next); err != nil {
		t.Fatalf("health after rollback: %v", err)
	}
	if err := h.svc.Rollback(ctx); !isProblem(err, "media_rolled_back") {
		t.Fatalf("second rollback: %v", err)
	}
	if why := h.svc.HoldUpgrade(h.server("4.0.1"), "v4.0.0", "v4.0.1"); why == "" {
		t.Fatal("a new version isn't held after a rollback")
	}

	// Approving the stocked version again switches forward, restoring nothing: the 3.4.2 data is backed up again.
	h.immich.mu.Lock()
	h.immich.version = "4.0.0"
	h.immich.mu.Unlock()
	if err := h.svc.ApproveUpgrade(ctx, "v4.0.0"); err != nil {
		t.Fatal(err)
	}
	if st := h.svc.state(ctx); st.RolledBack != nil || st.DataVersion != "v4.0.0" {
		t.Fatalf("after approve: %+v", st)
	}
	if img := h.agent.current().Containers[3].Image; img != "ghcr.io/immich-app/immich-server:v4.0.0" {
		t.Fatalf("server image %s", img)
	}
}

func TestAccounts(t *testing.T) {
	for name, want := range map[string]string{"Sam Smith": "sam-smith@restock.local", "José-María": "jose-maria@restock.local",
		"  ": "person@restock.local", "O'Neil_2": "o-neil-2@restock.local"} {
		if got := Email(name); got != want {
			t.Errorf("Email(%q) = %q, want %q", name, got, want)
		}
	}

	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.svc.CreateAccount(ctx, "Sam", "pw"); !isProblem(err, "media_not_stocked") {
		t.Fatalf("before stocking: %v", err)
	}
	h.start("3.4.2")
	a, err := h.svc.CreateAccount(ctx, "Sam Smith", "pw1")
	if err != nil || a.Username != "sam-smith@restock.local" || h.immich.users[a.UserID].Password != "pw1" {
		t.Fatalf("create: %v %+v", err, a)
	}
	if _, err := h.svc.CreateAccount(ctx, "sam smith", "pw"); !isProblem(err, "account_exists") {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := h.svc.CreateAccount(ctx, "Admin", "pw"); !isProblem(err, "account_exists") {
		t.Fatalf("admin: %v", err)
	}
	if err := h.svc.SetPassword(ctx, a.UserID, "pw2"); err != nil || h.immich.users[a.UserID].Password != "pw2" {
		t.Fatalf("set password: %v", err)
	}
	if err := h.svc.DisableAccount(ctx, a.UserID); err != nil || !h.immich.users[a.UserID].Deleted {
		t.Fatalf("disable: %v", err)
	}
	// Adding them back restores the same account, with their photos.
	b, err := h.svc.CreateAccount(ctx, "Sam Smith", "pw3")
	if err != nil || b.UserID != a.UserID || h.immich.users[a.UserID].Deleted || h.immich.users[a.UserID].Password != "pw3" {
		t.Fatalf("restore: %v %+v", err, b)
	}
	if err := h.svc.SetPassword(ctx, "missing", "x"); !isProblem(err, "account_missing") {
		t.Fatalf("missing: %v", err)
	}
}

func TestBackupWarning(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.start("3.4.2")
	if h.alerts.get("media_not_backed_up") != "" {
		t.Fatal("warning while backed up")
	}
	lib, _ := h.svc.Library()
	if err := os.WriteFile(filepath.Join(lib, "IMG_0001.HEIC"), []byte("photo"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.svc.libraryUsage(lib)
	for i := 0; i < 100; i++ {
		if n, ok := h.svc.libraryUsage(lib); ok && n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.mu.Lock()
	h.tm = jellyfin.TimeMachine{State: jellyfin.TMNoDestination, Message: "No Time Machine", Excluded: []string{}}
	h.mu.Unlock()
	h.svc.mu.Lock()
	h.svc.tm = tmCache{}
	h.svc.mu.Unlock()
	h.svc.checkBackups(ctx)
	if got := h.alerts.get("media_not_backed_up"); got != "critical" {
		t.Fatalf("with photos and no Time Machine: %q", got)
	}
	if msg := h.svc.TimeMachineStatus(ctx).Message; !strings.Contains(msg, "photos") || strings.Contains(msg, "Jellyfin") {
		t.Fatalf("Time Machine message is about Jellyfin: %q", msg)
	}
}

func TestStatusContract(t *testing.T) {
	h := newHarness(t)
	mux := http.NewServeMux()
	h.svc.MountAdmin(mux, "/v1")
	contract := apitest.Admin(t)
	do := func(method, path, body string) (int, map[string]any) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if err := contract.Validate(method, strings.TrimPrefix(path, "/v1"), w.Code, w.Header().Get("Content-Type"), w.Body.Bytes()); err != nil {
			t.Error(err)
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if code, out := do("GET", "/v1/photos", ""); code != 200 || out["runtime"] != "" {
		t.Fatalf("before stocking: %d %v", code, out)
	}
	if code, _ := do("GET", "/v1/photos/admin", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("admin before setup: %d", code)
	}
	h.start("3.4.2")
	if code, out := do("GET", "/v1/photos", ""); code != 200 || out["state"] != "running" || out["setup"].(map[string]any)["done"] != true {
		t.Fatalf("running: %d %v", code, out)
	}
	if code, out := do("GET", "/v1/photos", ""); code != 200 || out["runtime_installed"] != "1.7.1" ||
		!strings.HasSuffix(fmt.Sprint(out["runtime_package"]), "/runtimes/runtime-container/container-1.7.1-installer-signed.pkg") {
		t.Fatalf("runtime: %d %v %v", code, out["runtime_installed"], out["runtime_package"])
	}
	if code, out := do("GET", "/v1/photos/admin", ""); code != 200 || out["username"] != AdminEmail {
		t.Fatalf("admin: %d %v", code, out)
	}
	if code, _ := do("POST", "/v1/photos/upgrade/approve", `{"version":"v9"}`); code != http.StatusConflict {
		t.Fatalf("approve nothing: %d", code)
	}
	if code, _ := do("POST", "/v1/photos/rollback", ""); code != http.StatusConflict {
		t.Fatalf("rollback without a backup: %d", code)
	}
}
