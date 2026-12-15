package containerimage

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
)

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

type fakeRegistry struct {
	srv       *httptest.Server
	blobs     map[string][]byte // digest -> body
	manifests map[string][]byte
	types     map[string]string
	ref       string
	tokens    int
}

func newRegistry(t *testing.T) *fakeRegistry {
	f := &fakeRegistry{blobs: map[string][]byte{}, manifests: map[string][]byte{}, types: map[string]string{}}
	layer := []byte("\x1f\x8b layer bytes")
	config := []byte(`{"architecture":"arm64","os":"linux"}`)
	f.blobs[digest(layer)] = layer
	f.blobs[digest(config)] = config
	m, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": OCIManifest,
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": digest(config), "size": len(config)},
		"layers": []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": digest(layer), "size": len(layer)}},
	})
	f.manifests[digest(m)] = m
	f.types[digest(m)] = OCIManifest
	idx, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": OCIIndex,
		"manifests": []any{
			map[string]any{"mediaType": OCIManifest, "digest": digest([]byte("amd64")), "size": 5, "platform": map[string]any{"architecture": "amd64", "os": "linux"}},
			map[string]any{"mediaType": OCIManifest, "digest": digest(m), "size": len(m), "platform": map[string]any{"architecture": "arm64", "os": "linux"}},
			map[string]any{"mediaType": OCIManifest, "digest": digest([]byte("att")), "size": 3, "platform": map[string]any{"architecture": "unknown", "os": "unknown"}},
		},
	})
	f.manifests[digest(idx)] = idx
	f.types[digest(idx)] = OCIIndex
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if r.URL.Query().Get("scope") != "repository:example/app:pull" {
				http.Error(w, "scope", http.StatusBadRequest)
				return
			}
			f.tokens++
			w.Write([]byte(`{"token":"tok"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+f.srv.URL+`/token",service="test",scope="repository:example/app:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		d := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/example/app/manifests/"):
			if !strings.Contains(r.Header.Get("Accept"), OCIIndex) {
				http.Error(w, "accept", http.StatusNotAcceptable)
				return
			}
			b, ok := f.manifests[d]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", f.types[d])
			w.Write(b)
		case strings.HasPrefix(r.URL.Path, "/v2/example/app/blobs/"):
			b, ok := f.blobs[d]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	f.ref = "ghcr.io/example/app:v1@" + digest(idx)
	old, oldRealm := registryBase, insecureRealm
	registryBase = func(Ref) string { return f.srv.URL }
	insecureRealm = true
	t.Cleanup(func() { registryBase, insecureRealm = old, oldRealm })
	return f
}

func kernelArchive(t *testing.T) []byte {
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	for _, e := range []struct{ name, body string }{{"./opt/other", "x"}, {"./opt/kata/vmlinux", "KERNEL"}} {
		tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(e.body))
	}
	tw.Close()
	var zb bytes.Buffer
	zw, err := zstd.NewWriter(&zb)
	if err != nil {
		t.Fatal(err)
	}
	zw.Write(tb.Bytes())
	zw.Close()
	return zb.Bytes()
}

func TestCheckFetchBuild(t *testing.T) {
	f := newRegistry(t)
	kz := kernelArchive(t)
	ks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("kernel host got a registry token")
		}
		w.Write(kz)
	}))
	defer ks.Close()
	env := adaptertest.Env(t, f.srv.Client())
	req := adaptertest.Request(t, Name, map[string]any{
		"images":  []string{f.ref},
		"version": "1.0",
		"kernel":  map[string]any{"url": ks.URL + "/k.tar.zst", "bytes": len(kz), "sha256": strings.TrimPrefix(digest(kz), "sha256:"), "member": "opt/kata/vmlinux"},
	}, nil)
	ctx := context.Background()
	a := Adapter{}
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "1.0" || len(v.Files) != 4 {
		t.Fatalf("version %s with %d files, want 1.0 with manifest, config, layer and kernel", v.ID, len(v.Files))
	}
	size, err := ManifestResolver{}.Resolve(ctx, env, req, v)
	if err != nil {
		t.Fatal(err)
	}
	var want int64
	for _, rf := range v.Files {
		want += rf.Bytes
	}
	if size.DownloadBytes != want || size.Accuracy != "exact" {
		t.Fatalf("size %+v, want %d exact", size, want)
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
	if _, err := os.Stat(filepath.Join(staging, "dl")); !os.IsNotExist(err) {
		t.Fatalf("downloads left behind: %v", err)
	}
	k, err := os.ReadFile(filepath.Join(staging, "out", "kernel", "vmlinux"))
	if err != nil || string(k) != "KERNEL" {
		t.Fatalf("kernel %q, %v", k, err)
	}
	entries := readTar(t, filepath.Join(staging, "out", ImagesFile))
	var idx struct {
		Manifests []Descriptor `json:"manifests"`
	}
	if err := json.Unmarshal(entries["index.json"], &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.Manifests) != 1 || idx.Manifests[0].Annotations["io.containerd.image.name"] != "ghcr.io/example/app:v1" || idx.Manifests[0].MediaType != OCIManifest {
		t.Fatalf("index %+v", idx.Manifests)
	}
	if names, err := ImageNames(filepath.Join(staging, "out", ImagesFile)); err != nil || len(names) != 1 || names[0] != "ghcr.io/example/app:v1" {
		t.Fatalf("ImageNames %v %v", names, err)
	}
	md := idx.Manifests[0].Digest
	if _, ok := entries["blobs/sha256/"+strings.TrimPrefix(md, "sha256:")]; !ok {
		t.Fatalf("platform manifest %s missing from the archive", md)
	}
	for d, b := range f.blobs {
		if !bytes.Equal(entries["blobs/sha256/"+strings.TrimPrefix(d, "sha256:")], b) {
			t.Fatalf("blob %s missing or wrong", d)
		}
	}
	if string(entries["oci-layout"]) != `{"imageLayoutVersion":"1.0.0"}` {
		t.Fatal("no oci-layout")
	}
	// Building again is a no-op.
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatal(err)
	}
	if err := a.Build(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRejects(t *testing.T) {
	f := newRegistry(t)
	env := adaptertest.Env(t, f.srv.Client())
	ctx := context.Background()
	wrong := strings.Replace(f.ref, "@sha256:", "@sha256:0", 1)
	wrong = wrong[:len(wrong)-1]
	for _, cfg := range []map[string]any{
		{"images": []string{"ghcr.io/example/app:v1"}},
		{"images": []string{f.ref}, "platform": "linux/amd64"},
		{"images": []string{wrong}},
	} {
		if _, err := (Adapter{}).Check(ctx, env, adaptertest.Request(t, Name, cfg, nil)); err == nil {
			t.Errorf("config %v: no error", cfg)
		}
	}
}

func TestParseRef(t *testing.T) {
	r, err := ParseRef("docker.io/valkey/valkey:9@sha256:" + strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	if r.Host() != "registry-1.docker.io" || r.Name() != "docker.io/valkey/valkey:9" || r.Repo != "valkey/valkey" {
		t.Fatalf("%+v", r)
	}
}

func readTar(t *testing.T, path string) map[string][]byte {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string][]byte{}
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = b
	}
}
