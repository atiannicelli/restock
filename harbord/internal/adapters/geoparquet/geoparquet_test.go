package geoparquet_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/geoparquet"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search/builder"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search/builder/buildertest"
)

const release = "2026-11-18.0"

type stac struct {
	*httptest.Server
	manifest, index atomic.Int32
}

// newSTAC serves a STAC manifest whose latest release's item index lists the local fixture GeoParquet files.
func newSTAC(t *testing.T) *stac {
	t.Helper()
	dir := t.TempDir()
	index := buildertest.WriteIndex(t, dir, buildertest.Write(t, dir), func(p string) string { return p })
	s := &stac{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /catalog.json", func(w http.ResponseWriter, r *http.Request) {
		s.manifest.Add(1)
		fmt.Fprintf(w, `{"id": "overture", "links": [{"rel": "root", "href": "./catalog.json"},
			{"rel": "child", "href": "./2026-10-22.0/catalog.json"}, {"rel": "child", "href": "./%s/catalog.json", "latest": true}]}`, release)
	})
	mux.HandleFunc("GET /"+release+"/collections.parquet", func(w http.ResponseWriter, r *http.Request) {
		s.index.Add(1)
		http.ServeFile(w, r, index)
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func (s *stac) config(extra map[string]any) map[string]any {
	c := map[string]any{"stac_url": s.URL + "/catalog.json", "types": buildertest.Types, "extent": "region",
		"output": "sqlite-fts5-rtree", "min_confidence": 0.5}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func request(t *testing.T, config map[string]any, region model.Region) core.Request {
	return adaptertest.Request(t, geoparquet.Name, config, model.Params{"region": region})
}

func newAdapter() *geoparquet.Adapter {
	return &geoparquet.Adapter{Spatial: "off", Threads: 2, MemoryLimit: "512MB"}
}

func TestAdapter(t *testing.T) {
	ctx := context.Background()
	s := newSTAC(t)
	env := adaptertest.Env(t, s.Client())
	a := newAdapter()
	req := request(t, s.config(nil), buildertest.Region)

	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != release || len(v.Files) != 1 || v.Files[0].Name != search.FileName {
		t.Fatalf("version = %+v", v)
	}
	if got, want := v.Meta["index"], s.URL+"/"+release+"/collections.parquet"; got != want {
		t.Errorf("index = %v, want %s", got, want)
	}
	v = adaptertest.Roundtrip(t, v)

	staging := t.TempDir()
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var last, total int64
	progress := func(done, tot int64, _ string) {
		mu.Lock()
		defer mu.Unlock()
		if done < last {
			t.Errorf("progress went back from %d to %d", last, done)
		}
		last, total = done, tot
	}
	if err := a.Build(ctx, env, req, v, staging, progress); err != nil {
		t.Fatal(err)
	}
	if last != total || total == 0 {
		t.Errorf("progress ended at %d/%d", last, total)
	}
	out := filepath.Join(staging, "out", search.FileName)
	counts, err := search.VerifyFile(ctx, out)
	if err != nil {
		t.Fatal(err)
	}
	if counts["places"] != 8 || counts["addresses"] != 4 || counts["divisions"] != 6 {
		t.Errorf("counts = %v", counts)
	}
	db, err := search.OpenReadOnly(out)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := search.ReadMeta(ctx, db)
	db.Close()
	if err != nil || meta[search.MetaRelease] != release {
		t.Errorf("meta = %v %v", meta, err)
	}
	if _, err := os.Stat(filepath.Join(env.WorkDir, "search-build")); !os.IsNotExist(err) {
		t.Errorf("build work dir left behind: %v", err)
	}

	if err := os.WriteFile(filepath.Join(staging, "collections.parquet"), []byte("<html>nope</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); !errors.Is(err, core.ErrFormat) {
		t.Errorf("verify of a non-parquet index = %v", err)
	}
}

func TestAdapterPinnedRelease(t *testing.T) {
	s := newSTAC(t)
	env := adaptertest.Env(t, s.Client())
	v, err := newAdapter().Check(context.Background(), env, request(t, s.config(map[string]any{"release": "2026-10-22.0"}), buildertest.Region))
	if err != nil || v.ID != "2026-10-22.0" {
		t.Fatalf("version = %+v, %v", v, err)
	}
	if n := s.manifest.Load(); n != 0 {
		t.Errorf("pinned release read the manifest %d times", n)
	}
}

func TestAdapterNoData(t *testing.T) {
	ctx := context.Background()
	s := newSTAC(t)
	env := adaptertest.Env(t, s.Client())
	a := newAdapter()
	far := model.Region{ID: "far", Name: "Far away", BBox: [4]float64{10, 10, 10.1, 10.1}}
	req := request(t, s.config(nil), far)
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	staging := t.TempDir()
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	err = a.Build(ctx, env, req, v, staging, nil)
	if err == nil || !strings.Contains(err.Error(), "no data in the region") {
		t.Errorf("build of an empty region = %v", err)
	}
}

func TestAdapterConfigErrors(t *testing.T) {
	ctx := context.Background()
	s := newSTAC(t)
	env := adaptertest.Env(t, s.Client())
	a := newAdapter()
	for name, extra := range map[string]map[string]any{
		"type":   {"types": []string{"base/land"}},
		"types":  {"types": []string{}},
		"output": {"output": "geojson"},
		"extent": {"extent": "global"},
		"mirror": {"mirror": "gcs"},
	} {
		if _, err := a.Check(ctx, env, request(t, s.config(extra), buildertest.Region)); err == nil {
			t.Errorf("%s: bad config accepted", name)
		}
	}
	noRegion := adaptertest.Request(t, geoparquet.Name, s.config(nil), nil)
	if _, err := a.Check(ctx, env, noRegion); err == nil {
		t.Error("request without a region accepted")
	}
}

func TestResolver(t *testing.T) {
	ctx := context.Background()
	s := newSTAC(t)
	env := adaptertest.Env(t, s.Client())
	reg := core.NewRegistry()
	geoparquet.Register(reg)
	if _, err := reg.Adapter(geoparquet.Name); err != nil {
		t.Fatal(err)
	}
	r, ok := reg.Resolvers[geoparquet.ResolverName]
	if !ok {
		t.Fatal("resolver not registered")
	}
	r.(*geoparquet.Resolver).Adapter.Spatial = "off"
	req := request(t, s.config(nil), buildertest.Region)

	sz, err := r.Resolve(ctx, env, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sz.Accuracy != "estimate" || len(sz.Files) != 1 || sz.Files[0].Name != search.FileName || sz.Files[0].Bytes != sz.DownloadBytes {
		t.Fatalf("size = %+v", sz)
	}
	if one := geoparquet.EstimateBytes(map[string]int64{builder.Place: 1}); sz.DownloadBytes < one {
		t.Errorf("estimate %d counted no rows (one place is %d)", sz.DownloadBytes, one)
	}
	hits := s.index.Load()
	again, err := r.Resolve(ctx, env, req, nil)
	if err != nil || again.DownloadBytes != sz.DownloadBytes {
		t.Errorf("second estimate = %+v %v", again, err)
	}
	if s.index.Load() != hits {
		t.Error("second estimate downloaded the index again")
	}
	t.Logf("estimate %d bytes", sz.DownloadBytes)
}
