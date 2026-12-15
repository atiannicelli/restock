package geoparquet_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/geoparquet"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
)

// TestOnlineBoston builds the search index of about 2 km of downtown Boston from the latest Overture release. It
// downloads about 15 MB: the place and address row groups that overlap the box. HARBOR_ONLINE_DIVISIONS=1 adds
// divisions, which costs about 80 MB more because a few row groups of world-spanning division areas overlap any box.
func TestOnlineBoston(t *testing.T) {
	if os.Getenv("HARBOR_ONLINE") != "1" {
		t.Skip("set HARBOR_ONLINE=1 to run")
	}
	ctx := context.Background()
	env := adaptertest.Env(t, nil)
	home, _ := os.UserHomeDir()
	a := &geoparquet.Adapter{ExtensionDir: filepath.Join(home, ".duckdb", "extensions"), Threads: 4, MemoryLimit: "1GB"}
	types := []string{"places/place", "addresses/address"}
	divisions := os.Getenv("HARBOR_ONLINE_DIVISIONS") == "1"
	if divisions {
		types = append(types, "divisions/division")
	}
	region := model.Region{ID: "online-boston", Name: "Downtown Boston", BBox: [4]float64{-71.075, 42.345, -71.050, 42.365}}
	req := adaptertest.Request(t, geoparquet.Name, map[string]any{"types": types, "extent": "region",
		"output": "sqlite-fts5-rtree", "min_confidence": 0.5}, model.Params{"region": region})

	start := time.Now()
	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	sz, err := (&geoparquet.Resolver{Adapter: a}).Resolve(ctx, env, req, v)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("release %s: estimate %d bytes in %s", v.ID, sz.DownloadBytes, time.Since(start))

	staging := t.TempDir()
	start = time.Now()
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatal(err)
	}
	if err := a.Build(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(staging, "out", search.FileName)
	counts, err := search.VerifyFile(ctx, out)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("built %v in %s: %d bytes (estimate %d, %.0f%%)", counts, time.Since(start), fi.Size(), sz.DownloadBytes,
		100*float64(sz.DownloadBytes)/float64(fi.Size()))
	if counts["places"] < 1000 || counts["addresses"] < 1000 || (divisions && counts["divisions"] == 0) {
		t.Errorf("counts = %v", counts)
	}

	ix := search.NewIndex(env.Log)
	if err := ix.Open("boston", out); err != nil {
		t.Fatal(err)
	}
	defer ix.CloseAll()
	mgh := &search.Point{Lat: 42.3626, Lon: -71.0686}
	res, err := ix.SearchPlaces(ctx, search.PlaceQuery{Q: "massachusetts general hospital", Near: mgh, Limit: 3})
	if err != nil || len(res.Results) == 0 {
		t.Fatalf("search: %+v %v", res, err)
	}
	t.Logf("search: %d results, first %q", res.Total, res.Results[0].Name)
	near, err := ix.Nearest(ctx, search.NearestQuery{Lat: 42.3580, Lon: -71.0603, Group: "pharmacy", Limit: 3})
	if err != nil || len(near.Results) == 0 {
		t.Fatalf("nearest: %+v %v", near, err)
	}
	t.Logf("nearest pharmacy: %q", near.Results[0].Name)
	rev, err := ix.Reverse(ctx, 42.3588, -71.0638, 100)
	if err != nil || rev.Address == nil {
		t.Fatalf("reverse: %+v %v", rev, err)
	}
	t.Logf("reverse: %q, %d divisions", rev.Address.Label, len(rev.Divisions))
}
