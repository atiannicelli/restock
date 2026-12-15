package kiwix

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

type fakeLibrary struct {
	*httptest.Server
	mu       sync.Mutex
	files    map[string][]byte // path -> content served at /mirror-a, and at the path unless in down
	down     map[string]bool
	noMeta4  map[string]bool
	badSum   map[string]bool
	queries  []string
	feedCode int
}

func newLibrary(t *testing.T) *fakeLibrary {
	feed, err := os.ReadFile("testdata/entries.xml")
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := os.ReadFile("testdata/template.meta4")
	if err != nil {
		t.Fatal(err)
	}
	l := &fakeLibrary{files: map[string][]byte{}, down: map[string]bool{}, noMeta4: map[string]bool{}, badSum: map[string]bool{}}
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		p := r.URL.Path
		switch {
		case p == "/catalog/v2/entries":
			if r.URL.Query().Get("count") != "-1" {
				http.Error(w, "count", http.StatusBadRequest)
				return
			}
			if l.feedCode != 0 {
				w.WriteHeader(l.feedCode)
				w.Write([]byte("<html>oops</html>"))
				return
			}
			l.queries = append(l.queries, r.URL.Query().Get("name"))
			w.Write(bytes.ReplaceAll(feed, []byte("{{base}}"), []byte(l.URL)))
		case strings.HasSuffix(p, ".meta4"):
			zp := strings.TrimSuffix(p, ".meta4")
			b, ok := l.files[zp]
			if !ok || l.noMeta4[zp] {
				http.NotFound(w, r)
				return
			}
			sum := sha256.Sum256(b)
			sha := hex.EncodeToString(sum[:])
			if l.badSum[zp] {
				sha = strings.Repeat("0", 64)
			}
			m := md5.Sum(b)
			out := strings.NewReplacer("{{base}}", l.URL, "{{path}}", zp, "{{name}}", path.Base(zp), "{{size}}", fmt.Sprint(len(b)),
				"{{sha256}}", sha, "{{md5}}", hex.EncodeToString(m[:])).Replace(string(tmpl))
			w.Header().Set("Content-Type", "application/metalink4+xml")
			w.Write([]byte(out))
		default:
			zp := strings.TrimPrefix(p, "/mirror-a")
			b, ok := l.files[zp]
			if !ok || (zp == p && l.down[zp]) {
				http.NotFound(w, r)
				return
			}
			http.ServeContent(w, r, zp, time.Time{}, bytes.NewReader(b))
		}
	}))
	t.Cleanup(l.Close)
	return l
}

func cfg(l *fakeLibrary, books ...Book) map[string]any {
	return map[string]any{"manifest_url": l.URL + "/catalog/v2/entries", "books": books}
}

func TestNewestBookAndPipeline(t *testing.T) {
	l := newLibrary(t)
	zim := adaptertest.FakeZIM(5000)
	l.files["/zim/wikipedia/wikipedia_en_100_mini_2026-11.zim"] = zim
	l.files["/zim/wikipedia/wikipedia_en_100_mini_2026-09.zim"] = adaptertest.FakeZIM(300)
	l.down["/zim/wikipedia/wikipedia_en_100_mini_2026-11.zim"] = true // only the mirror serves it
	env := adaptertest.Env(t, l.Client())
	req := adaptertest.Request(t, Name, cfg(l, Book{Name: "wikipedia_en_100", Flavour: "mini"}), nil)
	ctx := context.Background()
	a := Adapter{}
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "wikipedia_en_100_mini_2026-11" || len(v.Files) != 1 || v.PublishedAt == nil || v.PublishedAt.Month() != 11 {
		t.Fatalf("%+v", v)
	}
	f := v.Files[0]
	sum := sha256.Sum256(zim)
	if f.Name != "wikipedia_en_100_mini_2026-11.zim" || f.URL != l.URL+"/zim/wikipedia/wikipedia_en_100_mini_2026-11.zim" ||
		f.Bytes != int64(len(zim)) || f.Checksum == nil || f.Checksum.Algorithm != "sha256" || f.Checksum.Value != hex.EncodeToString(sum[:]) {
		t.Fatalf("file %+v %+v", f, f.Checksum)
	}
	if len(f.Mirrors) != 2 || !strings.Contains(f.Mirrors[0], "/mirror-a/") {
		t.Fatalf("mirrors %v", f.Mirrors)
	}
	sz, err := (LengthResolver{}).Resolve(ctx, env, req, nil)
	if err != nil || sz.DownloadBytes != int64(len(zim)) || sz.Accuracy != "exact" {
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
	got, _ := os.ReadFile(filepath.Join(staging, "out", f.Name))
	if !bytes.Equal(got, zim) {
		t.Fatal("output differs")
	}

	// A file that isn't a ZIM fails the format check even though the size and checksum match.
	l.mu.Lock()
	l.files["/zim/wikipedia/wikipedia_en_100_mini_2026-11.zim"] = bytes.Repeat([]byte("x"), 5000)
	l.mu.Unlock()
	v, _ = a.Check(ctx, env, req)
	staging = t.TempDir()
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); !errors.Is(err, core.ErrFormat) {
		t.Fatalf("verify: %v", err)
	}
}

func TestMultipleBooksAndFlavours(t *testing.T) {
	l := newLibrary(t)
	l.files["/zim/wikipedia/wikipedia_en_100_nopic_2026-12.zim"] = adaptertest.FakeZIM(400)
	l.files["/zim/devdocs/devdocs_en_go_2026-10.zim"] = adaptertest.FakeZIM(700)
	l.noMeta4["/zim/devdocs/devdocs_en_go_2026-10.zim"] = true
	env := adaptertest.Env(t, l.Client())
	req := adaptertest.Request(t, Name, cfg(l, Book{Name: "wikipedia_en_100", Flavour: "nopic"}, Book{Name: "devdocs_en_go"}), nil)
	ctx := context.Background()
	v, err := (Adapter{}).Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "wikipedia_en_100_nopic_2026-12+devdocs_en_go_2026-10" || len(v.Files) != 2 {
		t.Fatalf("%+v", v)
	}
	if v.Files[1].Bytes != -1 || v.Files[1].Checksum != nil {
		t.Fatalf("no metalink: %+v", v.Files[1])
	}
	if strings.Join(l.queries, ",") != "wikipedia_en_100,devdocs_en_go" {
		t.Fatalf("queries %v", l.queries)
	}
	sz, err := (LengthResolver{}).Resolve(ctx, env, req, adaptertest.Roundtrip(t, v))
	if err != nil || sz.DownloadBytes != 400+1024 || sz.Accuracy != "estimate" {
		t.Fatalf("size %+v %v", sz, err)
	}
	staging := t.TempDir()
	a := Adapter{}
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatal(err)
	}
}

func TestErrors(t *testing.T) {
	l := newLibrary(t)
	l.files["/zim/wikipedia/wikipedia_en_100_nopic_2026-12.zim"] = adaptertest.FakeZIM(400)
	l.badSum["/zim/wikipedia/wikipedia_en_100_nopic_2026-12.zim"] = true
	env := adaptertest.Env(t, l.Client())
	ctx := context.Background()
	a := Adapter{}

	for _, b := range []Book{{Name: "wikipedia_en_100", Flavour: "maxi"}, {Name: "wikipedia_en", Flavour: "mini"}} {
		if _, err := a.Check(ctx, env, adaptertest.Request(t, Name, cfg(l, b), nil)); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("%v: %v", b, err)
		}
	}
	req := adaptertest.Request(t, Name, cfg(l, Book{Name: "wikipedia_en_100", Flavour: "nopic"}), nil)
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Fetch(ctx, env, req, v, t.TempDir(), nil); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("bad checksum: %v", err)
	}
	if _, err := a.Check(ctx, env, adaptertest.Request(t, Name, map[string]any{"books": []Book{{Name: "a/b"}}}, nil)); err == nil {
		t.Fatal("bad name accepted")
	}
	l.mu.Lock()
	l.feedCode = http.StatusOK
	l.mu.Unlock()
	if _, err := a.Check(ctx, env, req); !errors.Is(err, core.ErrFormat) {
		t.Fatalf("html feed: %v", err)
	}
}
