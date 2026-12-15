package builder_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search/builder"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search/builder/buildertest"
)

func ids(t *testing.T, path, table string) []string {
	t.Helper()
	db, err := search.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id FROM ` + table + ` ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func sorted(s ...string) []string { slices.Sort(s); return s }

func TestBuildFixtures(t *testing.T) {
	var mu sync.Mutex
	var last, total int64
	var msgs []string
	path, st := buildertest.Build(t, t.TempDir(), buildertest.Region, func(o *builder.Options) {
		o.Progress = func(done, tot int64, msg string) {
			mu.Lock()
			defer mu.Unlock()
			if done < last {
				t.Errorf("progress went back from %d to %d", last, done)
			}
			last, total = done, tot
			msgs = append(msgs, msg)
		}
	})
	if last != total || total != 1000 {
		t.Errorf("progress ended at %d/%d", last, total)
	}
	if st.Spatial {
		t.Error("spatial was off")
	}
	wantPlaces := sorted(buildertest.PlaceMGH, buildertest.PlaceCVS, buildertest.PlaceCafe, buildertest.PlaceFire,
		buildertest.PlaceStar, buildertest.PlaceTufts, buildertest.PlaceShell, buildertest.PlaceInn)
	if got := ids(t, path, "places"); !slices.Equal(got, wantPlaces) {
		t.Errorf("places = %v, want %v", got, wantPlaces)
	}
	wantAddr := sorted(buildertest.AddressFruit, buildertest.AddressBeacon1, buildertest.AddressBeacon24, buildertest.AddressOBrien)
	if got := ids(t, path, "addresses"); !slices.Equal(got, wantAddr) {
		t.Errorf("addresses = %v, want %v", got, wantAddr)
	}
	wantDiv := sorted(buildertest.DivisionUS, buildertest.DivisionMA, buildertest.DivisionBoston, buildertest.DivisionBeaconHill,
		buildertest.DivisionCharlestown, buildertest.DivisionCambridge)
	if got := ids(t, path, "divisions"); !slices.Equal(got, wantDiv) {
		t.Errorf("divisions = %v, want %v", got, wantDiv)
	}
	if st.Places != 8 || st.Addresses != 4 || st.Divisions != 6 || st.Bytes <= 0 {
		t.Errorf("stats = %+v", st)
	}
	counts, err := search.VerifyFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if counts["places"] != 8 || counts["addresses"] != 4 || counts["divisions"] != 6 {
		t.Errorf("counts = %v", counts)
	}
	for _, p := range []string{path + ".build", path + ".work"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s left behind", p)
		}
	}

	db, err := search.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	meta, err := search.ReadMeta(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if meta[search.MetaRelease] != "2026-11-18.0" || meta[search.MetaSchemaVersion] != "1" || !strings.Contains(meta[search.MetaRegion], "test-boston") {
		t.Errorf("meta = %v", meta)
	}
	var name, alternates, grp, line, brand, sources string
	if err := db.QueryRow(`SELECT name, alternates, grp, address_line, coalesce(brand_name, ''), sources FROM places WHERE id = ?`,
		buildertest.PlaceMGH).Scan(&name, &alternates, &grp, &line, &brand, &sources); err != nil {
		t.Fatal(err)
	}
	if name != "Massachusetts General Hospital" || alternates != `["emergency_room"]` || grp != "hospital" ||
		line != "55 Fruit St, Boston, MA 02114" || !strings.Contains(sources, `"dataset":"meta"`) {
		t.Errorf("MGH row = %q %q %q %q %q", name, alternates, grp, line, sources)
	}
	if err := db.QueryRow(`SELECT grp, alternates FROM places WHERE id = ?`, buildertest.PlaceShell).Scan(&grp, &alternates); err != nil {
		t.Fatal(err)
	}
	if grp != "fuel" || alternates != `["convenience_store"]` {
		t.Errorf("legacy Shell row = %q %q", grp, alternates)
	}
	var label string
	if err := db.QueryRow(`SELECT label FROM addresses WHERE id = ?`, buildertest.AddressBeacon24).Scan(&label); err != nil {
		t.Fatal(err)
	}
	if label != "24 Beacon St Apt 2, Boston, MA 02108" {
		t.Errorf("label = %q", label)
	}
	var parents string
	var area []byte
	if err := db.QueryRow(`SELECT parents, area FROM divisions WHERE id = ?`, buildertest.DivisionMA).Scan(&parents, &area); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(parents, buildertest.DivisionUS) || len(area) == 0 {
		t.Errorf("synthesized Massachusetts: parents %s, area %d bytes", parents, len(area))
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM divisions_rtree`).Scan(&n); err != nil || n != 5 {
		t.Errorf("divisions with areas = %d, %v", n, err)
	}
}

func TestBuildPolygonRegion(t *testing.T) {
	east := sorted(buildertest.PlaceCVS, buildertest.PlaceCafe, buildertest.PlaceFire, buildertest.PlaceTufts)
	eastAddr := sorted(buildertest.AddressBeacon1, buildertest.AddressBeacon24)
	for _, spatial := range []string{"off", "on"} {
		t.Run(spatial, func(t *testing.T) {
			var path string
			var st *builder.Stats
			if spatial == "on" {
				dir := t.TempDir()
				o := builder.Options{Release: "r", Region: &buildertest.EastRegion, Types: buildertest.Types,
					Files: buildertest.Write(t, t.TempDir()), MinConfidence: 0.5, Out: filepath.Join(dir, "search.sqlite"),
					Spatial: "on"}
				var err error
				st, err = builder.Build(context.Background(), o)
				if err != nil {
					t.Skipf("DuckDB spatial extension not loadable offline: %v", err)
				}
				path = o.Out
			} else {
				path, st = buildertest.Build(t, t.TempDir(), buildertest.EastRegion, nil)
			}
			if st.Spatial != (spatial == "on") {
				t.Errorf("stats.Spatial = %v", st.Spatial)
			}
			if got := ids(t, path, "places"); !slices.Equal(got, east) {
				t.Errorf("places = %v, want %v", got, east)
			}
			if got := ids(t, path, "addresses"); !slices.Equal(got, eastAddr) {
				t.Errorf("addresses = %v, want %v", got, eastAddr)
			}
			divs := ids(t, path, "divisions")
			for _, id := range []string{buildertest.DivisionBoston, buildertest.DivisionBeaconHill, buildertest.DivisionMA, buildertest.DivisionUS} {
				if !slices.Contains(divs, id) {
					t.Errorf("divisions %v lack %s", divs, id)
				}
			}
			if spatial == "on" && slices.Contains(divs, buildertest.DivisionCambridge) {
				t.Error("Cambridge is outside the polygon")
			}
		})
	}
}

func TestSelectFilesAndEstimate(t *testing.T) {
	dir := t.TempDir()
	files := buildertest.Write(t, dir)
	index := buildertest.WriteIndex(t, dir, files, func(p string) string { return p })
	ctx := context.Background()
	got, err := builder.SelectFiles(ctx, index, []string{builder.Place, builder.Address}, buildertest.Region.BBox, "aws")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("selected %+v", got)
	}
	for _, f := range got {
		if f.Bytes <= 0 || f.Rows <= 0 || (f.Collection != builder.Place && f.Collection != builder.Address) {
			t.Errorf("file %+v", f)
		}
	}
	none, err := builder.SelectFiles(ctx, index, []string{builder.Place}, [4]float64{10, 10, 11, 11}, "azure")
	if err != nil || len(none) != 0 {
		t.Errorf("far away: %v %v", none, err)
	}
	// A bbox crossing the antimeridian still finds files at its western edge.
	wrap, err := builder.SelectFiles(ctx, index, []string{builder.Division}, [4]float64{170, 30, -60, 50}, "azure")
	if err != nil || len(wrap) != 1 {
		t.Errorf("antimeridian: %v %v", wrap, err)
	}

	rows, err := builder.Estimate(ctx, got, buildertest.Region.BBox, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if rows[builder.Place] <= 0 || rows[builder.Address] <= 0 {
		t.Errorf("estimate = %v", rows)
	}
}

func TestEstimateUsesRowGroups(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "grid.parquet")
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// 40,000 points on a 0.01° grid over [-72, 42, -70, 44], sorted south to north, in row groups of about 4,000.
	if _, err := db.Exec(`COPY (SELECT 'g' || i AS id, {'xmin': x, 'xmax': x, 'ymin': y, 'ymax': y} AS bbox
		FROM (SELECT i, -72 + (i % 200) * 0.01 AS x, 42 + (i // 200) * 0.01 AS y FROM range(40000) t(i)) ORDER BY y, x)
		TO '` + path + `' (FORMAT parquet, ROW_GROUP_SIZE 4096)`); err != nil {
		t.Fatal(err)
	}
	box := [4]float64{-71.105, 42.325, -71.005, 42.405}
	var actual int64
	if err := db.QueryRow(`SELECT count(*) FROM read_parquet('` + path + `') WHERE bbox.xmin <= -71.005 AND bbox.xmax >= -71.105
		AND bbox.ymin <= 42.405 AND bbox.ymax >= 42.325`).Scan(&actual); err != nil {
		t.Fatal(err)
	}
	files := []builder.File{{Collection: builder.Place, URL: path, Rows: 40000, BBox: [4]float64{-72, 42, -70, 44}}}
	rows, err := builder.Estimate(context.Background(), files, box, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if rows[builder.Place] != actual {
		t.Errorf("exact estimate %d, actual %d", rows[builder.Place], actual)
	}

	defer builder.SetExactRows(0)()
	rows, err = builder.Estimate(context.Background(), files, box, "", false)
	if err != nil {
		t.Fatal(err)
	}
	est := rows[builder.Place]
	// The whole-file estimate would be 40,000 × 0.05 × 0.04 = 80; row groups narrow it to the right band.
	if est < actual/2 || est > actual*2 {
		t.Errorf("row-group estimate %d, actual %d", est, actual)
	}
	t.Logf("row-group estimate %d, actual %d", est, actual)
}

// TestBuildOverHTTP reads the fixtures through DuckDB's httpfs extension from a local server. It needs httpfs already
// installed in DuckDB's default extension directory and skips otherwise.
func TestBuildOverHTTP(t *testing.T) {
	src := t.TempDir()
	files := buildertest.Write(t, src)
	srv := httptest.NewServer(http.FileServer(http.Dir(src)))
	defer srv.Close()
	remote := map[string][]string{}
	var est []builder.File
	for c, fs := range files {
		for _, f := range fs {
			u := srv.URL + "/" + filepath.Base(f)
			remote[c] = append(remote[c], u)
			est = append(est, builder.File{Collection: c, URL: u, BBox: [4]float64{-180, -90, 180, 90}})
		}
	}
	out := filepath.Join(t.TempDir(), "search.sqlite")
	st, err := builder.Build(context.Background(), builder.Options{Release: "r", Region: &buildertest.Region,
		Types: buildertest.Types, Files: remote, MinConfidence: 0.5, Out: out, Spatial: "off"})
	if err != nil {
		if strings.Contains(err.Error(), "httpfs") {
			t.Skipf("DuckDB httpfs extension not loadable offline: %v", err)
		}
		t.Fatal(err)
	}
	if st.Places != 8 || st.Addresses != 4 || st.Divisions != 6 {
		t.Errorf("stats = %+v", st)
	}
	rows, err := builder.Estimate(context.Background(), est, buildertest.Region.BBox, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if rows[builder.Place] <= 0 {
		t.Errorf("remote estimate = %v", rows)
	}
}

func TestBuildErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := builder.Build(ctx, builder.Options{Out: filepath.Join(t.TempDir(), "x")}); err == nil {
		t.Error("no region accepted")
	}
	if _, err := builder.Build(ctx, builder.Options{Region: &buildertest.Region, Types: []string{"base/land"},
		Out: filepath.Join(t.TempDir(), "x")}); err == nil {
		t.Error("no supported types accepted")
	}
	out := filepath.Join(t.TempDir(), "search.sqlite")
	_, err := builder.Build(ctx, builder.Options{Region: &buildertest.Region, Types: buildertest.Types, Spatial: "off",
		Files: map[string][]string{builder.Place: {filepath.Join(t.TempDir(), "missing.parquet")}}, Out: out})
	if err == nil {
		t.Error("missing file accepted")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("failed build left an index behind")
	}
}

// TestEstimateStalledServer checks that Estimate returns when its context ends while DuckDB waits on a server that
// never answers. It needs httpfs already installed and skips otherwise.
func TestEstimateStalledServer(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	files := []builder.File{{Collection: builder.Place, URL: srv.URL + "/stalled.parquet", BBox: [4]float64{-180, -90, 180, 90}}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	_, err := builder.Estimate(ctx, files, buildertest.Region.BBox, "", false)
	if err != nil && strings.Contains(err.Error(), "httpfs") {
		t.Skipf("DuckDB httpfs extension not loadable offline: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context deadline", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Estimate took %s after a 1s deadline", d)
	}
}
