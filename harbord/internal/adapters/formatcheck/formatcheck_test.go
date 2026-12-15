package formatcheck

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	zim := adaptertest.FakeZIM(4096)
	cases := []struct {
		name string
		body []byte
		ok   bool
	}{
		{"good.zim", zim, true},
		{"truncated.zim", zim[:len(zim)-1], false},
		{"html.zim", []byte("<!DOCTYPE html><html>nope</html>"), false},
		{"app.apk", []byte("PK\x03\x04rest"), true},
		{"app.zip", []byte("<html><body>error</body></html>"), false},
		{"a.tar.xz", []byte{0xfd, '7', 'z', 'X', 'Z', 0, 1}, true},
		{"a.tar.gz", []byte("plain text"), false},
		{"book.pdf", []byte("%PDF-1.7\n"), true},
		{"index.json", []byte(`{"a":[1,2]}`), true},
		{"bad.json", []byte(`{"a":`), false},
		{"data.bin", []byte("<!doctype html>\n<title>404</title>"), false},
		{"data.bin", []byte("\x00\x01binary"), true},
		{"page.html", []byte("<html></html>"), true},
		{"tiles.pmtiles", []byte("not pmtiles"), false},
	}
	for _, c := range cases {
		p := filepath.Join(dir, c.name)
		os.WriteFile(p, c.body, 0o644)
		err := Check(context.Background(), p)
		if c.ok && err != nil {
			t.Errorf("%s: unexpected %v", c.name, err)
		}
		if !c.ok && !errors.Is(err, core.ErrFormat) {
			t.Errorf("%s: err = %v, want ErrFormat", c.name, err)
		}
	}
}

func TestReadZIMHeader(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.zim")
	os.WriteFile(p, adaptertest.FakeZIM(1000), 0o644)
	h, err := ReadZIMHeader(p)
	if err != nil {
		t.Fatal(err)
	}
	if h.Magic != ZIMMagic || h.MajorVersion != 6 || h.EntryCount == 0 {
		t.Fatalf("%+v", h)
	}
}
