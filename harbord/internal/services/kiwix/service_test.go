package kiwix

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

const (
	storeRuntime = "stk_01JD0000000000000000000001"
	storeWiki    = "stk_01JD0000000000000000000002"
	storeFR      = "stk_01JD0000000000000000000003"
)

// fakeKiwix imitates the kiwix-serve 3.8 endpoints the service uses.
type fakeKiwix struct {
	mu           sync.Mutex
	searches     []string
	books        map[string]bool // names kiwix-serve knows
	contentHits  int
	catalogFail  bool
	contentError bool
}

func (f *fakeKiwix) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case p == "/library/catalog/v2/root.xml":
		w.Header().Set("Content-Type", "application/atom+xml")
		fmt.Fprint(w, `<feed/>`)
	case p == "/library/catalog/v2/entries":
		if f.catalogFail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/atom+xml")
		fmt.Fprint(w, `<feed>`)
		for name := range f.books {
			fmt.Fprintf(w, `<entry><link type="text/html" href="/library/content/%s"/></entry>`, xmlEscape(name))
		}
		fmt.Fprint(w, `</feed>`)
	case strings.HasPrefix(p, "/library/content/"):
		f.contentHits++
		if f.contentError {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(p, "/library/content/"), "/")
		if !f.books[name] {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/library/content/"+name+"/index.html", http.StatusFound)
	case p == "/library/search":
		f.searches = append(f.searches, r.URL.RawQuery)
		names := r.URL.Query()["books.name"]
		for _, n := range names {
			if !f.books[n] {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, "<error>No such book: %s</error>", n)
				return
			}
		}
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/" xmlns:atom="http://www.w3.org/2005/Atom">
  <channel>
    <title>Search: %[1]s</title>
    <opensearch:totalResults>3</opensearch:totalResults>
    <opensearch:startIndex>%[2]s</opensearch:startIndex>
    <item>
      <title>Water purification</title>
      <link>/library/content/%[3]s_2026-10/Water_purification</link>
      <description>...how to <b>boil</b> water &amp; filter it &lt;safely&gt;...</description>
      <book><title>Survival Wiki</title></book>
      <wordCount>1,234</wordCount>
    </item>
    <item>
      <title>Fire</title>
      <link>/library/content/%[3]s/Fire</link>
      <description>no match markup</description>
      <book><title>Survival Wiki</title></book>
      <wordCount>12</wordCount>
    </item>
  </channel>
</rss>`, xmlEscape(r.URL.Query().Get("pattern")), r.URL.Query().Get("start"), names[0])
	case p == "/library/suggest":
		name := r.URL.Query().Get("content")
		if !f.books[name] {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprint(w, `[
  {"value": "Water purification", "label": "&lt;b&gt;Water&lt;/b&gt; purification", "kind": "path", "path": "Water_purification"},
  {"value": "Water/Wells and pumps", "label": "x", "kind": "path", "path": "Water/Wells and pumps"},
  {"value": "wat ", "label": "containing &apos;wat&apos;...", "kind": "pattern"}
]`)
	case strings.HasPrefix(p, "/library/raw/"):
		rest := strings.TrimPrefix(p, "/library/raw/")
		name, path, _ := strings.Cut(rest, "/content/")
		if !f.books[name] {
			http.NotFound(w, r)
			return
		}
		switch path {
		case "Water_purification":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Water purification</title><style>p{color:red}</style>
<script>var x = 1;</script></head><body><h1>Water purification</h1><p>Boil water for <b>one</b> minute.</p>
<ul><li>Filter</li><li>Disinfect</li></ul><table><tr><td>a</td><td>b</td></tr></table></body></html>`)
		case "logo.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(testPNG)
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeKiwix) setBooks(names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.books = map[string]bool{}
	for _, n := range names {
		f.books[n] = true
	}
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

type harness struct {
	t    *testing.T
	cfg  *config.Config
	svc  *Service
	fake *fakeKiwix
	mux  *http.ServeMux
	dir  string
	stk  []model.StoreEntry
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	fake := &fakeKiwix{books: map[string]bool{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := &config.Config{StateDir: filepath.Join(dir, "state"), LogDir: filepath.Join(dir, "logs"), BindHost: "127.0.0.1", KiwixPort: 18999}
	sup := supervisor.New(cfg, nil, nil, nil, supervisor.Options{ProbeInterval: 50 * time.Millisecond, StartPoll: 10 * time.Millisecond, Grace: time.Second})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		sup.Shutdown(ctx)
	})
	h := &harness{t: t, cfg: cfg, fake: fake, dir: dir, mux: http.NewServeMux()}
	h.svc = New(Options{Config: cfg, Supervisor: sup, BaseURL: srv.URL, Stores: func(context.Context) ([]model.StoreEntry, error) { return h.stk, nil }})
	NewHandlers(h.svc).Mount(h.mux, "/api/v1")
	return h
}

// runtime returns a served kiwix-tools entry whose kiwix-serve is a shell script that sleeps.
func (h *harness) runtime() core.Served {
	h.t.Helper()
	dir := filepath.Join(h.dir, "vol", "Snug Harbor", "runtime", "runtime-kiwix-tools", "3.8.2")
	bin := filepath.Join(dir, "kiwix-tools_macos-arm64-3.8.2", "kiwix-serve")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		h.t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo kiwix-tools 3.8.2; exit 0; fi\nexec sleep 300\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		h.t.Fatal(err)
	}
	v := "3.8.2"
	return core.Served{
		Entry: &model.StoreEntry{ID: storeRuntime, SupplyID: "runtime-kiwix-tools", State: model.StoreReady, Version: &v},
		Item:  &manifest.Supply{ID: "runtime-kiwix-tools", Category: "runtime", Serve: manifest.Serve{Service: "kiwix"}},
		Dir:   dir,
	}
}

func (h *harness) books(storeID, supplyID, file string, z testZIM) core.Served {
	h.t.Helper()
	dir := filepath.Join(h.dir, "vol", "Snug Harbor", "library", supplyID, "2026-10")
	z.write(h.t, filepath.Join(dir, file))
	v := "2026-10"
	return core.Served{
		Entry: &model.StoreEntry{ID: storeID, SupplyID: supplyID, State: model.StoreReady, Version: &v},
		Item: &manifest.Supply{
			ID: supplyID, Category: "survival", Languages: []string{"en"}, Publisher: "Survival Org",
			Licence: manifest.Licence{SPDX: "CC-BY-SA-4.0"}, Attribution: "Survival contributors",
			Serve: manifest.Serve{Service: "kiwix", Section: "library"},
		},
		Dir:   dir,
		Files: []string{file},
	}
}

func (h *harness) get(path string, hdr ...string) *http.Response {
	h.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp
}

// check validates a response against the portal contract and decodes it.
func (h *harness) check(resp *http.Response, status int, v any) {
	h.t.Helper()
	body := apitest.Portal(h.t).Check(h.t, "/api/v1", resp)
	if resp.StatusCode != status {
		h.t.Fatalf("%s: status %d, want %d: %s", resp.Request.URL, resp.StatusCode, status, body)
	}
	if v != nil {
		if err := json.Unmarshal(body, v); err != nil {
			h.t.Fatal(err)
		}
	}
}

type problemBody struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

func waitState(t *testing.T, p *supervisor.Process, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for p.State() != want {
		if time.Now().After(deadline) {
			t.Fatalf("state = %s (%s), want %s", p.State(), deref(p.Status().StateReason), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLibraryLifecycle(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.svc.Process()

	var pb problemBody
	h.check(h.get("/api/v1/library/books"), 503, &pb)
	if pb.Reason != "not_stowed" {
		t.Errorf("reason = %s", pb.Reason)
	}

	rt := h.runtime()
	if err := h.svc.Activate(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Health(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if st := p.Status(); st.State != supervisor.Stopped || deref(st.StateReason) != "No books stowed" {
		t.Errorf("status = %s %v", st.State, deref(st.StateReason))
	}

	wiki := h.books(storeWiki, "survival-wiki", "survival_en_all_maxi_2026-10.zim", newTestZIM("Survival Wiki", "survival_en_all", "eng", 0xa1, true))
	h.fake.setBooks("survival_en_all_maxi")
	if err := h.svc.Activate(ctx, wiki); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Health(ctx, wiki); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, supervisor.Running)
	if st := p.Status(); st.Serving != 2-1 {
		t.Errorf("serving = %d", st.Serving)
	}

	lib, err := os.ReadFile(h.cfg.KiwixLibrary())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(h.cfg.KiwixDir(), "books", "survival_en_all_maxi.zim")
	for _, want := range []string{`<library version="20110515">`, `id="a1010203-0405-0607-0809-0a0b0c0d0e0f"`, `path="` + link + `"`, `title="Survival Wiki"`, `articleCount="3"`, `mediaCount="3"`, `faviconMimeType="image/png"`, `name="survival_en_all"`} {
		if !strings.Contains(string(lib), want) {
			t.Errorf("library.xml lacks %s:\n%s", want, lib)
		}
	}
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(wiki.Dir, wiki.Files[0]) {
		t.Errorf("link = %s, %v", target, err)
	}

	var list struct {
		Books     []Book      `json:"books"`
		Languages []LangCount `json:"languages"`
	}
	h.check(h.get("/api/v1/library/books"), 200, &list)
	if len(list.Books) != 1 || list.Books[0].ID != "survival_en_all_maxi" || list.Books[0].Language != "en" ||
		list.Books[0].Category != "survival" || deref(list.Books[0].IconURL) == "" || !list.Books[0].FullTextSearch ||
		list.Books[0].State != "ready" || slices.Contains(list.Books[0].Tags, "_ftindex:yes") {
		t.Errorf("books = %+v", list.Books)
	}
	if len(list.Languages) != 1 || list.Languages[0] != (LangCount{"en", 1}) {
		t.Errorf("languages = %+v", list.Languages)
	}
	h.check(h.get("/api/v1/library/books?lang=fr"), 200, &list)
	if len(list.Books) != 0 || len(list.Languages) != 1 {
		t.Errorf("fr = %+v", list)
	}
	h.check(h.get("/api/v1/library/books?category=medical"), 200, &list)
	if len(list.Books) != 0 {
		t.Errorf("category filter = %+v", list.Books)
	}
	h.check(h.get("/api/v1/library/books?q=SURVIVAL"), 200, &list)
	if len(list.Books) != 1 {
		t.Errorf("q filter = %+v", list.Books)
	}
	h.check(h.get("/api/v1/library/books?category=nope"), 422, nil)

	var b Book
	h.check(h.get("/api/v1/library/books/survival_en_all_maxi"), 200, &b)
	if b.StoreID != storeWiki || b.Publisher == nil || *b.Publisher != "openZIM" || b.Licence != "CC-BY-SA-4.0" {
		t.Errorf("book = %+v", b)
	}
	h.check(h.get("/api/v1/library/books/nope"), 404, nil)

	h.stk = []model.StoreEntry{{ID: storeWiki, State: model.StoreUpdating}}
	h.check(h.get("/api/v1/library/books/survival_en_all_maxi"), 200, &b)
	if b.State != "updating" {
		t.Errorf("state = %s", b.State)
	}
	h.stk = nil

	if err := h.svc.Deactivate(ctx, wiki); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, supervisor.Stopped)
	if st := p.Status(); deref(st.StateReason) != "No books stowed" {
		t.Errorf("reason = %v", deref(st.StateReason))
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("link still there: %v", err)
	}
	lib, _ = os.ReadFile(h.cfg.KiwixLibrary())
	if strings.Contains(string(lib), "<book") {
		t.Errorf("library.xml still lists books:\n%s", lib)
	}
	h.check(h.get("/api/v1/library/books"), 503, &pb)
	if pb.Reason != "not_stowed" {
		t.Errorf("reason = %s", pb.Reason)
	}

	if err := h.svc.Deactivate(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if p.State() != supervisor.Unavailable {
		t.Errorf("state = %s", p.State())
	}
}

func TestDockOffline(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.svc.Activate(ctx, h.runtime()); err != nil {
		t.Fatal(err)
	}
	wiki := h.books(storeWiki, "survival-wiki", "survival_en_all_maxi_2026-10.zim", newTestZIM("Survival Wiki", "survival_en_all", "eng", 0xa1, true))
	if err := h.svc.Activate(ctx, wiki); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(wiki.Dir, wiki.Dir+".gone"); err != nil {
		t.Fatal(err)
	}
	var pb problemBody
	h.check(h.get("/api/v1/library/books"), 503, &pb)
	if pb.Reason != "dock_offline" {
		t.Errorf("reason = %s", pb.Reason)
	}
	var b Book
	h.check(h.get("/api/v1/library/books/survival_en_all_maxi"), 200, &b)
	if b.State != "offline" {
		t.Errorf("state = %s", b.State)
	}
	if ok, reason := h.svc.SectionState(ctx, nil); ok || reason != "dock_offline" {
		t.Errorf("section = %v %s", ok, reason)
	}
	if err := h.svc.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	waitState(t, h.svc.Process(), supervisor.Stopped)
	if st := h.svc.Process().Status(); deref(st.StateReason) != "Books are on an offline dock" {
		t.Errorf("reason = %v", deref(st.StateReason))
	}
}

func setupSearch(t *testing.T) *harness {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.svc.Activate(ctx, h.runtime()); err != nil {
		t.Fatal(err)
	}
	wiki := h.books(storeWiki, "survival-wiki", "survival_en_all_maxi_2026-10.zim", newTestZIM("Survival Wiki", "survival_en_all", "eng", 0xa1, true))
	fr := h.books(storeFR, "wiki-fr", "wiki_fr_all_maxi_2026-09.zim", newTestZIM("Wiki FR", "wiki_fr_all", "fra", 0xb2, true))
	h.fake.setBooks("survival_en_all_maxi", "wiki_fr_all_maxi")
	for _, s := range []core.Served{wiki, fr} {
		if err := h.svc.Activate(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	waitState(t, h.svc.Process(), supervisor.Running)
	return h
}

func TestSearch(t *testing.T) {
	h := setupSearch(t)

	var res SearchResults
	h.check(h.get("/api/v1/library/search?q=boil+water&limit=2", "Accept-Language", "de-DE, fr;q=0.8, en;q=0.5"), 200, &res)
	if res.Lang != "fr" || !slices.Equal(res.Books, []string{"wiki_fr_all_maxi"}) || !slices.Equal(res.OtherLanguages, []string{"en"}) {
		t.Errorf("lang = %s books = %v others = %v", res.Lang, res.Books, res.OtherLanguages)
	}

	h.check(h.get("/api/v1/library/search?q=boil+water&limit=2&lang=en"), 200, &res)
	if res.Total != 3 || len(res.Results) != 2 || res.NextOffset == nil || *res.NextOffset != 2 {
		t.Fatalf("res = %+v", res)
	}
	hit := res.Results[0]
	if hit.BookID != "survival_en_all_maxi" || hit.URL != "/library/content/survival_en_all_maxi/Water_purification" ||
		hit.Snippet != "...how to boil water & filter it <safely>..." || hit.SnippetHTML == nil ||
		*hit.SnippetHTML != "...how to <b>boil</b> water &amp; filter it &lt;safely&gt;..." ||
		hit.WordCount == nil || *hit.WordCount != 1234 || hit.BookTitle != "Survival Wiki" {
		t.Errorf("hit = %+v snippet_html=%v", hit, deref(hit.SnippetHTML))
	}
	if res.Results[1].SnippetHTML != nil {
		t.Errorf("unmarked snippet_html = %v", *res.Results[1].SnippetHTML)
	}
	h.fake.mu.Lock()
	last := h.fake.searches[len(h.fake.searches)-1]
	h.fake.mu.Unlock()
	if !strings.Contains(last, "books.name=survival_en_all_maxi") || !strings.Contains(last, "pageLength=2") || !strings.Contains(last, "format=xml") {
		t.Errorf("query = %s", last)
	}

	h.check(h.get("/api/v1/library/search?q=fire&offset=2"), 200, &res)
	if res.Lang != "en" || res.NextOffset != nil {
		t.Errorf("no accept-language: lang %s next %v", res.Lang, res.NextOffset)
	}

	h.check(h.get("/api/v1/library/search?q=fire&books=wiki_fr_all_maxi"), 200, &res)
	if res.Lang != "fr" || !slices.Equal(res.Books, []string{"wiki_fr_all_maxi"}) {
		t.Errorf("books param: %+v", res)
	}
	for _, bad := range []string{
		"/api/v1/library/search",
		"/api/v1/library/search?q=" + strings.Repeat("a", 201),
		"/api/v1/library/search?q=x&books=nope",
		"/api/v1/library/search?q=x&books=wiki_fr_all_maxi,survival_en_all_maxi",
		"/api/v1/library/search?q=x&lang=EN_us",
		"/api/v1/library/search?q=x&limit=101",
		"/api/v1/library/search?q=x&offset=10001",
	} {
		h.check(h.get(bad), 422, nil)
	}
}

func TestSuggest(t *testing.T) {
	h := setupSearch(t)
	var out struct {
		Suggestions []Suggestion `json:"suggestions"`
	}
	h.check(h.get("/api/v1/library/suggest?q=wat&book=survival_en_all_maxi&limit=3"), 200, &out)
	want := []Suggestion{
		{Kind: "article", BookID: "survival_en_all_maxi", BookTitle: "Survival Wiki", Title: "Water purification", URL: "/library/content/survival_en_all_maxi/Water_purification"},
		{Kind: "article", BookID: "survival_en_all_maxi", BookTitle: "Survival Wiki", Title: "Water/Wells and pumps", URL: "/library/content/survival_en_all_maxi/Water/Wells%20and%20pumps"},
		{Kind: "full_text", BookID: "survival_en_all_maxi", BookTitle: "Survival Wiki", Title: "wat", URL: "/#/library/search?q=wat&books=survival_en_all_maxi"},
	}
	if !slices.Equal(out.Suggestions, want) {
		t.Errorf("suggestions =\n%+v\nwant\n%+v", out.Suggestions, want)
	}
	h.check(h.get("/api/v1/library/suggest?q=wat&lang=fr&limit=1"), 200, &out)
	if len(out.Suggestions) != 1 || out.Suggestions[0].BookID != "wiki_fr_all_maxi" {
		t.Errorf("fr = %+v", out.Suggestions)
	}
	h.check(h.get("/api/v1/library/suggest?q=wat&book=nope"), 404, nil)
}

func TestArticleText(t *testing.T) {
	h := setupSearch(t)
	ctx := context.Background()
	id, path, ok := ParseContentURL("/library/content/survival_en_all_maxi/Water_purification")
	if !ok || id != "survival_en_all_maxi" || path != "Water_purification" {
		t.Fatalf("parse = %s %s %v", id, path, ok)
	}
	if id, path, ok := ParseContentURL("/library/content/x/Water/Wells%20and%20pumps"); !ok || id != "x" || path != "Water/Wells and pumps" {
		t.Errorf("parse escaped = %s %s %v", id, path, ok)
	}
	title, text, err := h.svc.ArticleText(ctx, id, path)
	if err != nil {
		t.Fatal(err)
	}
	if title != "Water purification" || text != "Water purification\n\nBoil water for one minute.\n\nFilter\n\nDisinfect\n\na b" {
		t.Errorf("title %q text %q", title, text)
	}
	if _, _, err := h.svc.ArticleText(ctx, id, "logo.png"); !errors.Is(err, ErrNotText) {
		t.Errorf("png err = %v", err)
	}
	if _, _, err := h.svc.ArticleText(ctx, id, "Missing"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("missing err = %v", err)
	}
	if _, _, err := h.svc.ArticleText(ctx, "nope", "x"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown book err = %v", err)
	}

	lib := AskLibrary{h.svc}
	if !lib.Available(ctx) {
		t.Error("library unavailable")
	}
	hits, err := lib.Search(ctx, "boil", "survival_en_all_maxi", 5)
	if err != nil || len(hits) != 2 || hits[0].Path != "Water_purification" || hits[0].BookTitle != "Survival Wiki" {
		t.Errorf("ask hits = %+v, %v", hits, err)
	}
	art, err := lib.Article(ctx, "survival_en_all_maxi", "Water_purification")
	if err != nil || art.BookTitle != "Survival Wiki" || art.URL != "/library/content/survival_en_all_maxi/Water_purification" || art.Text == "" {
		t.Errorf("ask article = %+v, %v", art, err)
	}
}

func TestServiceDown(t *testing.T) {
	h := setupSearch(t)
	if err := h.svc.Process().Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitState(t, h.svc.Process(), supervisor.Stopped)
	var pb problemBody
	h.check(h.get("/api/v1/library/search?q=x"), 503, &pb)
	if pb.Reason != "service_down" {
		t.Errorf("reason = %s", pb.Reason)
	}
	h.check(h.get("/api/v1/library/suggest?q=x"), 503, nil)
}

func TestBookIDs(t *testing.T) {
	info := &zimInfo{UUID: "a1010203-0405-0607-0809-0a0b0c0d0e0f", Name: "wikipedia_en_medicine", Flavour: "maxi"}
	cases := map[string][]string{
		"/v/wikipedia_en_medicine_maxi_2026-10.zim": {"wikipedia_en_medicine_maxi"},
		"/v/Wikipedia EN+Med_2026-10.zim":           {"wikipedia_enplusmed", "wikipedia_en_medicine_maxi"},
		"/v/content.zim":                            {"content", "wikipedia_en_medicine_maxi"},
	}
	for file, want := range cases {
		if got := idCandidates(file, info); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", file, got, want)
		}
	}
	books := []*book{
		{file: "/a/content.zim", info: info},
		{file: "/b/content.zim", info: info},
		{file: "/c/content.zim", info: info},
	}
	assignIDs(books)
	var ids []string
	for _, b := range books {
		ids = append(ids, b.id)
	}
	if !slices.Equal(ids, []string{"content", "wikipedia_en_medicine_maxi", "content-2"}) {
		t.Errorf("ids = %v", ids)
	}
}

func TestBookLanguage(t *testing.T) {
	for in, want := range map[string]string{"eng": "en", "fra,eng": "fr", "haw": "haw", "": "en", "mul": "en"} {
		b := &book{info: &zimInfo{Language: in}, item: &manifest.Supply{Languages: []string{"en"}}}
		if got := bookLanguage(b); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

func TestAcceptLanguages(t *testing.T) {
	got := acceptLanguages("fr-CH, fr;q=0.9, en;q=0.8, de;q=0.7, *;q=0.5, es;q=0")
	if !slices.Equal(got, []string{"fr-ch", "fr", "en", "de"}) {
		t.Errorf("got %v", got)
	}
	vs := []view{{lang: "es"}, {lang: "es"}, {lang: "de"}}
	if l := pickLang(vs, "", ""); l != "es" {
		t.Errorf("most books: %s", l)
	}
	if l := pickLang(append(vs, view{lang: "en"}), "", "it"); l != "en" {
		t.Errorf("english fallback: %s", l)
	}
	if l := pickLang(vs, "", "de-AT"); l != "de" {
		t.Errorf("accept: %s", l)
	}
}

// kiwix-serve is run from a copy that carries a regular ad-hoc signature, so macOS lets it use the daemon's Full Disk
// Access. The downloaded runtime is not changed.
func TestKiwixServeRunsFromASignedCopy(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("signing is macOS only")
	}
	var signed []string
	old := signBinary
	signBinary = func(p string) error { signed = append(signed, p); return nil }
	t.Cleanup(func() { signBinary = old })

	h := newHarness(t)
	rt := h.runtime()
	orig, err := findBinary(rt.Dir, "kiwix-serve")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(orig)
	if err := h.svc.Activate(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(h.cfg.KiwixDir(), "bin", "kiwix-serve")
	if got := h.svc.runtime.binary; got != want {
		t.Fatalf("binary = %s, want %s", got, want)
	}
	if len(signed) != 1 {
		t.Fatalf("signed %d files, want 1", len(signed))
	}
	if after, _ := os.ReadFile(orig); string(after) != string(before) {
		t.Error("the downloaded runtime was changed")
	}
	if st, err := os.Stat(want); err != nil || st.Mode()&0o111 == 0 {
		t.Errorf("the copy is missing or not executable: %v", err)
	}
	// Activating again with nothing changed reuses the copy.
	if err := h.svc.Activate(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	if len(signed) != 1 {
		t.Errorf("signed %d times after a second activation, want 1", len(signed))
	}
}

func TestKiwixServeFallsBackWhenSigningFails(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("signing is macOS only")
	}
	old := signBinary
	signBinary = func(string) error { return errors.New("no codesign") }
	t.Cleanup(func() { signBinary = old })

	h := newHarness(t)
	rt := h.runtime()
	orig, _ := findBinary(rt.Dir, "kiwix-serve")
	if err := h.svc.Activate(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	if got := h.svc.runtime.binary; got != orig {
		t.Errorf("binary = %s, want the original %s", got, orig)
	}
	if _, err := os.Stat(filepath.Join(h.cfg.KiwixDir(), "bin", "kiwix-serve")); err == nil {
		t.Error("a failed signing left a copy behind")
	}
}
