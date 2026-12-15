package github

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

type fakeGitHub struct {
	*httptest.Server
	mu       sync.Mutex
	pages    map[string][][]byte // repo -> pages of releases JSON
	files    map[string][]byte
	rateHits int
	limited  bool
}

func newFake(t *testing.T) *fakeGitHub {
	g := &fakeGitHub{pages: map[string][][]byte{}, files: map[string][]byte{}}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			if r.Header.Get("Accept") != "application/vnd.github+json" {
				http.Error(w, "bad accept", http.StatusBadRequest)
				return
			}
			if g.limited {
				g.rateHits++
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
				return
			}
			repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/releases")
			pages, ok := g.pages[repo]
			if !ok {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if page < 1 || page > len(pages) {
				w.Write([]byte("[]"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(pages[page-1])
			return
		}
		b, ok := g.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, r.URL.Path, time.Time{}, bytes.NewReader(b))
	}))
	t.Cleanup(g.Close)
	return g
}

func hexSHA(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestFirmwareRelease(t *testing.T) {
	g := newFake(t)
	zipBody := append([]byte("PK\x03\x04"), bytes.Repeat([]byte("z"), 200)...)
	jsonBody := []byte(`{"version":"2.5.7"}`)
	raw, _ := os.ReadFile("testdata/releases.json")
	s := strings.NewReplacer("{{base}}", g.URL, "{{size_zip}}", fmt.Sprint(len(zipBody)), "{{size_json}}", fmt.Sprint(len(jsonBody)),
		"{{size_beta}}", "5", "{{digest_zip}}", hexSHA(zipBody)).Replace(string(raw))
	g.pages["meshtastic/firmware"] = [][]byte{[]byte(s)}
	for _, n := range []string{"firmware-esp32-2.5.7.bbbbbbb.zip", "firmware-nrf52840-2.5.7.bbbbbbb.zip"} {
		g.files["/dl/v2.5.7/"+n] = zipBody
	}
	g.files["/dl/v2.5.7/firmware-2.5.7.bbbbbbb.json"] = jsonBody

	env := adaptertest.Env(t, g.Client())
	a := Adapter{API: g.URL}
	cfg := map[string]any{
		"repo":     "meshtastic/firmware",
		"assets":   []string{`^firmware-(esp32|esp32s3|nrf52840)-[0-9.]+\.[0-9a-f]+\.zip$`, `^firmware-[0-9.]+\.[0-9a-f]+\.json$`},
		"checksum": map[string]any{"kind": "none"},
	}
	req := adaptertest.Request(t, Name, cfg, nil)
	ctx := context.Background()
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "v2.5.7" || len(v.Files) != 3 || v.PublishedAt == nil || v.PublishedAt.Day() != 10 {
		t.Fatalf("%+v", v)
	}
	if v.Files[0].Checksum == nil || v.Files[0].Checksum.Value != hexSHA(zipBody) || v.Files[1].Checksum != nil {
		t.Fatalf("digests: %+v %+v", v.Files[0].Checksum, v.Files[1].Checksum)
	}
	sz, err := (AssetResolver{Check: a.Check}).Resolve(ctx, env, req, nil)
	if err != nil || sz.DownloadBytes != int64(2*len(zipBody)+len(jsonBody)) || len(sz.Files) != 3 {
		t.Fatalf("size %+v %v", sz, err)
	}

	v = adaptertest.Roundtrip(t, v)
	staging := t.TempDir()
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatal(err)
	}
	if err := a.Build(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(staging, "out"))
	if len(entries) != 3 {
		t.Fatalf("out = %v", entries)
	}

	cfg["include_prereleases"] = true
	g.files["/dl/v2.5.9-beta/firmware-esp32-2.5.9.def5678.zip"] = []byte("PK\x03\x04x")
	v, err = a.Check(ctx, env, adaptertest.Request(t, Name, cfg, nil))
	if err != nil || v.ID != "v2.5.9-beta" {
		t.Fatalf("prerelease: %+v %v", v, err)
	}
	cfg["tag_pattern"] = `^v2\.5\.7$`
	if v, err = a.Check(ctx, env, adaptertest.Request(t, Name, cfg, nil)); err != nil || v.ID != "v2.5.7" {
		t.Fatalf("tag_pattern: %+v %v", v, err)
	}

	// A wrong digest from the API fails the download.
	g.files["/dl/v2.5.7/firmware-esp32-2.5.7.bbbbbbb.zip"] = append([]byte("PK\x03\x04"), bytes.Repeat([]byte("Z"), 200)...)
	delete(cfg, "tag_pattern")
	cfg["include_prereleases"] = false
	req = adaptertest.Request(t, Name, cfg, nil)
	v, _ = a.Check(ctx, env, req)
	if err := a.Fetch(ctx, env, req, v, t.TempDir(), nil); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("err = %v", err)
	}
}

func tarGz(files map[string]string) []byte {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for n, b := range files {
		tw.WriteHeader(&tar.Header{Name: n, Mode: 0o755, Size: int64(len(b)), Typeflag: tar.TypeReg})
		tw.Write([]byte(b))
	}
	tw.Close()
	gw.Close()
	return buf.Bytes()
}

func TestSidecarUnpackAndPagination(t *testing.T) {
	g := newFake(t)
	body := tarGz(map[string]string{"uv-aarch64-apple-darwin/uv": "#!uv"})
	var drafts []Release
	for i := 0; i < perPage; i++ {
		drafts = append(drafts, Release{TagName: fmt.Sprintf("draft-%d", i), Draft: true})
	}
	p1, _ := json.Marshal(drafts)
	p2, _ := json.Marshal([]Release{{TagName: "0.9.1", Assets: []Asset{
		{Name: "uv-aarch64-apple-darwin.tar.gz", Size: int64(len(body)), BrowserDownloadURL: g.URL + "/dl/uv-aarch64-apple-darwin.tar.gz"},
		{Name: "uv-aarch64-apple-darwin.tar.gz.sha256", Size: 100, BrowserDownloadURL: g.URL + "/dl/uv-aarch64-apple-darwin.tar.gz.sha256"},
	}}})
	g.pages["astral-sh/uv"] = [][]byte{p1, p2}
	g.files["/dl/uv-aarch64-apple-darwin.tar.gz"] = body
	g.files["/dl/uv-aarch64-apple-darwin.tar.gz.sha256"] = []byte(hexSHA(body) + " *uv-aarch64-apple-darwin.tar.gz\n")
	env := adaptertest.Env(t, g.Client())
	a := Adapter{API: g.URL}
	req := adaptertest.Request(t, Name, map[string]any{
		"repo": "astral-sh/uv", "assets": []string{`^uv-aarch64-apple-darwin\.tar\.gz$`},
		"checksum": map[string]any{"kind": "sidecar", "algorithm": "sha256", "url_suffix": ".sha256", "pattern": `^(?P<hash>[0-9a-f]{64})`},
		"unpack":   "tar.gz",
	}, nil)
	ctx := context.Background()
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "0.9.1" || len(v.Files) != 1 || v.Files[0].Checksum.Value != hexSHA(body) {
		t.Fatalf("%+v", v)
	}
	staging := t.TempDir()
	for _, step := range []func() error{
		func() error { return a.Fetch(ctx, env, req, v, staging, nil) },
		func() error { return a.Verify(ctx, env, req, v, staging) },
		func() error { return a.Build(ctx, env, req, v, staging, nil) },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(staging, "out/uv-aarch64-apple-darwin/uv")); string(b) != "#!uv" {
		t.Fatalf("got %q", b)
	}
}

func TestErrors(t *testing.T) {
	g := newFake(t)
	g.pages["o/empty"] = [][]byte{[]byte(`[{"tag_name":"v1","assets":[{"name":"other.zip","size":1,"browser_download_url":"http://x/other.zip"}]}]`)}
	env := adaptertest.Env(t, g.Client())
	a := Adapter{API: g.URL}
	ctx := context.Background()
	if _, err := a.Check(ctx, env, adaptertest.Request(t, Name, map[string]any{"repo": "o/missing", "assets": []string{"x"}}, nil)); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("missing repo: %v", err)
	}
	if _, err := a.Check(ctx, env, adaptertest.Request(t, Name, map[string]any{"repo": "o/empty", "assets": []string{`\.apk$`}}, nil)); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("no asset: %v", err)
	}
	if _, err := a.Check(ctx, env, adaptertest.Request(t, Name, map[string]any{"repo": "../x", "assets": []string{"x"}}, nil)); err == nil {
		t.Fatal("bad repo accepted")
	}
	g.limited = true
	start := time.Now()
	_, err := a.Check(ctx, env, adaptertest.Request(t, Name, map[string]any{"repo": "o/empty", "assets": []string{"x"}}, nil))
	if err == nil || time.Since(start) > 5*time.Second || g.rateHits != 1 {
		t.Fatalf("rate limit: err=%v after %v, %d hits", err, time.Since(start), g.rateHits)
	}
}
