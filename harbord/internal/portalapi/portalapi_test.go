package portalapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/seaworthy"
)

type fixture struct {
	srv     *Server
	http    *httptest.Server
	c       *apitest.Contract
	entries []model.StoreEntry
	files   model.StoreEntry
	root    string
}

func entry(item, variant, state string, bytes int64) model.StoreEntry {
	now := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	v := "2026-11"
	return model.StoreEntry{
		ID: ids.New(ids.Stores), SupplyID: item, Title: item, Variant: variant, DockID: "vol_internal",
		Params: model.Params{}, State: state, Version: &v, Bytes: &bytes, Freshness: "fresh",
		LastResuppliedAt: &now, Schedule: model.EffectiveSchedule{Kind: "interval", Every: "P1M", Source: "manifest"},
		AddedAt: now,
	}
}

func newFixture(t *testing.T, mutate func(*Deps)) *fixture {
	t.Helper()
	repo, _ := filepath.Abs("../../../catalog")
	if _, err := os.Stat(filepath.Join(repo, "items")); err != nil {
		t.Skip("repository manifest not found")
	}
	cs := &manifest.Store{LocalDir: repo, Dir: filepath.Join(t.TempDir(), "manifest")}
	if err := cs.Load(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	files := entry("openstax-textbooks", "essential", model.StoreReady, 300)
	files.Internal.Path = "files/" + files.ID + "/v1"
	files.Internal.Files = []string{"biology-2e.pdf", "college-physics-2e.pdf", "sub/chemistry-2e.pdf"}
	files.Internal.Meta = map[string]string{MetaFileTitle + "biology-2e.pdf": "Biology 2e", MetaFileLicence + "biology-2e.pdf": "CC-BY-4.0"}
	dir := filepath.Join(root, files.Internal.Path)
	for _, f := range files.Internal.Files {
		p := filepath.Join(dir, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, make([]byte, 100), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lib := entry("appropedia", "maxi", model.StoreUpdating, 1000)
	maps := entry("overture-region", "essential", model.StoreOffline, 5000)
	maps.Params = model.Params{"region": map[string]any{"name": "Rhode Island", "bbox": []float64{-71.9, 41.1, -71.1, 42.0}}}
	pending := entry("ollama-gemma3", "4b", model.StorePending, 0)
	pending.Version, pending.Bytes, pending.Freshness = nil, nil, "unknown"
	next := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	lib.NextCheckAt = &next
	entries := []model.StoreEntry{files, lib, maps, pending}

	d := Deps{
		Config:   &config.Config{GatewayPort: 18080},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Manifest: cs.Snapshot,
		Stores:   func(context.Context) ([]model.StoreEntry, error) { return entries, nil },
		DockRoot: func(id string) (string, bool) {
			return root, id == "vol_internal"
		},
		Now: func() time.Time { return time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC) },
	}
	if mutate != nil {
		mutate(&d)
	}
	s := New(d)
	hs := httptest.NewServer(s)
	t.Cleanup(hs.Close)
	return &fixture{srv: s, http: hs, c: apitest.Portal(t), entries: entries, files: files, root: root}
}

func (f *fixture) get(t *testing.T, path string, code int, v any) []byte {
	t.Helper()
	resp, err := http.Get(f.http.URL + Prefix + path)
	if err != nil {
		t.Fatal(err)
	}
	b := f.c.Check(t, Prefix, resp)
	if resp.StatusCode != code {
		t.Fatalf("GET %s: status %d, want %d: %s", path, resp.StatusCode, code, b)
	}
	if v != nil {
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func TestStatus(t *testing.T) {
	f := newFixture(t, nil)
	var st struct {
		URLs   []string `json:"urls"`
		Stores struct {
			Entries, Ready, Updating, Offline, Fresh int
			Bytes                                    int64
		} `json:"stores"`
		Next            *time.Time `json:"next_resupply_at"`
		ManifestVersion *string    `json:"manifest_version"`
	}
	f.get(t, "/status", 200, &st)
	if st.Stores.Entries != 3 || st.Stores.Ready != 1 || st.Stores.Updating != 1 || st.Stores.Offline != 1 ||
		st.Stores.Fresh != 3 || st.Stores.Bytes != 6300 {
		t.Errorf("store summary = %+v", st.Stores)
	}
	if len(st.URLs) != 1 || st.URLs[0] != "http://127.0.0.1:18080/" {
		t.Errorf("urls = %v", st.URLs)
	}
	if st.Next == nil || !st.Next.Equal(time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("next_resupply_at = %v", st.Next)
	}

	by := "auto"
	at := time.Now()
	f = newFixture(t, func(d *Deps) {
		d.Lan = func() Lan {
			return Lan{Sharing: true, EnabledBy: &by, EnabledAt: &at, URLs: []string{"http://harbor.local/", "http://192.168.1.20/"}}
		}
		d.Connectivity = func() Connectivity { return Connectivity{State: "offline", Since: at} }
		res, lvl := "passed", "full"
		d.Seaworthy = func(context.Context) Seaworthy { return Seaworthy{Result: &res, Level: &lvl, FinishedAt: &at} }
	})
	f.get(t, "/status", 200, &st)
	if len(st.URLs) != 2 {
		t.Errorf("urls = %v", st.URLs)
	}
}

func TestStatusListsSeaworthyIssues(t *testing.T) {
	at := time.Now()
	res, lvl := "failed", "full"
	var problems []seaworthy.Check
	for i := 0; i < 7; i++ {
		problems = append(problems, seaworthy.Check{ID: "x", Title: "Check " + strconv.Itoa(i), Result: seaworthy.Fail,
			Message:   model.Ptr("open /Volumes/Secret/photos/img.jpg: permission denied"),
			Steps:     []string{"Look in /Users/alex/private"},
			Impact:    model.Ptr("Something stops working."),
			FixScreen: model.Ptr("stores")})
	}
	f := newFixture(t, func(d *Deps) {
		d.Seaworthy = func(context.Context) Seaworthy {
			return Seaworthy{Result: &res, Level: &lvl, FinishedAt: &at, Issues: IssuesOf(problems), IssueCount: len(problems)}
		}
	})
	body := f.get(t, "/status", 200, nil) // the fixture checks the body against the portal contract
	var st struct {
		Seaworthy struct {
			Issues     []SeaworthyIssue `json:"issues"`
			IssueCount int              `json:"issue_count"`
		} `json:"seaworthy"`
	}
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Seaworthy.Issues) != MaxIssues || st.Seaworthy.IssueCount != 7 {
		t.Errorf("issues = %d, count = %d, want %d and 7", len(st.Seaworthy.Issues), st.Seaworthy.IssueCount, MaxIssues)
	}
	if got := st.Seaworthy.Issues[0]; got.Title != "Check 0" || got.Result != "fail" || got.Impact != "Something stops working." {
		t.Errorf("first issue = %+v", got)
	}
	for _, leak := range []string{"Volumes", "permission denied", "/Users/alex", "Look in", "fix_screen", "steps"} {
		if strings.Contains(string(body), leak) {
			t.Errorf("the portal status leaks %q: %s", leak, body)
		}
	}

	// With nothing wrong the lists are empty, not missing.
	f = newFixture(t, nil)
	body = f.get(t, "/status", 200, nil)
	if !strings.Contains(string(body), `"issues":[]`) || !strings.Contains(string(body), `"issue_count":0`) {
		t.Errorf("a clean status should list no issues: %s", body)
	}
}

func TestSections(t *testing.T) {
	f := newFixture(t, func(d *Deps) {
		d.Sections = map[string]SectionState{"library": func(context.Context, []model.StoreEntry) (bool, string) {
			return false, ""
		}}
	})
	var out struct {
		Sections []section `json:"sections"`
	}
	f.get(t, "/sections", 200, &out)
	got := map[string]section{}
	var order []string
	for _, s := range out.Sections {
		got[s.ID] = s
		order = append(order, s.ID)
	}
	if len(order) != 10 || order[0] != "library" || order[9] != "sources" {
		t.Fatalf("order = %v", order)
	}
	check := func(id string, avail bool, reason string, count int) {
		t.Helper()
		s := got[id]
		r := ""
		if s.Reason != nil {
			r = *s.Reason
		}
		if s.Available != avail || r != reason || s.ItemCount != count {
			t.Errorf("%s = available %v reason %q count %d, want %v %q %d", id, s.Available, r, s.ItemCount, avail, reason, count)
		}
	}
	check("library", false, "service_down", 1)
	check("maps", false, "dock_offline", 1)
	check("ask", false, "not_stowed", 0)
	check("files", true, "", 1)
	check("learn", false, "coming_later", 0)
	check("media", false, "not_stowed", 0)
	check("photos", false, "not_stowed", 0)
	check("sources", true, "", 3)
}

func TestSearch(t *testing.T) {
	f := newFixture(t, func(d *Deps) {
		d.Searchers = map[string]Searcher{
			"library": func(_ context.Context, q Query) (Group, error) {
				return Group{Available: true, Total: 12, Lang: "en", Results: []map[string]any{{
					"book_id": "appropedia_en_all", "book_title": "Appropedia", "title": "Water filter",
					"url": "/library/content/appropedia_en_all/A/Water_filter", "snippet": "A " + q.Q}}}, nil
			},
			"places": func(context.Context, Query) (Group, error) { return Group{}, errors.New("boom") },
			"addresses": func(context.Context, Query) (Group, error) {
				return Group{Available: false, Reason: "no_address_index"}, nil
			},
		}
	})
	var out struct {
		Groups []map[string]any `json:"groups"`
	}
	f.get(t, "/search?q=water&lat=41.8&lon=-71.4", 200, &out)
	if len(out.Groups) != 5 {
		t.Fatalf("groups = %v", out.Groups)
	}
	lib := out.Groups[0]
	if lib["available"] != true || lib["total"].(float64) != 12 || lib["more_url"] != "/#/library?q=water" {
		t.Errorf("library group = %v", lib)
	}
	if out.Groups[1]["reason"] != "service_down" || out.Groups[2]["reason"] != "no_address_index" ||
		out.Groups[4]["reason"] != "not_stowed" {
		t.Errorf("groups = %v", out.Groups)
	}
	f.get(t, "/search?q=water&groups=documents,library", 200, &out)
	if len(out.Groups) != 2 || out.Groups[0]["group"] != "documents" {
		t.Errorf("requested order not kept: %v", out.Groups)
	}
	for _, bad := range []string{"", "?q=", "?q=x&groups=nope", "?q=x&lat=10", "?q=x&limit=21", "?q=x&lang=EN"} {
		f.get(t, "/search"+bad, 422, nil)
	}
}

func TestFiles(t *testing.T) {
	f := newFixture(t, nil)
	var out struct {
		Collections []collection `json:"collections"`
		Files       []fileEntry  `json:"files"`
		Total       int          `json:"total"`
		Next        *int         `json:"next_offset"`
	}
	f.get(t, "/files", 200, &out)
	if out.Total != 3 || len(out.Collections) != 1 || out.Collections[0].FileCount != 3 || out.Collections[0].Bytes != 300 {
		t.Fatalf("files = %+v", out)
	}
	if out.Files[0].Title != "Biology 2e" || out.Files[0].Licence.SPDX != "CC-BY-4.0" || out.Files[0].MediaType != "application/pdf" {
		t.Errorf("first file = %+v", out.Files[0])
	}
	if out.Files[1].Title != "Chemistry 2e" || out.Files[1].URL != "/files/"+f.files.ID+"/sub/chemistry-2e.pdf" {
		t.Errorf("second file = %+v", out.Files[1])
	}
	f.get(t, "/files?limit=2", 200, &out)
	if len(out.Files) != 2 || out.Next == nil || *out.Next != 2 {
		t.Errorf("paging = %+v", out)
	}
	f.get(t, "/files?q=PHYSICS", 200, &out)
	if out.Total != 1 || out.Files[0].Filename != "college-physics-2e.pdf" {
		t.Errorf("q filter = %+v", out)
	}
	f.get(t, "/files?category=medical", 200, &out)
	if out.Total != 0 || len(out.Collections) != 0 {
		t.Errorf("category filter = %+v", out)
	}
	f.get(t, "/files?store_id=bad", 422, nil)

	req := httptest.NewRequest("GET", "/files/x", nil)
	if p, ok := f.srv.FilePath(req, f.files.ID, "sub/../sub/chemistry-2e.pdf"); !ok || filepath.Base(p) != "chemistry-2e.pdf" {
		t.Errorf("FilePath = %q %v", p, ok)
	}
	if _, ok := f.srv.FilePath(req, f.files.ID, "../../../etc/passwd"); ok {
		t.Error("FilePath served a file outside the entry")
	}

	empty := newFixture(t, func(d *Deps) {
		d.Stores = func(context.Context) ([]model.StoreEntry, error) { return nil, nil }
	})
	b := empty.get(t, "/files", 503, nil)
	var p map[string]any
	json.Unmarshal(b, &p)
	if p["section"] != "files" || p["reason"] != "not_stowed" {
		t.Errorf("problem = %s", b)
	}
}

func TestSourcesAndPhase2(t *testing.T) {
	f := newFixture(t, nil)
	var out struct {
		Sources []source `json:"sources"`
	}
	f.get(t, "/sources", 200, &out)
	if len(out.Sources) != 3 {
		t.Fatalf("sources = %+v", out.Sources)
	}
	var region *string
	for _, s := range out.Sources {
		if s.SupplyID == "overture-region" {
			region = s.Region
			if s.State != "offline" {
				t.Errorf("maps state = %s", s.State)
			}
		}
	}
	if region == nil || *region != "Rhode Island" {
		t.Errorf("region = %v", region)
	}
	for _, p := range []string{"/learn", "/apps", "/tools"} {
		f.get(t, p, 501, nil)
	}
	resp, err := http.Get(f.http.URL + Prefix + "/nope")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 || resp.Header.Get("Content-Type") != "application/problem+json" {
		t.Errorf("unknown path: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

func TestSourceCodeLinks(t *testing.T) {
	kt := entry("runtime-kiwix-tools", "macos-arm64", model.StoreReady, 600)
	v := "3.8.2"
	kt.Version = &v
	kt.Internal.Path = "runtimes/" + kt.ID + "/v1"
	name := "source/runtime-kiwix-tools-3.8.2-source.tar.xz"
	kt.Internal.Files = []string{"kiwix-tools.tar.gz", name}
	var root string
	f := newFixture(t, func(d *Deps) {
		prev := d.Stores
		d.Stores = func(ctx context.Context) ([]model.StoreEntry, error) {
			es, err := prev(ctx)
			return append(es, kt), err
		}
		root, _ = d.DockRoot("vol_internal")
	})
	sources := func() map[string]source {
		var out struct {
			Sources []source `json:"sources"`
		}
		f.get(t, "/sources", 200, &out)
		m := map[string]source{}
		for _, s := range out.Sources {
			m[s.SupplyID] = s
		}
		return m
	}
	upstream := "https://download.kiwix.org/release/kiwix-tools/kiwix-tools-3.8.2.tar.xz"
	sc := sources()["runtime-kiwix-tools"].SourceCode
	if sc == nil || sc.URL != upstream || sc.ArchiveURL != nil || sc.ArchiveBytes != nil {
		t.Fatalf("source code before stowing = %+v", sc)
	}
	p := filepath.Join(root, kt.Internal.Path, filepath.FromSlash(name))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, make([]byte, 42), 0o644); err != nil {
		t.Fatal(err)
	}
	all := sources()
	sc = all["runtime-kiwix-tools"].SourceCode
	if sc == nil || sc.URL != upstream || sc.ArchiveURL == nil || *sc.ArchiveURL != "/files/"+kt.ID+"/"+name ||
		sc.ArchiveBytes == nil || *sc.ArchiveBytes != 42 {
		t.Fatalf("source code = %+v", sc)
	}
	if all["openstax-textbooks"].SourceCode != nil {
		t.Error("permissive item got source_code")
	}
}

func TestETag(t *testing.T) {
	f := newFixture(t, nil)
	resp, err := http.Get(f.http.URL + Prefix + "/sources")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	tag := resp.Header.Get("ETag")
	if tag == "" {
		t.Fatal("no ETag")
	}
	req, _ := http.NewRequest("GET", f.http.URL+Prefix+"/sources", nil)
	req.Header.Set("If-None-Match", tag)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("status = %d, want 304", resp.StatusCode)
	}
}
