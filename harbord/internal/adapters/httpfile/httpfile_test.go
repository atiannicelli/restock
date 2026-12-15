package httpfile

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

func tarGz(files map[string]string) []byte {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for n, b := range files {
		tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg})
		tw.Write([]byte(b))
	}
	tw.Close()
	gw.Close()
	return buf.Bytes()
}

type server struct {
	*httptest.Server
	body    []byte
	etag    string
	noHEAD  bool
	lastMod time.Time
}

func newServer(t *testing.T, body []byte) *server {
	s := &server{body: body}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodHead && s.noHEAD {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if s.etag != "" {
			w.Header().Set("ETag", s.etag)
		}
		http.ServeContent(w, r, "f", s.lastMod, bytes.NewReader(s.body))
	}))
	t.Cleanup(s.Close)
	return s
}

func run(t *testing.T, env *core.Env, req core.Request, v *core.Version) (string, error) {
	t.Helper()
	a := Adapter{}
	staging := t.TempDir()
	ctx := context.Background()
	v = adaptertest.Roundtrip(t, v)
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		return "", err
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		return "", err
	}
	if err := a.Build(ctx, env, req, v, staging, nil); err != nil {
		return "", err
	}
	return filepath.Join(staging, "out"), nil
}

func TestPinnedTarball(t *testing.T) {
	body := tarGz(map[string]string{"kiwix-tools/kiwix-serve": "#!/bin/sh\n"})
	sum := sha256.Sum256(body)
	srv := newServer(t, body)
	env := adaptertest.Env(t, srv.Client())
	cfg := map[string]any{
		"url": srv.URL + "/kiwix-tools_macos-arm64-3.8.2.tar.gz", "bytes": len(body), "version": "3.8.2",
		"checksum": map[string]any{"kind": "pinned", "algorithm": "sha256", "value": hex.EncodeToString(sum[:])},
		"unpack":   "tar.gz",
	}
	req := adaptertest.Request(t, Name, cfg, nil)
	v, err := Adapter{}.Check(context.Background(), env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "3.8.2" || v.Files[0].Name != "kiwix-tools_macos-arm64-3.8.2.tar.gz" || v.Files[0].Bytes != int64(len(body)) || v.Files[0].Checksum == nil {
		t.Fatalf("%+v", v)
	}
	out, err := run(t, env, req, v)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "kiwix-tools/kiwix-serve")); string(b) != "#!/bin/sh\n" {
		t.Fatalf("got %q", b)
	}

	sz, err := PinnedResolver{}.Resolve(context.Background(), env, req, nil)
	if err != nil || sz.DownloadBytes != int64(len(body)) || sz.Accuracy != "exact" || len(sz.Files) != 1 {
		t.Fatalf("pinned: %+v %v", sz, err)
	}

	cfg["checksum"] = map[string]any{"kind": "pinned", "value": strings.Repeat("0", 64)}
	req = adaptertest.Request(t, Name, cfg, nil)
	v, _ = Adapter{}.Check(context.Background(), env, req)
	if _, err := run(t, env, req, v); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("err = %v", err)
	}
}

func TestVersionFromValidators(t *testing.T) {
	srv := newServer(t, bytes.Repeat([]byte("PK\x03\x04"), 100))
	srv.etag = `"abc123"`
	env := adaptertest.Env(t, srv.Client())
	req := adaptertest.Request(t, Name, map[string]any{"url": srv.URL + "/l_amat.zip", "checksum": map[string]any{"kind": "none"}}, nil)
	ctx := context.Background()
	v, err := Adapter{}.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "abc123" || v.Files[0].Bytes != 400 || v.Meta["etag"] != `"abc123"` {
		t.Fatalf("%+v", v)
	}
	srv.etag = ""
	srv.lastMod = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	v, err = Adapter{}.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "20260304T050607Z" || v.PublishedAt == nil || !v.PublishedAt.Equal(srv.lastMod) {
		t.Fatalf("%+v", v)
	}

	head, err := (HeadResolver{}).Resolve(ctx, env, req, nil)
	if err != nil || head.DownloadBytes != 400 {
		t.Fatalf("http-head: %+v %v", head, err)
	}
	srv.noHEAD = true
	if _, err := (Adapter{}).Check(ctx, env, req); err != nil {
		t.Fatalf("HEAD fallback: %v", err)
	}
	rng, err := (HeadResolver{RangeOnly: true}).Resolve(ctx, env, req, &core.Version{ID: "x", Files: []core.RemoteFile{{Name: "l_amat.zip", URL: srv.URL + "/l_amat.zip", Bytes: -1}}})
	if err != nil || rng.DownloadBytes != 400 {
		t.Fatalf("http-range: %+v %v", rng, err)
	}
}

func TestErrors(t *testing.T) {
	srv := newServer(t, []byte("x"))
	env := adaptertest.Env(t, srv.Client())
	ctx := context.Background()
	req := adaptertest.Request(t, Name, map[string]any{"url": srv.URL + "/missing"}, nil)
	if _, err := (Adapter{}).Check(ctx, env, req); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("404: %v", err)
	}
	offline := adaptertest.Env(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, core.ErrOffline })})
	req = adaptertest.Request(t, Name, map[string]any{"url": srv.URL + "/f"}, nil)
	if _, err := (Adapter{}).Check(ctx, offline, req); !errors.Is(err, core.ErrOffline) {
		t.Fatalf("offline: %v", err)
	}
	req = adaptertest.Request(t, Name, map[string]any{"url": srv.URL + "/f", "checksum": map[string]any{"kind": "sidecar", "url_suffix": ".sha256"}}, nil)
	srv.body = []byte("data")
	if _, err := (Adapter{}).Check(ctx, env, req); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("sidecar without a hash: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
