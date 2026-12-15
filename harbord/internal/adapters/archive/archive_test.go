package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

type entry struct {
	name, body, link string
	dir              bool
}

func writeTarGz(t *testing.T, path string, entries []entry) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		switch {
		case e.dir:
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		case e.link != "":
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, e.link, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(e.body))
	}
	tw.Close()
	gw.Close()
	os.WriteFile(path, buf.Bytes(), 0o644)
}

func TestUnpackTarGz(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.tar.gz")
	writeTarGz(t, a, []entry{{name: "top/", dir: true}, {name: "top/bin/tool", body: "hi"}, {name: "top/link", link: "bin/tool"}})
	out := filepath.Join(dir, "out")
	if err := Unpack(context.Background(), a, "tar.gz", out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "top/bin/tool")); string(b) != "hi" {
		t.Fatalf("got %q", b)
	}
	if err := StripTopDir(out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "bin/tool")); string(b) != "hi" {
		t.Fatal("strip failed")
	}
}

func TestUnpackRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	cases := map[string][]entry{
		"dotdot":   {{name: "ok.txt", body: "x"}, {name: "../evil.txt", body: "x"}},
		"nested":   {{name: "a/../../evil.txt", body: "x"}},
		"absolute": {{name: "/tmp/evil.txt", body: "x"}},
		"symlink":  {{name: "esc", link: "/etc"}},
		"rel-link": {{name: "sub/esc", link: "../../outside"}},
	}
	for name, entries := range cases {
		a := filepath.Join(dir, name+".tar.gz")
		writeTarGz(t, a, entries)
		out := filepath.Join(dir, "out-"+name)
		err := Unpack(context.Background(), a, "tar.gz", out)
		if !errors.Is(err, core.ErrFormat) {
			t.Fatalf("%s: err = %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "evil.txt")); err == nil {
			t.Fatalf("%s: file escaped", name)
		}
	}
}

func TestUnpackCorrupt(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.tar.gz")
	os.WriteFile(a, []byte("\x1f\x8bnot really gzip"), 0o644)
	if err := Unpack(context.Background(), a, "tar.gz", filepath.Join(dir, "out")); !errors.Is(err, core.ErrFormat) {
		t.Fatalf("err = %v", err)
	}
	if err := Unpack(context.Background(), a, "rar", filepath.Join(dir, "out")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnpackZip(t *testing.T) {
	if !IsBSDTar() {
		t.Skip("tar is not bsdtar")
	}
	dir := t.TempDir()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("data/file.csv")
	w.Write([]byte("a,b\n"))
	zw.Close()
	a := filepath.Join(dir, "a.zip")
	os.WriteFile(a, buf.Bytes(), 0o644)
	out := filepath.Join(dir, "out")
	if err := Unpack(context.Background(), a, "zip", out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "data/file.csv")); string(b) != "a,b\n" {
		t.Fatalf("got %q", b)
	}

	buf.Reset()
	zw = zip.NewWriter(&buf)
	w, _ = zw.Create("../evil.txt")
	w.Write([]byte("x"))
	zw.Close()
	os.WriteFile(a, buf.Bytes(), 0o644)
	if err := Unpack(context.Background(), a, "zip", filepath.Join(dir, "out2")); !errors.Is(err, core.ErrFormat) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnpackTarXz(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	os.MkdirAll(filepath.Join(src, "jellyfin"), 0o755)
	os.WriteFile(filepath.Join(src, "jellyfin", "run"), []byte("ok"), 0o755)
	a := filepath.Join(dir, "a.tar.xz")
	if err := exec.Command(tarBin(), "-cJf", a, "-C", src, "jellyfin").Run(); err != nil {
		t.Skip("tar cannot write xz:", err)
	}
	out := filepath.Join(dir, "out")
	if err := Unpack(context.Background(), a, "tar.xz", out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "jellyfin/run")); string(b) != "ok" {
		t.Fatalf("got %q", b)
	}
}
