package kiwix

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// TestOnlineKiwixServe runs the real kiwix-serve (10 MB) on a small devdocs ZIM (under 1 MB).
func TestOnlineKiwixServe(t *testing.T) {
	if os.Getenv("HARBOR_ONLINE") != "1" {
		t.Skip("set HARBOR_ONLINE=1 to download kiwix-tools and a small ZIM")
	}
	platform := map[string]string{"darwin/arm64": "macos-arm64", "darwin/amd64": "macos-x86_64", "linux/amd64": "linux-x86_64", "linux/arm64": "linux-aarch64"}[runtime.GOOS+"/"+runtime.GOARCH]
	if platform == "" {
		t.Skip("no kiwix-tools build for " + runtime.GOOS + "/" + runtime.GOARCH)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	dir := t.TempDir()

	rtDir := filepath.Join(dir, "runtime", "3.8.2")
	untar(t, ctx, "https://download.kiwix.org/release/kiwix-tools/kiwix-tools_"+platform+"-3.8.2.tar.gz", rtDir)

	listing := string(fetch(t, ctx, "https://download.kiwix.org/zim/devdocs/"))
	names := regexp.MustCompile(`devdocs_en_bash_\d{4}-\d{2}\.zim`).FindAllString(listing, -1)
	if len(names) == 0 {
		t.Fatal("no devdocs_en_bash ZIM listed")
	}
	slices.Sort(names)
	zimName := names[len(names)-1]
	bookDir := filepath.Join(dir, "library", "devdocs-en-bash", "1")
	if err := os.MkdirAll(bookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bookDir, zimName), fetch(t, ctx, "https://download.kiwix.org/zim/devdocs/"+zimName), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{StateDir: filepath.Join(dir, "state"), LogDir: filepath.Join(dir, "logs"), BindHost: "127.0.0.1", KiwixPort: freePort(t)}
	sup := supervisor.New(cfg, nil, nil, nil, supervisor.Options{ProbeInterval: time.Second, StartPoll: 50 * time.Millisecond, Grace: 2 * time.Second})
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		sup.Shutdown(sctx)
	}()
	svc := New(Options{Config: cfg, Supervisor: sup})
	rt := core.Served{
		Entry: &model.StoreEntry{ID: storeRuntime, SupplyID: "runtime-kiwix-tools", State: model.StoreReady},
		Item:  &manifest.Supply{ID: "runtime-kiwix-tools", Category: "runtime"},
		Dir:   rtDir,
	}
	bk := core.Served{
		Entry: &model.StoreEntry{ID: storeWiki, SupplyID: "devdocs-en-bash", State: model.StoreReady},
		Item:  &manifest.Supply{ID: "devdocs-en-bash", Category: "computing", Languages: []string{"en"}},
		Dir:   bookDir,
		Files: []string{zimName},
	}
	for _, s := range []core.Served{rt, bk} {
		if err := svc.Activate(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []core.Served{rt, bk} {
		if err := svc.Health(ctx, s); err != nil {
			log, _ := svc.Process().LogTail(50)
			t.Fatalf("health: %v\n%s", err, log)
		}
	}

	books, _, err := svc.Books(ctx, "", "", "")
	if err != nil || len(books) != 1 || books[0].ID != "devdocs_en_bash" || !books[0].FullTextSearch {
		t.Fatalf("books = %+v, %v", books, err)
	}
	res, err := svc.Search(ctx, SearchQuery{Q: "variable", Limit: 5})
	if err != nil || res.Total == 0 || len(res.Results) == 0 {
		t.Fatalf("search = %+v, %v", res, err)
	}
	hit := res.Results[0]
	if !strings.HasPrefix(hit.URL, "/library/content/devdocs_en_bash/") || hit.Snippet == "" {
		t.Errorf("hit = %+v", hit)
	}
	sugg, err := svc.Suggest(ctx, SuggestQuery{Q: "read", Book: "devdocs_en_bash", Limit: 5})
	if err != nil || len(sugg) == 0 || sugg[len(sugg)-1].Kind != "full_text" {
		t.Errorf("suggest = %+v, %v", sugg, err)
	}
	id, path, ok := ParseContentURL(hit.URL)
	if !ok {
		t.Fatalf("parse %s", hit.URL)
	}
	title, text, err := svc.ArticleText(ctx, id, path)
	if err != nil || title == "" || len(text) < 100 {
		t.Errorf("article %q (%d chars): %v", title, len(text), err)
	}
	t.Logf("%d results; first %q; suggestions %d; article %q %d chars", res.Total, hit.Title, len(sugg), title, len(text))
}

func fetch(t *testing.T, ctx context.Context, url string) []byte {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func untar(t *testing.T, ctx context.Context, url, dir string) {
	t.Helper()
	zr, err := gzip.NewReader(strings.NewReader(string(fetch(t, ctx, url))))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(dir, filepath.FromSlash(h.Name))
		if !strings.HasPrefix(name, dir+string(filepath.Separator)) {
			t.Fatalf("bad tar path %s", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(name, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(name), 0o755); err == nil {
				var b []byte
				if b, err = io.ReadAll(tr); err == nil {
					err = os.WriteFile(name, b, os.FileMode(h.Mode)&0o755|0o600)
				}
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
