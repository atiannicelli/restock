package overturetiles

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/pmtiles"
	"github.com/atiannicelli/snug-harbor/harbord/internal/pmtiles/pmtilestest"
)

const release = "2026-11-18.0"

func setup(t *testing.T) (*pmtilestest.Server, *core.Env) {
	stac, err := os.ReadFile("testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	arch := pmtilestest.Archive(t, 6)
	srv := pmtilestest.NewServer(t, map[string][]byte{
		"/stac/catalog.json":                 stac,
		"/" + release + "/base.pmtiles":      arch,
		"/" + release + "/divisions.pmtiles": arch,
	})
	return srv, adaptertest.Env(t, srv.Client())
}

func config(srv *pmtilestest.Server, extra map[string]any) map[string]any {
	c := map[string]any{
		"stac_url":           srv.URL + "/stac/catalog.json",
		"tiles_url_template": srv.URL + "/{release}/{theme}.pmtiles",
		"release":            "latest",
		"themes":             []string{"base", "divisions"},
		"extent":             "global",
	}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func run(t *testing.T, a Adapter, env *core.Env, req core.Request) (*core.Version, *core.Size, string) {
	t.Helper()
	ctx := context.Background()
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	size, err := (DryRunResolver{}).Resolve(ctx, env, req, v)
	if err != nil {
		t.Fatal(err)
	}
	v = adaptertest.Roundtrip(t, v)
	staging := t.TempDir()
	var calls int
	if err := a.Fetch(ctx, env, req, v, staging, func(done, total int64, msg string) { calls++ }); err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Error("no progress reported")
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatal(err)
	}
	if err := a.Build(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	return v, size, staging
}

func TestGlobalOverview(t *testing.T) {
	srv, env := setup(t)
	req := adaptertest.Request(t, Name, config(srv, map[string]any{"max_zoom": 3}), nil)
	v, size, staging := run(t, Adapter{}, env, req)
	if v.ID != release || len(v.Files) != 2 || v.Files[0].URL != srv.URL+"/"+release+"/base.pmtiles" {
		t.Fatalf("%+v", v)
	}
	entries, _ := os.ReadDir(filepath.Join(staging, "out"))
	if len(entries) != 2 {
		t.Fatalf("out = %v", entries)
	}
	var total int64
	for i, f := range v.Files {
		p := filepath.Join(staging, "out", f.Name)
		st, _ := os.Stat(p)
		total += st.Size()
		if size.Files[i].Bytes != st.Size() {
			t.Errorf("%s: dry run %d, file %d", f.Name, size.Files[i].Bytes, st.Size())
		}
		h, err := pmtiles.Verify(context.Background(), p)
		if err != nil || h.MaxZoom != 3 || h.AddressedTilesCount != pmtiles.ZxyToID(4, 0, 0) {
			t.Fatalf("%s: %+v %v", f.Name, h, err)
		}
	}
	if size.DownloadBytes != total || size.Accuracy != "exact" {
		t.Fatalf("size %+v, files %d", size, total)
	}

	// A second fetch finds both archives already done.
	gets := srv.Gets()
	if err := (Adapter{}).Fetch(context.Background(), env, req, v, staging, nil); err != nil || srv.Gets() != gets {
		t.Fatalf("refetch: %v, %d requests", err, srv.Gets()-gets)
	}
}

func TestRegionExtract(t *testing.T) {
	srv, env := setup(t)
	bbox := [4]float64{-73.5, 41.2, -69.9, 42.9}
	for name, region := range map[string]*model.Region{
		"bbox": {Name: "Massachusetts", BBox: bbox},
		"polygon": {Name: "Massachusetts", BBox: bbox, Geometry: []byte(`{"type":"Feature","properties":{},"geometry":` +
			`{"type":"Polygon","coordinates":[[[-73.5,41.2],[-69.9,41.2],[-69.9,42.9],[-73.5,42.9],[-73.5,41.2]]]}}`)},
	} {
		t.Run(name, func(t *testing.T) {
			req := adaptertest.Request(t, Name, config(srv, map[string]any{"extent": "region", "min_zoom": 2, "themes": []string{"base"}}),
				model.Params{"region": region})
			v, size, staging := run(t, Adapter{Concurrency: 2}, env, req)
			p := filepath.Join(staging, "out", "base.pmtiles")
			h, err := pmtiles.Verify(context.Background(), p)
			if err != nil {
				t.Fatal(err)
			}
			want := pmtiles.Cover(pmtiles.BBoxRegion(bbox[0], bbox[1], bbox[2], bbox[3]), 2, 6).Count()
			if h.MinZoom != 2 || h.MaxZoom != 6 || h.AddressedTilesCount != want || want == 0 || want > 40 {
				t.Fatalf("header %+v, want %d tiles", h, want)
			}
			st, _ := os.Stat(p)
			if size.DownloadBytes != st.Size() {
				t.Fatalf("dry run %d, file %d", size.DownloadBytes, st.Size())
			}
			if v.Meta["region"] != "Massachusetts" {
				t.Fatalf("meta %v", v.Meta)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	srv, env := setup(t)
	ctx := context.Background()
	a := Adapter{}
	if _, err := a.Check(ctx, env, adaptertest.Request(t, Name, config(srv, map[string]any{"extent": "region"}), nil)); err == nil {
		t.Fatal("region extent without a region")
	}
	for _, bad := range []map[string]any{{"themes": []string{"roads"}}, {"extent": "world"}, {"min_zoom": 5, "max_zoom": 2}} {
		if _, err := a.Check(ctx, env, adaptertest.Request(t, Name, config(srv, bad), nil)); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	req := adaptertest.Request(t, Name, config(srv, map[string]any{"release": "2020-01-01.0", "max_zoom": 1}), nil)
	v, err := a.Check(ctx, env, req)
	if err != nil || v.ID != "2020-01-01.0" {
		t.Fatalf("pinned: %+v %v", v, err)
	}
	if _, err := (DryRunResolver{}).Resolve(ctx, env, req, v); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("missing release dry run: %v", err)
	}
	staging := t.TempDir()
	if err := a.Fetch(ctx, env, req, v, staging, nil); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("missing release: %v", err)
	}
	if err := a.Verify(ctx, env, req, v, staging); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("verify missing: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(staging, "out")); len(entries) != 0 {
		t.Fatalf("left behind %v", entries)
	}
	srv.Set("/"+release+"/base.pmtiles", []byte("<html>not pmtiles</html>"))
	if _, err := (DryRunResolver{}).Resolve(ctx, env, adaptertest.Request(t, Name, config(srv, nil), nil), nil); !errors.Is(err, core.ErrFormat) {
		t.Fatalf("not pmtiles: %v", err)
	}
	if _, err := ParseGeoJSON([]byte(`{"type":"Point","coordinates":[1,2]}`)); err == nil {
		t.Fatal("point accepted as a region")
	}
}
