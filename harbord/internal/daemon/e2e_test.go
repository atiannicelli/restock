package daemon_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/daemon"
)

const e2eBody = "Boil water for one minute before drinking it.\n"

// origin stands in for the internet: it serves the item's file and counts every request it gets.
type origin struct {
	srv  *httptest.Server
	hits atomic.Int64
	mu   sync.Mutex
	log  []string
}

func newOrigin(t *testing.T) *origin {
	o := &origin{}
	modTime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	o.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.hits.Add(1)
		o.mu.Lock()
		o.log = append(o.log, r.Method+" "+r.URL.Path)
		o.mu.Unlock()
		switch r.URL.Path {
		case "/probe":
			w.WriteHeader(http.StatusNoContent)
		case "/data/water.txt":
			http.ServeContent(w, r, "water.txt", modTime, strings.NewReader(e2eBody))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(o.srv.Close)
	return o
}

func (o *origin) requests() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string{}, o.log...)
}

func (o *origin) reset() {
	o.hits.Store(0)
	o.mu.Lock()
	o.log = nil
	o.mu.Unlock()
}

func writeManifest(t *testing.T, dir, base string) {
	sum := sha256.Sum256([]byte(e2eBody))
	item := fmt.Sprintf(`schema_version: 1
id: e2e-water
title: Water safety card
summary: A one-line card about making water safe to drink.
category: survival
tags: [water]
phase: mvp
languages: [en]
homepage: %[1]s/
publisher: Snug Harbor tests
source:
  adapter: http-file
  config:
    url: %[1]s/data/water.txt
    checksum:
      kind: pinned
      algorithm: sha256
      value: %[2]s
variants:
- id: all
  title: The card
  tier: standard
  approx_bytes: %[3]d
default_variant: all
licence:
  spdx: CC0-1.0
  name: CC0 1.0
  url: https://creativecommons.org/publicdomain/zero/1.0/
attribution: Snug Harbor tests.
size:
  resolver: http-head
  accuracy: exact
  stored_ratio: 1
schedule:
  kind: interval
  every: P1D
serve:
  service: files
  section: files
storage:
  dir: files
`, base, hex.EncodeToString(sum[:]), len(e2eBody))
	if err := os.MkdirAll(filepath.Join(dir, "items"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "loadouts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "items", "e2e-water.yaml"), []byte(item), 0o644); err != nil {
		t.Fatal(err)
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func devConfig(t *testing.T, state, manifestDir string, o *origin, offline bool) *config.Config {
	args := []string{"--dev", "--state-dir", state, "--local-manifest", manifestDir,
		"--bundled-manifest", filepath.Join(state, "no-bundle"),
		"--manifest-url", o.srv.URL + "/catalog/", "--probe-url", o.srv.URL + "/probe",
		"--gateway-port", fmt.Sprint(freePort(t)), "--gateway-fallback-port", fmt.Sprint(freePort(t)),
		"--kiwix-port", fmt.Sprint(freePort(t)), "--ollama-port", fmt.Sprint(freePort(t)),
		"--jellyfin-port", fmt.Sprint(freePort(t))}
	if offline {
		args = append(args, "--offline")
	}
	cfg, err := config.Parse(args)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func startDaemon(t *testing.T, cfg *config.Config) *daemon.Daemon {
	d, err := daemon.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background()); err != nil {
		d.Stop()
		t.Fatalf("start: %v", err)
	}
	return d
}

func admin(t *testing.T, d *daemon.Daemon, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, "/v1"+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	d.AdminHandler().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func get(t *testing.T, url string) (int, string, http.Header) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

// TestDevModeStowAndServeOffline stows a tiny item in dev mode, serves it through the gateway, and checks that
// nothing leaves the Mac once it is stowed, including after a restart with the network gone.
func TestDevModeStowAndServeOffline(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end")
	}
	o := newOrigin(t)
	state, err := os.MkdirTemp("/tmp", "rsd-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })
	manifestDir := filepath.Join(state, "manifest-src")
	writeManifest(t, manifestDir, o.srv.URL)

	d := startDaemon(t, devConfig(t, state, manifestDir, o, false))
	stopped := false
	defer func() {
		if !stopped {
			d.Stop()
		}
	}()

	code, stowPlan := admin(t, d, http.MethodPost, "/stow_plans?wait=30", map[string]any{
		"changes": []any{map[string]any{"op": "add", "supply_id": "e2e-water"}},
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create stow plan: %d %v", code, stowPlan)
	}
	if stowPlan["status"] != "ready" {
		t.Fatalf("stow plan status %v, want ready: %v", stowPlan["status"], stowPlan)
	}
	totals, _ := stowPlan["totals"].(map[string]any)
	if totals == nil {
		t.Fatalf("stow plan has no totals: %v", stowPlan)
	}
	code, applied := admin(t, d, http.MethodPost, "/stow_plans/"+stowPlan["id"].(string)+"/apply", map[string]any{})
	if code != http.StatusAccepted {
		t.Fatalf("apply: %d %v", code, applied)
	}
	jobs, _ := applied["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("apply queued %d jobs, want 1: %v", len(jobs), applied)
	}
	job := jobs[0].(map[string]any)
	jobID, storeID := job["id"].(string), job["store_id"].(string)

	deadline := time.Now().Add(60 * time.Second)
	for {
		_, j := admin(t, d, http.MethodGet, "/jobs/"+jobID, nil)
		if j["state"] == "succeeded" {
			break
		}
		if j["state"] == "failed" || j["state"] == "cancelled" || time.Now().After(deadline) {
			t.Fatalf("job did not succeed: %v", j)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The job is saved as succeeded just before its entry is settled, so wait for the entry.
	var entry map[string]any
	for {
		_, entry = admin(t, d, http.MethodGet, "/stores/"+storeID, nil)
		if entry["state"] == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("entry state %v, want ready: %v", entry["state"], entry)
		}
		time.Sleep(50 * time.Millisecond)
	}

	if !containsReq(o.requests(), "GET /data/water.txt") {
		t.Fatalf("stowing never downloaded from the origin: %v", o.requests())
	}

	// Stowed: from here on the origin must not hear from the daemon again.
	o.reset()
	checkServed(t, d.GatewayURL(), storeID)
	if n := o.hits.Load(); n != 0 {
		t.Fatalf("serving made %d requests to the origin: %v", n, o.requests())
	}
	if ext := d.Guard().External(); len(ext) != 0 {
		t.Fatalf("daemon reached the internet: %v", ext)
	}

	// Restart with the network gone; the stores must still be served.
	d.Stop()
	stopped = true
	o.srv.Close()
	d2 := startDaemon(t, devConfig(t, state, manifestDir, o, true))
	defer d2.Stop()
	deadline = time.Now().Add(20 * time.Second)
	for {
		code, _, _ := get(t, d2.GatewayURL()+"/files/"+storeID+"/water.txt")
		if code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stow not served after an offline restart: %d", code)
		}
		time.Sleep(100 * time.Millisecond)
	}
	checkServed(t, d2.GatewayURL(), storeID)
	if n := o.hits.Load(); n != 0 {
		t.Fatalf("offline restart made %d requests to the origin: %v", n, o.requests())
	}
	if ext := d2.Guard().External(); len(ext) != 0 {
		t.Fatalf("daemon reached the internet: %v", ext)
	}
}

func checkServed(t *testing.T, gw, storeID string) {
	t.Helper()
	code, body, h := get(t, gw+"/files/"+storeID+"/water.txt")
	if code != http.StatusOK || body != e2eBody {
		t.Fatalf("GET /files/%s/water.txt: %d %q", storeID, code, body)
	}
	if h.Get("X-Frame-Options") != "DENY" {
		t.Errorf("X-Frame-Options = %q", h.Get("X-Frame-Options"))
	}
	code, body, _ = get(t, gw+"/api/v1/files")
	if code != http.StatusOK || !strings.Contains(body, storeID) || !strings.Contains(body, "water.txt") {
		t.Fatalf("GET /api/v1/files: %d %s", code, body)
	}
	code, body, _ = get(t, gw+"/api/v1/status")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/status: %d %s", code, body)
	}
	code, body, h = get(t, gw+"/")
	if code != http.StatusOK || !strings.Contains(h.Get("Content-Type"), "text/html") {
		t.Fatalf("GET /: %d %s", code, body)
	}
}

func containsReq(reqs []string, want string) bool {
	for _, r := range reqs {
		if r == want {
			return true
		}
	}
	return false
}
