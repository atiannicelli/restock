package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// fakeJellyfin answers the part of Jellyfin's API harbord uses, under /media.
type fakeJellyfin struct {
	mu          sync.Mutex
	wizardDone  bool
	users       map[string]*fakeUser
	tokens      map[string]bool
	keys        []map[string]any
	folders     []virtualFolder
	pluginRepos bool
	triggersOff bool
	hwAccel     string
	nextID      int
	// items holds the item counts of libraries by id; others hold 3.
	items     map[string]int
	refreshes int
}

type fakeUser struct {
	ID, Name, Password string
	Policy             map[string]any
}

func newFakeJellyfin() *fakeJellyfin {
	return &fakeJellyfin{users: map[string]*fakeUser{}, tokens: map[string]bool{}, pluginRepos: true}
}

var tokenRE = regexp.MustCompile(`Token="([^"]+)"`)

func (f *fakeJellyfin) authed(r *http.Request) bool {
	m := tokenRE.FindStringSubmatch(r.Header.Get("Authorization"))
	return m != nil && f.tokens[m[1]]
}

func (f *fakeJellyfin) newUser(name, password string) *fakeUser {
	f.nextID++
	u := &fakeUser{ID: fmt.Sprintf("u%02d", f.nextID), Name: name, Password: password,
		Policy: map[string]any{"IsHidden": true, "IsDisabled": false, "IsAdministrator": false}}
	f.users[u.ID] = u
	return u
}

func (f *fakeJellyfin) userByName(name string) *fakeUser {
	for _, u := range f.users {
		if strings.EqualFold(u.Name, name) {
			return u
		}
	}
	return nil
}

func (u *fakeUser) json() map[string]any {
	return map[string]any{"Id": u.ID, "Name": u.Name, "Policy": u.Policy}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeJellyfin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path, ok := strings.CutPrefix(r.URL.Path, "/media")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	public := map[string]bool{"/health": true, "/System/Info/Public": true, "/Users/AuthenticateByName": true}
	if !public[path] && !strings.HasPrefix(path, "/Startup/") && !f.authed(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	route := r.Method + " " + path
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case route == "GET /health":
		_, _ = w.Write([]byte("Healthy"))
	case route == "GET /System/Info/Public":
		writeJSON(w, map[string]any{"Version": "12.4.0", "Id": "srv", "StartupWizardCompleted": f.wizardDone})
	case strings.HasPrefix(path, "/Startup/") && f.wizardDone:
		w.WriteHeader(http.StatusUnauthorized)
	case route == "GET /Startup/User":
		writeJSON(w, map[string]any{"Name": "root"})
	case route == "POST /Startup/User":
		f.newUser(body["Name"].(string), body["Password"].(string)).Policy["IsAdministrator"] = true
		w.WriteHeader(http.StatusNoContent)
	case route == "POST /Startup/Complete":
		f.wizardDone = true
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(route, "POST /Startup/"):
		w.WriteHeader(http.StatusNoContent)
	case route == "POST /Users/AuthenticateByName":
		u := f.userByName(body["Username"].(string))
		if u == nil || u.Password != body["Pw"] {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tok := fmt.Sprintf("session-%d", len(f.tokens))
		f.tokens[tok] = true
		writeJSON(w, map[string]any{"AccessToken": tok})
	case route == "GET /System/Info":
		writeJSON(w, map[string]any{"Version": "12.4.0"})
	case route == "POST /Auth/Keys":
		tok := fmt.Sprintf("key-%d", len(f.keys))
		f.tokens[tok] = true
		f.keys = append(f.keys, map[string]any{"AccessToken": tok, "AppName": r.URL.Query().Get("app"),
			"DateCreated": time.Now().UTC().Format(time.RFC3339Nano)})
		w.WriteHeader(http.StatusNoContent)
	case route == "GET /Auth/Keys":
		writeJSON(w, map[string]any{"Items": f.keys})
	case route == "GET /System/Configuration":
		repos := []any{}
		if f.pluginRepos {
			repos = append(repos, map[string]any{"Name": "Jellyfin Stable"})
		}
		writeJSON(w, map[string]any{"PluginRepositories": repos, "ServerName": "Snug Harbor"})
	case route == "POST /System/Configuration":
		f.pluginRepos = len(body["PluginRepositories"].([]any)) > 0
		w.WriteHeader(http.StatusNoContent)
	case route == "GET /ScheduledTasks":
		writeJSON(w, []any{map[string]any{"Id": "t1", "Key": "RefreshLibrary"}, map[string]any{"Id": "t2", "Key": "PluginUpdates"}})
	case route == "POST /ScheduledTasks/t2/Triggers":
		f.triggersOff = true
		w.WriteHeader(http.StatusNoContent)
	case route == "GET /System/Configuration/encoding":
		writeJSON(w, map[string]any{"HardwareAccelerationType": "none"})
	case route == "POST /System/Configuration/encoding":
		f.hwAccel, _ = body["HardwareAccelerationType"].(string)
		w.WriteHeader(http.StatusNoContent)
	case route == "GET /Library/VirtualFolders":
		writeJSON(w, f.folders)
	case route == "POST /Library/VirtualFolders":
		q := r.URL.Query()
		f.folders = append(f.folders, virtualFolder{Name: q.Get("name"), CollectionType: q.Get("collectionType"),
			Locations: q["paths"], SupplyID: "lib-" + q.Get("name")})
		w.WriteHeader(http.StatusNoContent)
	case route == "POST /Library/VirtualFolders/Paths":
		name, _ := body["Name"].(string)
		p, _ := body["PathInfo"].(map[string]any)["Path"].(string)
		for i := range f.folders {
			if f.folders[i].Name == name {
				f.folders[i].Locations = append(f.folders[i].Locations, p)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case route == "DELETE /Library/VirtualFolders/Paths":
		q := r.URL.Query()
		for i := range f.folders {
			if f.folders[i].Name == q.Get("name") {
				f.folders[i].Locations = slices.DeleteFunc(f.folders[i].Locations, func(l string) bool { return l == q.Get("path") })
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case route == "GET /Items":
		n, ok := f.items[r.URL.Query().Get("ParentId")]
		if !ok {
			n = 3
		}
		writeJSON(w, map[string]any{"TotalRecordCount": n})
	case route == "POST /Library/Refresh":
		f.refreshes++
		w.WriteHeader(http.StatusNoContent)
	case route == "GET /Users":
		out := []any{}
		for _, u := range f.users {
			out = append(out, u.json())
		}
		writeJSON(w, out)
	case route == "POST /Users/New":
		if f.userByName(body["Name"].(string)) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		pw, _ := body["Password"].(string)
		writeJSON(w, f.newUser(body["Name"].(string), pw).json())
	case len(parts) >= 2 && parts[0] == "Users" && f.users[parts[1]] == nil:
		w.WriteHeader(http.StatusNotFound)
	case len(parts) == 2 && r.Method == http.MethodGet && parts[0] == "Users":
		writeJSON(w, f.users[parts[1]].json())
	case len(parts) == 3 && r.Method == http.MethodPost && parts[2] == "Policy":
		f.users[parts[1]].Policy = body
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3 && r.Method == http.MethodPost && parts[2] == "Password":
		u := f.users[parts[1]]
		if reset, _ := body["ResetPassword"].(bool); reset {
			u.Password = ""
		} else {
			u.Password, _ = body["NewPw"].(string)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected "+route, http.StatusNotImplemented)
	}
}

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

type harness struct {
	t          *testing.T
	dir        string
	cfg        *config.Config
	fake       *fakeJellyfin
	svc        *Service
	sup        *supervisor.Supervisor
	mu         sync.Mutex
	online     bool
	tmutil     map[string]string
	resupplies []string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	fake := newFakeJellyfin()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := &config.Config{StateDir: filepath.Join(dir, "state"), LogDir: filepath.Join(dir, "logs"), BindHost: "127.0.0.1", JellyfinPort: 18704}
	sup := supervisor.New(cfg, nil, nil, nil, supervisor.Options{ProbeInterval: 50 * time.Millisecond, StartPoll: 10 * time.Millisecond, Grace: time.Second})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		sup.Shutdown(ctx)
	})
	h := &harness{t: t, dir: dir, cfg: cfg, fake: fake, sup: sup, online: true, tmutil: map[string]string{}}
	h.svc = New(Options{
		Config: cfg, Supervisor: sup, KV: &mapKV{m: map[string][]byte{}}, BaseURL: srv.URL,
		DockRoot: func(id string) (string, bool) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return filepath.Join(dir, "vol", id, "Snug Harbor"), h.online
		},
		Dock: func(id string) (model.Dock, bool) {
			return model.Dock{ID: id, Name: "Media", Kind: "external", State: "online", CapacityBytes: 4e12, FreeBytes: 3e12}, true
		},
		Resupply: func(_ context.Context, id string) error {
			h.mu.Lock()
			h.resupplies = append(h.resupplies, id)
			h.mu.Unlock()
			return nil
		},
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "/usr/bin/tmutil" {
				h.mu.Lock()
				defer h.mu.Unlock()
				out, ok := h.tmutil[strings.Join(args, " ")]
				if !ok {
					return nil, errors.New("exit status 1")
				}
				return []byte(out), nil
			}
			return defaultRun(ctx, name, args...)
		},
	})
	return h
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// server makes a stowed jellyfin version folder whose binary is a script that sleeps.
func (h *harness) server(version string) core.Served {
	h.t.Helper()
	dir := filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "services", "jellyfin", version)
	if err := os.MkdirAll(filepath.Join(dir, "jellyfin", "jellyfin-web"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "jellyfin", "jellyfin"), []byte("#!/bin/sh\nexec sleep 300\n"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	return core.Served{
		Entry: &model.StoreEntry{ID: "stk_jf" + strings.ReplaceAll(version, ".", ""), SupplyID: ServerItem, State: model.StoreReady,
			Version: &version, DockID: "vol_a"},
		Item: &manifest.Supply{ID: ServerItem, Serve: manifest.Serve{Service: ServiceID}},
		Dir:  dir,
	}
}

func (h *harness) ffmpeg() core.Served {
	h.t.Helper()
	dir := filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "runtime", FFmpegItem, "8.1.3-2")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	v := "8.1.3-2"
	return core.Served{
		Entry: &model.StoreEntry{ID: "stk_ff", SupplyID: FFmpegItem, State: model.StoreReady, Version: &v, DockID: "vol_a"},
		Item:  &manifest.Supply{ID: FFmpegItem, Serve: manifest.Serve{Service: ServiceID}},
		Dir:   dir,
	}
}

func (h *harness) waitState(want string) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for h.svc.proc.State() != want {
		if time.Now().After(deadline) {
			r := ""
			if p := h.svc.proc.Status().StateReason; p != nil {
				r = *p
			}
			h.t.Fatalf("state = %s (%s), want %s", h.svc.proc.State(), r, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// start stows FFmpeg and the server, waits for it to run, and completes setup.
func (h *harness) start() {
	h.t.Helper()
	ctx := context.Background()
	if err := h.svc.Activate(ctx, h.ffmpeg()); err != nil {
		h.t.Fatal(err)
	}
	if err := h.svc.Activate(ctx, h.server("12.4")); err != nil {
		h.t.Fatal(err)
	}
	h.waitState(supervisor.Running)
	h.svc.ensureSetup(ctx)
	if e := h.svc.state(ctx); h.svc.setupErr != "" || e.SetupAt == nil {
		h.t.Fatalf("setup didn't finish: %s", h.svc.setupErr)
	}
}

func TestRunsOnlyWithFFmpegAndDrive(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.svc.Activate(ctx, h.server("12.4")); err != nil {
		t.Fatal(err)
	}
	h.waitState(supervisor.Unavailable)
	if r := h.svc.proc.Status().StateReason; r == nil || *r != reasonNoFFmpeg {
		t.Fatalf("reason = %v, want %q", r, reasonNoFFmpeg)
	}
	if err := h.svc.Activate(ctx, h.ffmpeg()); err != nil {
		t.Fatal(err)
	}
	h.waitState(supervisor.Running)

	media := filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "Media")
	for _, f := range []string{"Movies", "TV", "Music", "Audiobooks"} {
		if !dirExists(filepath.Join(media, f)) {
			t.Errorf("no %s folder", f)
		}
	}
	if !dirExists(filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "cache", "jellyfin")) {
		t.Error("no cache folder on the media drive")
	}
	xml, err := os.ReadFile(filepath.Join(h.cfg.JellyfinDir(), "config", "network.xml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<BaseUrl>/media</BaseUrl>", "<InternalHttpPort>18704</InternalHttpPort>",
		"<KnownProxies>\n    <string>127.0.0.1</string>", "<EnableUPnP>false</EnableUPnP>", "<AutoDiscovery>false</AutoDiscovery>"} {
		if !strings.Contains(string(xml), want) {
			t.Errorf("network.xml lacks %q", want)
		}
	}

	h.mu.Lock()
	h.online = false
	h.mu.Unlock()
	h.svc.Refresh(ctx)
	h.waitState(supervisor.Stopped)
	if _, ok := h.svc.MediaDir(); ok {
		t.Error("MediaDir is available with the drive offline")
	}
}

func TestSetup(t *testing.T) {
	h := newHarness(t)
	h.start()
	ctx := context.Background()
	f := h.fake
	st := h.svc.state(ctx)
	admin := f.userByName(adminUser)
	switch {
	case !f.wizardDone:
		t.Fatal("the wizard isn't complete")
	case admin == nil || admin.Password == "" || admin.Password != st.AdminPassword:
		t.Fatalf("admin = %+v, stored password %q", admin, st.AdminPassword)
	case st.APIKey == "" || !f.tokens[st.APIKey]:
		t.Fatalf("api key %q isn't one of Jellyfin's", st.APIKey)
	case f.pluginRepos || !f.triggersOff:
		t.Fatalf("plugin repos %v, plugin update triggers off %v", f.pluginRepos, f.triggersOff)
	case f.hwAccel != "videotoolbox":
		t.Fatalf("hardware acceleration = %q", f.hwAccel)
	}
	media := filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "Media")
	want := map[string]string{"Movies": "movies", "TV": "tvshows", "Music": "music", "Audiobooks": "books"}
	if len(f.folders) != len(want) {
		t.Fatalf("libraries = %+v", f.folders)
	}
	for _, lib := range f.folders {
		if want[lib.Name] != lib.CollectionType || !slices.Equal(lib.Locations, []string{filepath.Join(media, lib.Name)}) {
			t.Errorf("library %+v", lib)
		}
	}
	hh := f.userByName(householdName)
	if hh == nil || hh.Password != "" || hh.Policy["IsHidden"] != false || hh.Policy["IsAdministrator"] != false ||
		hh.Policy["EnableContentDeletion"] != false {
		t.Fatalf("household = %+v", hh)
	}

	// Setup is safe to run again, and a deleted library stays deleted.
	f.mu.Lock()
	f.folders = slices.DeleteFunc(f.folders, func(v virtualFolder) bool { return v.Name == "Audiobooks" })
	nUsers := len(f.users)
	f.mu.Unlock()
	h.svc.ensureSetup(ctx)
	if h.svc.setupErr != "" || len(f.folders) != 3 || len(f.users) != nUsers {
		t.Fatalf("second setup: err %q, %d libraries, %d users", h.svc.setupErr, len(f.folders), len(f.users))
	}

	// A lost API key is replaced by signing in again.
	f.mu.Lock()
	delete(f.tokens, st.APIKey)
	f.mu.Unlock()
	h.svc.ensureSetup(ctx)
	if next := h.svc.state(ctx).APIKey; h.svc.setupErr != "" || next == st.APIKey || !f.tokens[next] {
		t.Fatalf("new api key %q, err %q", next, h.svc.setupErr)
	}
}

func TestScansFilesAddedToEmptyLibraries(t *testing.T) {
	h := newHarness(t)
	h.start()
	ctx := context.Background()
	f := h.fake
	f.mu.Lock()
	f.items = map[string]int{"lib-Movies": 0, "lib-TV": 0}
	f.mu.Unlock()
	movies := filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "Media", "Movies")
	write := func(name, data string) {
		t.Helper()
		p := filepath.Join(movies, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rounds := func(n, want int) {
		t.Helper()
		for range n {
			h.svc.scanNewFiles(ctx)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.refreshes != want {
			t.Fatalf("%d scans, want %d", f.refreshes, want)
		}
	}

	write(".DS_Store", "x")
	rounds(2, 0)

	// A film still being copied waits for the copy to finish.
	write("Film (2026)/Film (2026).mkv", "part")
	rounds(1, 0)
	write("Film (2026)/Film (2026).mkv", "partial copy")
	rounds(1, 0)
	rounds(1, 1)
	// The same files don't cause another scan, even if Jellyfin finds nothing in them.
	rounds(2, 1)

	// Once Jellyfin has found something, it watches the folder itself.
	f.mu.Lock()
	f.items["lib-Movies"] = 1
	f.mu.Unlock()
	write("Other (2025)/Other (2025).mkv", "film")
	rounds(2, 1)
}

func TestLibrariesFollowTheMediaDrive(t *testing.T) {
	h := newHarness(t)
	h.start()
	ctx := context.Background()
	old := filepath.Join(h.dir, "vol", "vol_a", "Snug Harbor", "Media")
	sv := h.server("12.4")
	sv.Entry.DockID = "vol_b"
	if err := h.svc.Activate(ctx, sv); err != nil {
		t.Fatal(err)
	}
	h.waitState(supervisor.Running)
	h.svc.ensureSetup(ctx)
	if h.svc.setupErr != "" {
		t.Fatal(h.svc.setupErr)
	}
	moved := filepath.Join(h.dir, "vol", "vol_b", "Snug Harbor", "Media")
	for _, lib := range h.fake.folders {
		if !slices.Equal(lib.Locations, []string{filepath.Join(moved, lib.Name)}) {
			t.Errorf("library %s points at %v, want only %s", lib.Name, lib.Locations, moved)
		}
	}
	if !dirExists(filepath.Join(old, "Movies")) {
		t.Error("the old media folders were removed; Snug Harbor never moves or deletes media")
	}
}

func TestPeople(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, _, err := h.svc.AddPerson(ctx, "Sam"); !isProblem(err, "media_not_stowed") {
		t.Fatalf("add before anything is stowed: %v", err)
	}
	h.start()
	f := h.fake

	p, pw, err := h.svc.AddPerson(ctx, "  Sam   Smith ")
	if err != nil {
		t.Fatal(err)
	}
	u := f.userByName("Sam Smith")
	if u == nil || u.Password != pw || len(pw) != 14 || p.Accounts.Jellyfin.UserID != u.ID || !strings.HasPrefix(p.ID, "per_") {
		t.Fatalf("person %+v, password %q, user %+v", p, pw, u)
	}
	for name, code := range map[string]string{"sam smith": "person_exists", "household": "person_exists", "": "invalid_params"} {
		if _, _, err := h.svc.AddPerson(ctx, name); !isProblem(err, code) {
			t.Errorf("add %q: %v, want %s", name, err, code)
		}
	}
	f.mu.Lock()
	f.newUser("Alex", "x")
	f.mu.Unlock()
	if _, _, err := h.svc.AddPerson(ctx, "Alex"); !isProblem(err, "account_exists") {
		t.Errorf("add over an existing Jellyfin account: %v", err)
	}

	_, pw2, err := h.svc.ResetPassword(ctx, p.ID)
	if err != nil || pw2 == pw || u.Password != pw2 {
		t.Fatalf("reset: %v, password %q, Jellyfin has %q", err, pw2, u.Password)
	}

	if err := h.svc.RemovePerson(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if u.Policy["IsDisabled"] != true {
		t.Fatal("removing a person didn't disable their account")
	}
	if ps, _ := h.svc.People(ctx); len(ps) != 0 {
		t.Fatalf("people = %+v", ps)
	}
	// Adding them back enables the same account, keeping their logbook.
	p2, pw3, err := h.svc.AddPerson(ctx, "Sam Smith")
	if err != nil || p2.Accounts.Jellyfin.UserID != u.ID || u.Policy["IsDisabled"] != false || u.Password != pw3 {
		t.Fatalf("add again: %v, %+v, user %+v", err, p2, u)
	}
	if err := h.svc.RemovePerson(ctx, "per_missing"); !isProblem(err, "not_found") {
		t.Fatalf("remove unknown: %v", err)
	}
}

func TestAdminAPI(t *testing.T) {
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
	h.svc.Refresh(context.Background())
	if code, out := do("GET", "/v1/media", ""); code != 200 || out["state"] != supervisor.Unavailable || out["state_reason"] != reasonNoServer {
		t.Fatalf("GET /media before stowing: %d %v", code, out)
	}
	if code, _ := do("GET", "/v1/media/admin", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("GET /media/admin before setup: %d", code)
	}
	h.start()
	code, out := do("GET", "/v1/media/admin", "")
	if code != 200 || out["username"] != adminUser || out["password"] != h.svc.state(context.Background()).AdminPassword {
		t.Fatalf("GET /media/admin: %d %v", code, out)
	}
	code, out = do("POST", "/v1/media/people", `{"name":"Kim"}`)
	if code != http.StatusCreated || out["password"] == "" || out["person"] == nil {
		t.Fatalf("POST /media/people: %d %v", code, out)
	}
	id := out["person"].(map[string]any)["id"].(string)
	if code, out := do("POST", "/v1/media/people", `{"name":"Kim","extra":1}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown field: %d %v", code, out)
	}
	if code, out := do("GET", "/v1/media/people", ""); code != 200 || len(out["people"].([]any)) != 1 {
		t.Fatalf("GET /media/people: %d %v", code, out)
	}
	if code, out := do("POST", "/v1/media/people/"+id+"/password", ""); code != 200 || out["password"] == "" {
		t.Fatalf("reset: %d %v", code, out)
	}
	if code, _ := do("DELETE", "/v1/media/people/"+id, ""); code != http.StatusNoContent {
		t.Fatalf("DELETE: %d", code)
	}
	code, out = do("GET", "/v1/media", "")
	if code != 200 || out["state"] != supervisor.Running || len(out["folders"].([]any)) != 4 || out["drive"] == nil ||
		len(out["libraries"].([]any)) != 4 {
		t.Fatalf("GET /media: %d %v", code, out)
	}
}

func TestPortalLibraries(t *testing.T) {
	h := newHarness(t)
	h.svc.lanURLs = func() []string { return []string{"http://harbor.local/", "http://192.168.1.20/"} }
	h.start()
	mux := http.NewServeMux()
	h.svc.MountPortal(mux, "/api/v1", func(context.Context) (bool, string, error) { return true, "", nil },
		func(section, reason string) error { return problem.New(503, "section_unavailable", reason) })
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/media", nil))
	if err := apitest.Portal(t).Validate("GET", "/media", w.Code, w.Header().Get("Content-Type"), w.Body.Bytes()); err != nil {
		t.Error(err)
	}
	var out struct {
		Libraries []struct {
			Title, Kind, URL string
			ItemCount        int `json:"item_count"`
		} `json:"libraries"`
		WebURL     string   `json:"web_url"`
		ServerURLs []string `json:"server_urls"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if out.WebURL != "/media/web/" || !slices.Equal(out.ServerURLs, []string{"http://harbor.local/media", "http://192.168.1.20/media"}) {
		t.Fatalf("urls: %+v", out)
	}
	kinds := map[string]string{}
	urls := map[string]string{}
	for _, l := range out.Libraries {
		kinds[l.Title] = l.Kind
		urls[l.Title] = l.URL
		if l.ItemCount != 3 {
			t.Errorf("library %+v", l)
		}
	}
	if kinds["Movies"] != "videos" || kinds["TV"] != "videos" || kinds["Music"] != "music" || kinds["Audiobooks"] != "books" {
		t.Fatalf("kinds = %v", kinds)
	}
	if urls["Movies"] != "/media/web/#/movies?topParentId=lib-Movies&collectionType=movies" ||
		urls["TV"] != "/media/web/#/tv?topParentId=lib-TV&collectionType=tvshows" ||
		urls["Audiobooks"] != "/media/web/#/books?topParentId=lib-Audiobooks&collectionType=books" {
		t.Fatalf("urls = %v", urls)
	}
}

func isProblem(err error, code string) bool {
	var pe *problem.Error
	return errors.As(err, &pe) && pe.Code == code
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func entry(sv core.Served) *serverEntry {
	bin, _ := findBinary(sv.Dir, "jellyfin")
	return &serverEntry{storeID: sv.Entry.ID, dir: sv.Dir, binary: bin, web: filepath.Join(filepath.Dir(bin), "jellyfin-web"),
		version: *sv.Entry.Version, dockID: sv.Entry.DockID}
}

func TestBackupAndRollback(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	db := filepath.Join(h.cfg.JellyfinDir(), "data", "jellyfin.db")
	v124, v125 := h.server("12.4"), h.server("12.5")
	if err := h.svc.Activate(ctx, v124); err != nil {
		t.Fatal(err)
	}
	writeFile(t, db, "12.4 data")
	writeFile(t, filepath.Join(h.cfg.JellyfinDir(), "log", "log.txt"), "not backed up")

	// Switching versions backs up the data and the server that ran it, then runs the new version.
	if err := h.svc.Activate(ctx, v125); err != nil {
		t.Fatal(err)
	}
	st := h.svc.state(ctx)
	if st.DataVersion != "12.5" || st.Backup == nil || st.Backup.Version != "12.4" || st.Backup.Server != "jellyfin/jellyfin" {
		t.Fatalf("state after switch: %+v %+v", st, st.Backup)
	}
	bk := filepath.Join(h.cfg.JellyfinBackupsDir(), "12.4")
	if readFile(t, filepath.Join(bk, "data", "jellyfin.db")) != "12.4 data" || dirExists(filepath.Join(bk, "log")) {
		t.Fatal("the backup doesn't hold the data, or holds the logs")
	}
	if _, _, ok := h.svc.backupServer("12.4"); !ok {
		t.Fatal("the backup has no runnable server")
	}
	// The pipeline deletes the previous version folder; the backup keeps its own copy.
	if err := os.RemoveAll(v124.Dir); err != nil {
		t.Fatal(err)
	}
	writeFile(t, db, "12.5 data")

	// A manual rollback restores the data and runs the backed-up server.
	if err := h.svc.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	st = h.svc.state(ctx)
	if readFile(t, db) != "12.4 data" || st.RolledBack == nil || st.RolledBack.From != "12.5" || st.RolledBack.To != "12.4" {
		t.Fatalf("after rollback: db %q, %+v", readFile(t, db), st.RolledBack)
	}
	if err := h.svc.Rollback(ctx); !isProblem(err, "media_rolled_back") {
		t.Fatalf("second rollback: %v", err)
	}
	// While rolled back, every version waits, and re-activating the stowed one changes nothing.
	if why := h.svc.HoldUpgrade(h.server("12.6"), "12.5", "12.6"); why == "" {
		t.Fatal("a minor upgrade went ahead while rolled back")
	}
	if err := h.svc.Activate(ctx, v125); err != nil || readFile(t, db) != "12.4 data" {
		t.Fatalf("re-activate while rolled back: %v, db %q", err, readFile(t, db))
	}

	// Approving the stowed version again backs up the rolled-back data, keeping the old server.
	if err := h.svc.ApproveUpgrade(ctx, "12.5"); err != nil {
		t.Fatal(err)
	}
	st = h.svc.state(ctx)
	if st.RolledBack != nil || st.DataVersion != "12.5" || st.Backup.Version != "12.4" || st.Backup.Server == "" {
		t.Fatalf("after approval: %+v %+v", st, st.Backup)
	}
	if _, _, ok := h.svc.backupServer("12.4"); !ok {
		t.Fatal("approval lost the backed-up server")
	}

	// The pipeline rolling back to the backed-up version restores its data.
	writeFile(t, db, "12.5 data, migrated")
	if err := h.svc.prepareData(ctx, entry(v125), entry(h.server("12.4"))); err != nil {
		t.Fatal(err)
	}
	if readFile(t, db) != "12.4 data" || h.svc.state(ctx).DataVersion != "12.4" {
		t.Fatalf("pipeline rollback: db %q", readFile(t, db))
	}

	// Only one backup is kept.
	writeFile(t, db, "12.4 data, later")
	if err := h.svc.prepareData(ctx, entry(h.server("12.4")), entry(h.server("12.6"))); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(h.cfg.JellyfinBackupsDir()); len(entries) != 1 || entries[0].Name() != "12.4" {
		t.Fatalf("backups = %v", entries)
	}
	if readFile(t, filepath.Join(bk, "data", "jellyfin.db")) != "12.4 data, later" {
		t.Fatal("the backup is stale")
	}
}

func TestRollbackNeedsBackup(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.svc.Rollback(ctx); !isProblem(err, "media_not_stowed") {
		t.Fatalf("rollback before stowing: %v", err)
	}
	if err := h.svc.Activate(ctx, h.server("12.4")); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Rollback(ctx); !isProblem(err, "media_no_backup") {
		t.Fatalf("rollback without a backup: %v", err)
	}
}

func TestMajorUpgradeWaitsForApproval(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if why := h.svc.HoldUpgrade(h.server("12.5"), "12.4", "12.5"); why != "" {
		t.Fatalf("minor upgrade held: %s", why)
	}
	if why := h.svc.HoldUpgrade(h.ffmpeg(), "8.1.3-2", "9.0.0-1"); why != "" {
		t.Fatalf("ffmpeg upgrade held: %s", why)
	}
	next := h.server("13.0")
	if why := h.svc.HoldUpgrade(next, "12.4", "13.0"); why == "" {
		t.Fatal("major upgrade went ahead")
	}
	if p := h.svc.state(ctx).Pending; p == nil || p.From != "12.4" || p.To != "13.0" || p.StoreID != next.Entry.ID {
		t.Fatalf("pending = %+v", p)
	}
	if err := h.svc.ApproveUpgrade(ctx, "14.0"); !isProblem(err, "media_no_upgrade") {
		t.Fatalf("approve the wrong version: %v", err)
	}
	if err := h.svc.ApproveUpgrade(ctx, "13.0"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.resupplies, []string{next.Entry.ID}) || h.svc.state(ctx).Pending != nil {
		t.Fatalf("resupplies = %v", h.resupplies)
	}
	if why := h.svc.HoldUpgrade(next, "12.4", "13.0"); why != "" {
		t.Fatalf("approved upgrade held: %s", why)
	}
	for v, want := range map[string]string{"10.11.3": "10.11", "v12.4.1": "12", "13": "13"} {
		if got := major(v); got != want {
			t.Errorf("major(%s) = %s, want %s", v, got, want)
		}
	}
}

func TestTimeMachine(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	dest := "<plist><dict><key>Destinations</key><array/></dict></plist>"
	cases := []struct {
		name   string
		tmutil map[string]string
		want   string
	}{
		{"tmutil fails", map[string]string{}, TMUnknown},
		{"no destination", map[string]string{"destinationinfo -X": "<plist><dict></dict></plist>"}, TMNoDestination},
		{"recent", map[string]string{"destinationinfo -X": dest,
			"latestbackup": "/Volumes/.timemachine/x/2026-12-09-210012.backup/2026-12-09-210012.backup"}, TMOK},
		{"stale", map[string]string{"destinationinfo -X": dest, "latestbackup": "/Volumes/TM/2026-11-01-080000.backup"}, TMStale},
		{"excluded", map[string]string{"destinationinfo -X": dest, "latestbackup": "2026-12-09-210012"}, TMExcluded},
		{"no backup yet", map[string]string{"destinationinfo -X": dest, "latestbackup": "Failed to mount backup destination"}, TMUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.svc.now = func() time.Time { return now }
			h.tmutil = c.tmutil
			if c.want == TMExcluded {
				h.tmutil["isexcluded "+h.cfg.JellyfinDir()] = "[Excluded]    " + h.cfg.JellyfinDir()
			}
			tm := h.svc.TimeMachineStatus(context.Background())
			if tm.State != c.want {
				t.Fatalf("state = %s (%s), want %s", tm.State, tm.Message, c.want)
			}
			if c.want == TMExcluded && !slices.Equal(tm.Excluded, []string{h.cfg.JellyfinDir()}) {
				t.Fatalf("excluded = %v", tm.Excluded)
			}
			if c.want != TMOK && tm.Message == "" {
				t.Fatal("no message")
			}
		})
	}
}

type fakePhotos struct {
	stowed   bool
	fail     error
	accounts map[string]string // user id → password
	disabled map[string]bool
}

func (f *fakePhotos) Stowed() bool { return f.stowed }

func (f *fakePhotos) CreateAccount(_ context.Context, name, password string) (Account, error) {
	if f.fail != nil {
		return Account{}, f.fail
	}
	id := fmt.Sprintf("im%d", len(f.accounts)+1)
	f.accounts[id] = password
	return Account{UserID: id, Username: strings.ToLower(name) + "@harbor.local"}, nil
}

func (f *fakePhotos) DisableAccount(_ context.Context, id string) error {
	f.disabled[id] = true
	return nil
}

func (f *fakePhotos) SetPassword(_ context.Context, id, password string) error {
	f.accounts[id] = password
	return nil
}

func TestPeopleWithPhotos(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	photos := &fakePhotos{stowed: true, accounts: map[string]string{}, disabled: map[string]bool{}}
	h.svc.SetPhotos(photos)

	// Only Immich is stowed: the person gets just an Immich account.
	p, pw, err := h.svc.AddPerson(ctx, "Sam")
	if err != nil || p.Accounts.Jellyfin != nil || p.Accounts.Immich == nil || photos.accounts[p.Accounts.Immich.UserID] != pw {
		t.Fatalf("add with only Immich: %v %+v", err, p)
	}

	// Once Jellyfin runs too, a reset creates the missing Jellyfin account with the same password as Immich's.
	h.start()
	p, pw, err = h.svc.ResetPassword(ctx, p.ID)
	if err != nil || p.Accounts.Jellyfin == nil || photos.accounts[p.Accounts.Immich.UserID] != pw {
		t.Fatalf("reset: %v %+v", err, p)
	}
	if u := h.fake.userByName("Sam"); u == nil || u.Password != pw {
		t.Fatalf("Jellyfin user %+v, want password %q", u, pw)
	}
	if ps, _ := h.svc.People(ctx); len(ps) != 1 || ps[0].Accounts.Jellyfin == nil {
		t.Fatalf("the new Jellyfin account wasn't saved: %+v", ps)
	}

	// If Immich fails, the Jellyfin account just created is disabled again and nobody is added.
	photos.fail = errors.New("immich is down")
	if _, _, err := h.svc.AddPerson(ctx, "Alex"); err == nil {
		t.Fatal("add succeeded with Immich failing")
	}
	if u := h.fake.userByName("Alex"); u == nil || u.Policy["IsDisabled"] != true {
		t.Fatalf("the Jellyfin account of a failed add is %+v, want disabled", u)
	}
	if ps, _ := h.svc.People(ctx); len(ps) != 1 {
		t.Fatalf("people = %+v", ps)
	}
	photos.fail = nil

	if err := h.svc.RemovePerson(ctx, p.ID); err != nil || !photos.disabled[p.Accounts.Immich.UserID] {
		t.Fatalf("remove: %v, Immich disabled %v", err, photos.disabled)
	}
}

func TestPeopleWithLearn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	photos := &fakePhotos{stowed: true, accounts: map[string]string{}, disabled: map[string]bool{}}
	learn := &fakePhotos{stowed: true, accounts: map[string]string{}, disabled: map[string]bool{}}
	h.svc.SetPhotos(photos)
	h.svc.SetLearn(learn)
	h.start()

	p, pw, err := h.svc.AddPerson(ctx, "Jordan")
	if err != nil || p.Accounts.Jellyfin == nil || p.Accounts.Immich == nil || p.Accounts.Kolibri == nil {
		t.Fatalf("add with all three apps: %v %+v", err, p)
	}
	if learn.accounts[p.Accounts.Kolibri.UserID] != pw {
		t.Fatalf("Kolibri password mismatch: got %q, want %q", learn.accounts[p.Accounts.Kolibri.UserID], pw)
	}

	// If Kolibri fails during AddPerson, both Jellyfin and Immich accounts are disabled again.
	learn.fail = errors.New("kolibri is down")
	if _, _, err := h.svc.AddPerson(ctx, "Taylor"); err == nil {
		t.Fatal("add succeeded with Kolibri failing")
	}
	if u := h.fake.userByName("Taylor"); u == nil || u.Policy["IsDisabled"] != true {
		t.Fatalf("Jellyfin account not rolled back: %+v", u)
	}
	if !photos.disabled["im2"] {
		t.Fatalf("Immich account not rolled back: %+v", photos.disabled)
	}
	learn.fail = nil

	// ResetPassword updates all three with one new password.
	p, pw2, err := h.svc.ResetPassword(ctx, p.ID)
	if err != nil || learn.accounts[p.Accounts.Kolibri.UserID] != pw2 || photos.accounts[p.Accounts.Immich.UserID] != pw2 {
		t.Fatalf("reset: %v %+v", err, p)
	}

	// RemovePerson disables Kolibri too.
	if err := h.svc.RemovePerson(ctx, p.ID); err != nil || !learn.disabled[p.Accounts.Kolibri.UserID] {
		t.Fatalf("remove: %v, Kolibri disabled %v", err, learn.disabled)
	}
}
