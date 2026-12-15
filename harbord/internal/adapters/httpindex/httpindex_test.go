package httpindex

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

type fixture struct {
	*httptest.Server
	mu    sync.Mutex
	files map[string][]byte
	etags map[string]string
	mods  map[string]time.Time
	hits  map[string]int
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{files: map[string][]byte{}, etags: map[string]string{}, mods: map[string]time.Time{}, hits: map[string]int{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		b, ok := f.files[r.URL.Path]
		etag, mod := f.etags[r.URL.Path], f.mods[r.URL.Path]
		f.hits[r.Method+" "+r.URL.Path]++
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		http.ServeContent(w, r, r.URL.Path, mod, bytes.NewReader(b))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fixture) add(path string, b []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = b
}

func (f *fixture) addTestdata(t *testing.T, path, name string, repl map[string]string) {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(string(b), "{{base}}", f.URL)
	for k, v := range repl {
		s = strings.ReplaceAll(s, "{{"+k+"}}", v)
	}
	f.add(path, []byte(s))
}

func stores(t *testing.T, env *core.Env, req core.Request) (*core.Version, string) {
	t.Helper()
	ctx := context.Background()
	a := Adapter{}
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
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
	return v, filepath.Join(staging, "out")
}

func listDir(t *testing.T, dir string) []string {
	var out []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

func TestHTMLNewestWithSidecar(t *testing.T) {
	f := newFixture(t)
	f.addTestdata(t, "/release/kiwix-android/", "kiwix-android.html", nil)
	apk := append([]byte("PK\x03\x04"), bytes.Repeat([]byte("k"), 3000)...)
	sum := sha256.Sum256(apk)
	f.add("/release/kiwix-android/org.kiwix.kiwixmobile.standalone-3.10.0.apk", apk)
	f.add("/release/kiwix-android/org.kiwix.kiwixmobile.standalone-3.10.0.apk.sha256",
		[]byte(hex.EncodeToString(sum[:])+"  org.kiwix.kiwixmobile.standalone-3.10.0.apk\n"))
	env := adaptertest.Env(t, f.Client())
	req := adaptertest.Request(t, Name, map[string]any{
		"index_url":    f.URL + "/release/kiwix-android/",
		"format":       "html",
		"link_pattern": `org\.kiwix\.kiwixmobile\.standalone-(?P<version>\d+(\.\d+)+)\.apk$`,
		"select":       "newest",
		"checksum":     map[string]any{"kind": "sidecar", "algorithm": "sha256", "url_suffix": ".sha256"},
	}, nil)
	v, out := stores(t, env, req)
	if v.ID != "3.10.0" || len(v.Files) != 1 || v.Files[0].Checksum == nil || v.Files[0].Checksum.Value != hex.EncodeToString(sum[:]) {
		t.Fatalf("%+v", v)
	}
	if got := listDir(t, out); len(got) != 1 || got[0] != "org.kiwix.kiwixmobile.standalone-3.10.0.apk" {
		t.Fatalf("out = %v", got)
	}

	sz, err := (FieldResolver{}).Resolve(context.Background(), env, req, nil)
	if err != nil || sz.DownloadBytes != int64(len(apk)) {
		t.Fatalf("size %+v %v", sz, err)
	}

	// The sidecar disagrees with the file.
	f.add("/release/kiwix-android/org.kiwix.kiwixmobile.standalone-3.10.0.apk.sha256", []byte(strings.Repeat("0", 64)+"  x.apk\n"))
	ctx := context.Background()
	v, err = (Adapter{}).Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Adapter{}).Fetch(ctx, env, req, v, t.TempDir(), nil); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("err = %v", err)
	}
}

func TestHTMLAllLastModifiedIndexChecksum(t *testing.T) {
	f := newFixture(t)
	p1 := append([]byte("PK\x03\x04"), bytes.Repeat([]byte("1"), 500)...)
	p2 := append([]byte("PK\x03\x04"), bytes.Repeat([]byte("2"), 700)...)
	m1, m2 := md5.Sum(p1), md5.Sum(p2)
	f.addTestdata(t, "/dailymed/spl-resources-all-drug-labels.cfm", "dailymed.html",
		map[string]string{"md5_1": hex.EncodeToString(m1[:]), "md5_2": hex.EncodeToString(m2[:])})
	f.add("/public-release-files/dm_spl_release_human_rx_part1.zip", p1)
	f.add("/public-release-files/dm_spl_release_human_rx_part2.zip", p2)
	f.mods["/public-release-files/dm_spl_release_human_rx_part1.zip"] = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	f.mods["/public-release-files/dm_spl_release_human_rx_part2.zip"] = time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	env := adaptertest.Env(t, f.Client())
	req := adaptertest.Request(t, Name, map[string]any{
		"index_url":    f.URL + "/dailymed/spl-resources-all-drug-labels.cfm",
		"format":       "html",
		"link_pattern": "^" + regexp.QuoteMeta(f.URL) + `/public-release-files/dm_spl_release_human_rx_part\d+\.zip$`,
		"select":       "all",
		"version_from": "last_modified",
		"checksum": map[string]any{"kind": "index", "algorithm": "md5",
			"pattern": `(?P<file>dm_spl_release_[a-z_]+part\d+\.zip)[\s\S]*?MD5 checksum:\s*(?P<hash>[0-9a-f]{32})`},
	}, nil)
	v, out := stores(t, env, req)
	if v.ID != "20260105T000000Z" || len(v.Files) != 2 || v.Files[0].Bytes != int64(len(p1)) || v.Files[1].Checksum.Value != hex.EncodeToString(m2[:]) {
		t.Fatalf("%+v", v)
	}
	if got := listDir(t, out); len(got) != 2 {
		t.Fatalf("out = %v", got)
	}
}

func TestHTMLScriptLinksUnpack(t *testing.T) {
	if _, err := os.Stat("/usr/bin/tar"); err != nil {
		t.Skip("no /usr/bin/tar")
	}
	f := newFixture(t)
	f.addTestdata(t, "/download-datasets/", "usda.html", nil)
	f.add("/fdc-datasets/FoodData_Central_foundation_food_csv_2024-10-31.zip", zipOf(t, map[string]string{"food.csv": "id,name\n1,apple\n"}))
	env := adaptertest.Env(t, f.Client())
	req := adaptertest.Request(t, Name, map[string]any{
		"index_url":    f.URL + "/download-datasets/",
		"format":       "html",
		"link_pattern": `/fdc-datasets/FoodData_Central_foundation_food_csv_(?P<version>\d{4}-\d{2}-\d{2})\.zip$`,
		"checksum":     map[string]any{"kind": "none"},
		"unpack":       "zip",
	}, nil)
	v, out := stores(t, env, req)
	if v.ID != "2024-10-31" {
		t.Fatalf("%+v", v)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "food.csv")); string(b) != "id,name\n1,apple\n" {
		t.Fatalf("got %q (%v)", b, listDir(t, out))
	}
}

func TestJSONAllEtag(t *testing.T) {
	f := newFixture(t)
	f.addTestdata(t, "/api/v2/pages/", "openstax.json", nil)
	for i, n := range []string{"Biology2e-WEB.pdf", "Chemistry2e-WEB.pdf", "USHistory-WEB.pdf"} {
		f.add("/media/documents/"+n, []byte(fmt.Sprintf("%%PDF-1.7\n%s", strings.Repeat("x", 100*(i+1)))))
		f.etags["/media/documents/"+n] = fmt.Sprintf(`"%s-v1"`, n)
	}
	env := adaptertest.Env(t, f.Client())
	cfg := map[string]any{
		"index_url":    f.URL + "/api/v2/pages/?type=books.Book&limit=250",
		"format":       "json",
		"items_path":   "$.items[*]",
		"filter":       map[string]any{"book_state": "live"},
		"url_field":    "high_resolution_pdf_url",
		"key_field":    "meta.slug",
		"select":       "all",
		"include":      []string{"biology-2e", "chemistry-2e", "us-logbook", "nutrition"},
		"version_from": "etag",
		"checksum":     map[string]any{"kind": "none"},
	}
	req := adaptertest.Request(t, Name, cfg, nil)
	v, out := stores(t, env, req)
	if len(v.Files) != 2 || v.Files[0].Name != "Biology2e-WEB.pdf" || v.Files[1].Name != "Chemistry2e-WEB.pdf" || v.Files[0].Bytes != 109 {
		t.Fatalf("%+v", v.Files)
	}
	if got := listDir(t, out); len(got) != 2 {
		t.Fatalf("out = %v", got)
	}
	id1 := v.ID
	sz, err := (FieldResolver{}).Resolve(context.Background(), env, req, nil)
	if err != nil || sz.DownloadBytes != 109+209 || len(sz.Files) != 2 {
		t.Fatalf("size %+v %v", sz, err)
	}

	f.mu.Lock()
	f.etags["/media/documents/Chemistry2e-WEB.pdf"] = `"Chemistry2e-WEB.pdf-v2"`
	f.mu.Unlock()
	v2, err := (Adapter{}).Check(context.Background(), env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v2.ID == id1 || v2.ID == "" {
		t.Fatalf("etag change kept id %s", v2.ID)
	}

	cfg["include"] = []string{"nope"}
	req = adaptertest.Request(t, Name, cfg, nil)
	if _, err := (Adapter{}).Check(context.Background(), env, req); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestJSONArgosAndRPi(t *testing.T) {
	f := newFixture(t)
	f.addTestdata(t, "/argos/index.json", "argos.json", nil)
	f.addTestdata(t, "/os_list.json", "rpi.json", nil)
	f.add("/argos/translate-en_es-1_0.argosmodel", []byte("PK\x03\x04es"))
	f.add("/argos/translate-es_en-1_9.argosmodel", []byte("PK\x03\x04en"))
	env := adaptertest.Env(t, f.Client())
	ctx := context.Background()

	req := adaptertest.Request(t, Name, map[string]any{
		"index_url": f.URL + "/argos/index.json", "format": "json", "items_path": "$[*]",
		"url_field": "links[0]", "version_field": "package_version", "key_field": "code", "select": "all",
		"include": []string{"translate-en_es", "translate-es_en"}, "checksum": map[string]any{"kind": "none"},
	}, nil)
	v, out := stores(t, env, req)
	if len(v.Files) != 2 || len(v.ID) != 16 {
		t.Fatalf("%+v", v)
	}
	if got := listDir(t, out); len(got) != 2 {
		t.Fatalf("out = %v", got)
	}

	req = adaptertest.Request(t, Name, map[string]any{
		"index_url": f.URL + "/os_list.json", "format": "json",
		"items_path": "$..subitems[?@.name == 'Raspberry Pi OS Lite (64-bit)']",
		"url_field":  "url", "version_field": "release_date", "size_field": "image_download_size",
		"select": "newest", "checksum": map[string]any{"kind": "none"},
	}, nil)
	v, err := (Adapter{}).Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "2024-11-19" || v.Files[0].Name != "2024-11-19-lite.img.xz" || v.Files[0].Bytes != 6 {
		t.Fatalf("%+v", v)
	}
	sz, err := (FieldResolver{}).Resolve(ctx, env, req, v)
	if err != nil || sz.DownloadBytes != 6 {
		t.Fatalf("size %+v %v", sz, err)
	}
	if f.hits["HEAD /rpi/2024-11-19-lite.img.xz"] != 0 {
		t.Fatal("index-field probed a file whose size the index has")
	}
}

func TestIndexErrors(t *testing.T) {
	f := newFixture(t)
	f.add("/bad.json", []byte("{not json"))
	f.add("/empty.html", []byte("<html><a href='x.txt'>x</a></html>"))
	env := adaptertest.Env(t, f.Client())
	ctx := context.Background()
	cases := []struct {
		cfg  map[string]any
		want error
	}{
		{map[string]any{"index_url": f.URL + "/missing", "format": "html", "link_pattern": "x"}, core.ErrNotFound},
		{map[string]any{"index_url": f.URL + "/bad.json", "format": "json", "items_path": "$[*]", "url_field": "url"}, core.ErrFormat},
		{map[string]any{"index_url": f.URL + "/empty.html", "format": "html", "link_pattern": `\.zip$`}, core.ErrNotFound},
	}
	for i, c := range cases {
		req := adaptertest.Request(t, Name, c.cfg, nil)
		if _, err := (Adapter{}).Check(ctx, env, req); !errors.Is(err, c.want) {
			t.Errorf("case %d: err = %v, want %v", i, err, c.want)
		}
	}
}

func TestJSONPath(t *testing.T) {
	var doc any
	dec := json.NewDecoder(strings.NewReader(`{
		"items": [{"a": 1, "n": "x", "meta": {"slug": "s1"}, "links": ["u1", "u2"]},
		          {"a": 2, "n": "y", "meta": {"slug": "s2"}, "links": []},
		          {"a": 3, "n": "x", "sub": {"subitems": [{"n": "x", "deep": true}]}}],
		"subitems": [{"n": "z"}]
	}`))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	cases := map[string]int{
		"$.items[*]":                          3,
		"$['items'][0]":                       1,
		"$.items[-1].a":                       1,
		"$.items[*].links[0]":                 1,
		"$..subitems[*]":                      2,
		"$..subitems[?@.n == 'x']":            1,
		"$.items[?@.n == 'x']":                2,
		"$.items[?@.a > 1 && @.n == 'x']":     1,
		"$.items[?@.a == 1 || @.a == 2]":      2,
		"$.items[?@.meta]":                    2,
		"$.items[?@.n != 'x']":                1,
		"$..n":                                5,
		"$.items[?(@.meta.slug == \"s2\")].a": 1,
		"$.nothing[*]":                        0,
	}
	for p, want := range cases {
		jp, err := parsePath(p)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if got := len(jp.eval(doc)); got != want {
			t.Errorf("%s: %d results, want %d", p, got, want)
		}
	}
	for _, bad := range []string{"items", "$.items[", "$.items[?x == 1]", "$.a[1,2]"} {
		if _, err := parsePath(bad); err == nil {
			t.Errorf("%s parsed", bad)
		}
	}
	fp, _ := parseField("links[0]")
	items, _ := parsePath("$.items[0]")
	if got := fp.eval(items.eval(doc)[0]); len(got) != 1 || got[0] != "u1" {
		t.Fatalf("links[0] = %v", got)
	}
}

func zipOf(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for n, b := range files {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(b))
	}
	zw.Close()
	return buf.Bytes()
}
