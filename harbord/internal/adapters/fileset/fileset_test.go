package fileset

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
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

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func tarGz(t *testing.T, files map[string]string) []byte {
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

func serve(t *testing.T, files map[string][]byte) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, r.URL.Path, time.Time{}, bytes.NewReader(b))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchVerifyBuildPlain(t *testing.T) {
	zim := adaptertest.FakeZIM(5000)
	srv := serve(t, map[string][]byte{"/a.zim": zim})
	env := adaptertest.Env(t, srv.Client())
	v := &core.Version{ID: "1", Files: []core.RemoteFile{{Name: "a.zim", URL: srv.URL + "/a.zim", Bytes: int64(len(zim)),
		Checksum: &core.Checksum{Algorithm: "sha256", Value: sha(zim)}}}}
	staging := t.TempDir()
	var last int64
	if err := Fetch(context.Background(), env, v, staging, "none", func(d, total int64, _ string) { last = d }); err != nil {
		t.Fatal(err)
	}
	if last != int64(len(zim)) {
		t.Fatalf("progress %d", last)
	}
	if err := Verify(context.Background(), env, v, staging, "none"); err != nil {
		t.Fatal(err)
	}
	if err := Build(context.Background(), env, v, staging, "none", nil); err != nil {
		t.Fatal(err)
	}
	if Out(staging) != filepath.Join(staging, "out") {
		t.Fatal(Out(staging))
	}
	entries, _ := os.ReadDir(Out(staging))
	if len(entries) != 1 || entries[0].Name() != "a.zim" {
		t.Fatalf("out = %v", entries)
	}

	// Damage the file after download: the cached hash no longer applies (mtime changes) so Verify re-hashes.
	p := filepath.Join(staging, "out", "a.zim")
	bad := append([]byte(nil), zim...)
	bad[200] ^= 1
	os.WriteFile(p, bad, 0o644)
	if err := Verify(context.Background(), env, v, staging, "none"); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("err = %v", err)
	}
	// Right hash, wrong format.
	html := []byte("<!DOCTYPE html><html>" + strings.Repeat("x", 100) + "</html>")
	os.WriteFile(p, html, 0o644)
	v.Files[0].Checksum, v.Files[0].Bytes = nil, int64(len(html))
	if err := Verify(context.Background(), env, v, staging, "none"); !errors.Is(err, core.ErrFormat) {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchVerifyBuildUnpack(t *testing.T) {
	a := tarGz(t, map[string]string{"tool/bin/x": "one"})
	b := tarGz(t, map[string]string{"y.txt": "two"})
	srv := serve(t, map[string][]byte{"/a.tar.gz": a, "/b.tgz": b, "/notes.json": []byte(`{"ok":true}`)})
	env := adaptertest.Env(t, srv.Client())
	ctx := context.Background()

	single := &core.Version{ID: "1", Files: []core.RemoteFile{{Name: "a.tar.gz", URL: srv.URL + "/a.tar.gz", Bytes: -1}}}
	st := t.TempDir()
	for _, step := range []func() error{
		func() error { return Fetch(ctx, env, single, st, "tar.gz", nil) },
		func() error { return Verify(ctx, env, single, st, "tar.gz") },
		func() error { return Build(ctx, env, single, st, "tar.gz", nil) },
		func() error { return Build(ctx, env, single, st, "tar.gz", nil) }, // idempotent
		func() error { return Verify(ctx, env, single, st, "tar.gz") },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(st, "out/tool/bin/x")); string(got) != "one" {
		t.Fatalf("got %q", got)
	}
	if _, err := os.Stat(filepath.Join(st, "dl")); !os.IsNotExist(err) {
		t.Fatal("dl left behind")
	}

	multi := &core.Version{ID: "1", Files: []core.RemoteFile{
		{Name: "a.tar.gz", URL: srv.URL + "/a.tar.gz", Bytes: -1},
		{Name: "b.tgz", URL: srv.URL + "/b.tgz", Bytes: int64(len(b))},
		{Name: "notes.json", URL: srv.URL + "/notes.json", Bytes: -1},
	}}
	st = t.TempDir()
	if err := Fetch(ctx, env, multi, st, "tar.gz", nil); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, env, multi, st, "tar.gz"); err != nil {
		t.Fatal(err)
	}
	if err := Build(ctx, env, multi, st, "tar.gz", nil); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"a/tool/bin/x": "one", "b/y.txt": "two", "notes.json": `{"ok":true}`} {
		if got, _ := os.ReadFile(filepath.Join(st, "out", p)); string(got) != want {
			t.Errorf("%s = %q", p, got)
		}
	}
}

func TestFetchNotFound(t *testing.T) {
	srv := serve(t, nil)
	env := adaptertest.Env(t, srv.Client())
	v := &core.Version{ID: "1", Files: []core.RemoteFile{{Name: "x.zip", URL: srv.URL + "/x.zip", Bytes: -1}}}
	if err := Fetch(context.Background(), env, v, t.TempDir(), "zip", nil); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	v.Files[0].Name = "../escape.zip"
	if err := Fetch(context.Background(), env, v, t.TempDir(), "zip", nil); !errors.Is(err, core.ErrFormat) {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyChecksums(t *testing.T) {
	h1 := strings.Repeat("a", 64)
	h2 := strings.Repeat("b", 64)
	m5 := hex.EncodeToString(md5.New().Sum(nil))
	meta4 := `<?xml version="1.0" encoding="UTF-8"?>
<metalink xmlns="urn:ietf:params:xml:ns:metalink">
  <file name="x.zim">
    <size>1234</size>
    <hash type="md5">` + m5 + `</hash>
    <hash type="sha-256">` + h2 + `</hash>
    <url location="de" priority="2">https://m2.example/x.zim</url>
    <url location="fr" priority="1">https://m1.example/x.zim</url>
  </file>
</metalink>`
	srv := serve(t, map[string][]byte{
		"/app.apk.sha256":   []byte(h1 + "  app.apk\n"),
		"/multi.sha256":     []byte(h2 + "  other.apk\n" + h1 + " *app2.apk\n"),
		"/uv.tar.gz.sha256": []byte(h1 + " *uv.tar.gz"),
		"/x.zim.meta4":      []byte(meta4),
		"/short.bin.sha256": []byte("abc"),
	})
	env := adaptertest.Env(t, srv.Client())
	ctx := context.Background()

	files := []core.RemoteFile{{Name: "app.apk", URL: srv.URL + "/app.apk"}}
	if err := ApplyChecksums(ctx, env, files, &ChecksumConfig{Kind: "sidecar", URLSuffix: ".sha256"}, nil); err != nil || files[0].Checksum.Value != h1 {
		t.Fatalf("sidecar: %v %+v", err, files[0].Checksum)
	}
	files = []core.RemoteFile{{Name: "uv.tar.gz", URL: srv.URL + "/uv.tar.gz"}}
	if err := ApplyChecksums(ctx, env, files, &ChecksumConfig{Kind: "sidecar", URLSuffix: ".sha256", Pattern: `^(?P<hash>[0-9a-f]{64})`}, nil); err != nil || files[0].Checksum.Value != h1 {
		t.Fatalf("sidecar pattern: %v", err)
	}
	files = []core.RemoteFile{{Name: "app2.apk", URL: srv.URL + "/multi"}}
	if err := ApplyChecksums(ctx, env, files, &ChecksumConfig{Kind: "sidecar", URLSuffix: ".sha256"}, nil); err != nil || files[0].Checksum.Value != h1 {
		t.Fatalf("sidecar by name: %v %+v", err, files[0].Checksum)
	}
	files = []core.RemoteFile{{Name: "missing.bin", URL: srv.URL + "/missing.bin"}}
	if err := ApplyChecksums(ctx, env, files, &ChecksumConfig{Kind: "sidecar", URLSuffix: ".sha256"}, nil); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("missing sidecar: %v", err)
	}
	files = []core.RemoteFile{{Name: "short.bin", URL: srv.URL + "/short.bin"}}
	if err := ApplyChecksums(ctx, env, files, &ChecksumConfig{Kind: "sidecar", URLSuffix: ".sha256"}, nil); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("short sidecar: %v", err)
	}

	index := []byte(`<li>dm_spl_release_human_rx_part1.zip</li><p>MD5 checksum: 11111111111111111111111111111111</p>
<li>dm_spl_release_human_rx_part2.zip</li><p>MD5 checksum: 22222222222222222222222222222222</p>`)
	files = []core.RemoteFile{
		{Name: "dm_spl_release_human_rx_part2.zip", URL: "https://x/dm_spl_release_human_rx_part2.zip"},
		{Name: "dm_spl_release_human_rx_part1.zip", URL: "https://x/dm_spl_release_human_rx_part1.zip"},
	}
	cfg := &ChecksumConfig{Kind: "index", Algorithm: "md5", Pattern: `(?P<file>dm_spl_release_[a-z_]+part\d+\.zip)[\s\S]*?MD5 checksum:\s*(?P<hash>[0-9a-f]{32})`}
	if err := ApplyChecksums(ctx, env, files, cfg, index); err != nil {
		t.Fatal(err)
	}
	if files[0].Checksum.Value != strings.Repeat("2", 32) || files[1].Checksum.Value != strings.Repeat("1", 32) || files[0].Checksum.Algorithm != "md5" {
		t.Fatalf("index: %+v %+v", files[0].Checksum, files[1].Checksum)
	}

	files = []core.RemoteFile{{Name: "x.zim", URL: srv.URL + "/x.zim", Bytes: -1}}
	if err := ApplyChecksums(ctx, env, files, &ChecksumConfig{Kind: "meta4"}, nil); err != nil {
		t.Fatal(err)
	}
	f := files[0]
	if f.Bytes != 1234 || f.Checksum.Value != h2 || f.Checksum.Algorithm != "sha256" || len(f.Mirrors) != 2 || f.Mirrors[0] != "https://m1.example/x.zim" {
		t.Fatalf("meta4: %+v %+v", f, f.Checksum)
	}

	files = []core.RemoteFile{{Name: "r.tar.gz"}}
	if err := ApplyChecksums(ctx, env, files, &ChecksumConfig{Kind: "pinned", Value: h1}, nil); err != nil || files[0].Checksum.Value != h1 {
		t.Fatal(err)
	}
	if err := ApplyChecksums(ctx, env, files, &ChecksumConfig{Kind: "pinned", Algorithm: "md5", Value: h1}, nil); err == nil {
		t.Fatal("wrong-length pinned accepted")
	}
	files[0].Checksum = &core.Checksum{Algorithm: "sha256", Value: h2}
	if err := ApplyChecksums(ctx, env, files, &ChecksumConfig{Kind: "none"}, nil); err != nil || files[0].Checksum.Value != h2 {
		t.Fatal("none dropped a source digest")
	}
}

func TestCompareVersions(t *testing.T) {
	ordered := []string{"1.2", "1.9", "1.10", "1.10.1", "2", "2024-05", "2024-06", "2024-06-01"}
	for i := range ordered {
		for j := range ordered {
			want := sign(i - j)
			if got := CompareVersions(ordered[i], ordered[j]); got != want {
				t.Errorf("Compare(%q, %q) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
	if CompareVersions("3.40.1", "3.9.0") != 1 || CompareVersions("v1.0", "v1.0") != 0 {
		t.Fatal("natural compare")
	}
}

func TestSafeJoin(t *testing.T) {
	for _, bad := range []string{"", "..", "../x", "/etc/passwd", "a/../../x", "."} {
		if _, err := SafeJoin("/d", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if p, err := SafeJoin("/d", "a/b.pmtiles"); err != nil || p != "/d/a/b.pmtiles" {
		t.Fatal(p, err)
	}
}
