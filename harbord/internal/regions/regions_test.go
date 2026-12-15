package regions

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/wkb"
	"github.com/paulmach/orb/planar"

	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

type areaFx struct {
	id, division, country, subtype, class, primary, en string
	level                                              int
	geom                                               orb.Geometry
	box                                                *[4]float64 // overrides the geometry's bound
}

func rect(w, s, e, n float64) orb.Polygon {
	return orb.Polygon{{{w, s}, {e, s}, {e, n}, {w, n}, {w, s}}}
}

var (
	// Overture splits areas at the antimeridian but writes a plain min/max box around the parts.
	alaskaGeom = orb.MultiPolygon{rect(-179.2, 51, -130, 71), rect(172.4, 51, 179.8, 53)}
	worldBox   = [4]float64{-180, 51, 180, 71}
	fixture    = []areaFx{
		{id: "a-us", division: "d-us", country: "US", subtype: "country", class: "land", primary: "United States",
			en: "United States", geom: rect(-125, 24, -66, 49)},
		{id: "a-us-ak", division: "d-us", country: "US", subtype: "country", class: "land", primary: "United States",
			en: "United States", geom: alaskaGeom},
		{id: "a-us-sea", division: "d-us", country: "US", subtype: "country", class: "maritime", primary: "United States",
			geom: rect(-130, 20, -60, 50)},
		{id: "a-ma", division: "d-ma", country: "US", subtype: "region", class: "land", primary: "Massachusetts",
			en: "Massachusetts", level: 1, geom: rect(-73.5, 41.2, -69.9, 42.9)},
		{id: "a-ak", division: "d-ak", country: "US", subtype: "region", class: "land", primary: "Alaska", level: 1,
			geom: alaskaGeom, box: &worldBox},
		{id: "a-ki", division: "d-ki", country: "KI", subtype: "country", class: "land", primary: "Kiribati",
			geom: orb.MultiPolygon{rect(169.5, -3, 176.8, 3), rect(-174.5, -5, -150.2, 4.7)}},
		{id: "a-aq", division: "d-aq", country: "AQ", subtype: "country", class: "land", primary: "Antarctica",
			geom: rect(-180, -90, 180, -60)},
		{id: "a-pr", division: "d-pr", country: "PR", subtype: "dependency", class: "land", primary: "Puerto Rico",
			geom: rect(-67.3, 17.9, -65.2, 18.5)},
		{id: "a-de", division: "d-de", country: "DE", subtype: "country", class: "land", primary: "Deutschland",
			en: "Germany", geom: rect(5.9, 47.3, 15.0, 55.1)},
		{id: "a-by", division: "d-by", country: "DE", subtype: "region", class: "land", primary: "Bayern", en: "Bavaria",
			level: 1, geom: rect(8.9, 47.2, 13.9, 50.6)},
		// Fiji's rows each stay on one side of the antimeridian.
		{id: "a-fj-1", division: "d-fj", country: "FJ", subtype: "country", class: "land",
			primary: "Matanitu Tugalevu o Viti", en: "Fiji", geom: rect(177, -19, 180, -16)},
		{id: "a-fj-2", division: "d-fj", country: "FJ", subtype: "country", class: "land",
			primary: "Matanitu Tugalevu o Viti", en: "Fiji", geom: rect(-180, -17, -178.5, -16)},
		{id: "a-boston", division: "d-boston", country: "US", subtype: "locality", class: "land", primary: "Boston",
			geom: rect(-71.2, 42.2, -70.9, 42.4)},
		{id: "a-bad", division: "d-bad", country: "ZZZ", subtype: "country", class: "land", primary: "Nowhere",
			geom: rect(0, 0, 1, 1)},
	}
)

func lit(s string) string {
	if s == "" {
		return "NULL"
	}
	return quote(s)
}

func writeFixture(t *testing.T) string {
	t.Helper()
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`CREATE TABLE fx (id VARCHAR, geometry GEOMETRY, bbox STRUCT(xmin DOUBLE, xmax DOUBLE, ymin DOUBLE, ymax DOUBLE),
		country VARCHAR, subtype VARCHAR, class VARCHAR,
		names STRUCT("primary" VARCHAR, common MAP(VARCHAR, VARCHAR), rules STRUCT(variant VARCHAR, language VARCHAR, value VARCHAR)[]),
		is_land BOOLEAN, region VARCHAR, division_id VARCHAR, admin_level INTEGER)`)
	for _, a := range fixture {
		b, err := wkb.Marshal(a.geom)
		if err != nil {
			t.Fatal(err)
		}
		bd := a.geom.Bound()
		box := [4]float64{bd.Min[0], bd.Min[1], bd.Max[0], bd.Max[1]}
		if a.box != nil {
			box = *a.box
		}
		common := "NULL"
		if a.en != "" {
			common = "MAP {'en': " + quote(a.en) + "}"
		}
		exec(fmt.Sprintf(`INSERT INTO fx VALUES (%s, st_geomfromwkb(from_hex('%s')),
			{'xmin': %v, 'xmax': %v, 'ymin': %v, 'ymax': %v}, %s, %s, %s,
			{'primary': %s, 'common': %s, 'rules': NULL}, %v, NULL, %s, %d)`,
			lit(a.id), hex.EncodeToString(b), box[0], box[2], box[1], box[3], lit(a.country), lit(a.subtype), lit(a.class),
			lit(a.primary), common, a.class == "land", lit(a.division), a.level))
	}
	path := filepath.Join(t.TempDir(), "division_area.parquet")
	exec("COPY fx TO " + quote(path) + " (FORMAT parquet)")
	return path
}

var now = time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)

func build(t *testing.T, geometry bool) *manifest.RegionsFile {
	t.Helper()
	f, err := Build(context.Background(), Options{Files: []string{writeFixture(t)}, Geometry: geometry,
		Now: func() time.Time { return now }})
	if err != nil {
		if geometry && strings.Contains(err.Error(), "spatial") {
			t.Skipf("DuckDB spatial extension not installed: %v", err)
		}
		t.Fatal(err)
	}
	if err := Validate(f); err != nil {
		t.Fatal(err)
	}
	return f
}

func byID(f *manifest.RegionsFile) map[string]manifest.RegionEntry {
	m := map[string]manifest.RegionEntry{}
	for _, r := range f.Regions {
		m[r.ID] = r
	}
	return m
}

func TestBuild(t *testing.T) {
	f := build(t, false)
	if f.Version != "20261206T010203Z" || f.SchemaVersion != SchemaVersion {
		t.Errorf("header %+v", f)
	}
	var order []string
	for _, r := range f.Regions {
		order = append(order, r.ID)
		if r.Geometry != nil {
			t.Errorf("%s has geometry without --geometry", r.ID)
		}
	}
	if got, want := strings.Join(order, " "), "d-aq d-de d-by d-fj d-ki d-pr d-us d-ak d-ma"; got != want {
		t.Fatalf("regions %q, want %q", got, want)
	}
	m := byID(f)
	tests := []struct {
		id, name, local, subtype, parent string
		bbox                             [4]float64
	}{
		// The mainland row plus the Alaska geometry, wrapping the antimeridian; the maritime row is left out.
		{"d-us", "United States", "", "country", "", [4]float64{172.4, 24, -66, 71}},
		{"d-ak", "Alaska", "", "region", "United States", [4]float64{172.4, 51, -130, 71}},
		{"d-ki", "Kiribati", "", "country", "", [4]float64{169.5, -5, -150.2, 4.7}},
		{"d-aq", "Antarctica", "", "country", "", [4]float64{-180, -90, 180, -60}},
		{"d-ma", "Massachusetts", "", "region", "United States", [4]float64{-73.5, 41.2, -69.9, 42.9}},
		{"d-pr", "Puerto Rico", "", "country", "", [4]float64{-67.3, 17.9, -65.2, 18.5}},
		{"d-de", "Germany", "Deutschland", "country", "", [4]float64{5.9, 47.3, 15, 55.1}},
		{"d-by", "Bavaria", "Bayern", "region", "Germany", [4]float64{8.9, 47.2, 13.9, 50.6}},
		{"d-fj", "Fiji", "Matanitu Tugalevu o Viti", "country", "", [4]float64{177, -19, -178.5, -16}},
	}
	for _, tt := range tests {
		r := m[tt.id]
		parent := ""
		if r.ParentName != nil {
			parent = *r.ParentName
		}
		if r.Name != tt.name || r.LocalName != tt.local || r.Subtype != tt.subtype || parent != tt.parent || r.BBox != tt.bbox {
			t.Errorf("%s = %+v (parent %q)", tt.id, r, parent)
		}
	}
	if m["d-ma"].ParentID != "d-us" || m["d-by"].ParentID != "d-de" || m["d-us"].ParentID != "" {
		t.Errorf("parent ids %q %q %q", m["d-ma"].ParentID, m["d-by"].ParentID, m["d-us"].ParentID)
	}
	if l := m["d-ma"].AdminLevel; l == nil || *l != 1 {
		t.Errorf("admin_level %v", l)
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	f := build(t, false)
	var buf bytes.Buffer
	if err := Encode(&buf, f); err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(buf.String(), "\n")
	if !strings.Contains(head, `"license":"ODbL-1.0","attribution":"© OpenStreetMap contributors`) {
		t.Errorf("header has no licence or credit: %s", head)
	}
	if lines := strings.Count(buf.String(), "\n"); lines != len(f.Regions)+2 {
		t.Errorf("%d lines for %d regions:\n%s", lines, len(f.Regions), buf.String())
	}
	got, err := manifest.ParseRegions(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(f)
	b, _ := json.Marshal(got)
	if !bytes.Equal(a, b) {
		t.Errorf("round trip changed the file:\n%s\n%s", a, b)
	}
}

func TestBuildGeometry(t *testing.T) {
	f := build(t, true)
	m := byID(f)
	for _, a := range fixture {
		r, ok := m[a.division]
		if !ok || a.class != "land" {
			continue
		}
		var g struct {
			Type        string          `json:"type"`
			Coordinates json.RawMessage `json:"coordinates"`
		}
		if err := json.Unmarshal(r.Geometry, &g); err != nil {
			t.Fatalf("%s geometry %s: %v", r.ID, r.Geometry, err)
		}
		var mp orb.MultiPolygon
		switch g.Type {
		case "Polygon":
			var p orb.Polygon
			if err := json.Unmarshal(g.Coordinates, &p); err != nil {
				t.Fatal(err)
			}
			mp = orb.MultiPolygon{p}
		case "MultiPolygon":
			if err := json.Unmarshal(g.Coordinates, &mp); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("%s geometry type %q", r.ID, g.Type)
		}
		// The simplified outline still holds every land vertex, nudged off the world edges it was clamped to.
		var pts []orb.Point
		switch geom := a.geom.(type) {
		case orb.Polygon:
			pts = geom[0]
		case orb.MultiPolygon:
			for _, p := range geom {
				pts = append(pts, p[0]...)
			}
		}
		for _, pt := range pts {
			pt = orb.Point{min(max(pt[0], -179.999), 179.999), min(max(pt[1], -89.999), 89.999)}
			if !planar.MultiPolygonContains(mp, pt) {
				t.Errorf("%s (%s) doesn't contain %v", r.ID, a.id, pt)
			}
		}
	}
	if b := m["d-us"].BBox; b[0] < 172.3 || b[0] > 172.4 || b[2] < -66 || b[2] > -65.9 {
		t.Errorf("geometry-mode US bbox %v", b)
	}
}

func TestWrapBBox(t *testing.T) {
	tests := []struct {
		boxes [][4]float64
		want  [4]float64
	}{
		{[][4]float64{{1, 2, 3, 4}, {5, 0, 6, 1}}, [4]float64{1, 0, 6, 4}},
		{[][4]float64{{170, -20, 180, -10}, {-180, -15, -170, -5}}, [4]float64{170, -20, -170, -5}},
		// A box that already spans the world stays world-wide.
		{[][4]float64{{-180, -90, 180, 90}, {10, 0, 20, 5}}, [4]float64{-180, -90, 180, 90}},
		// Overseas parts far apart don't wrap when going the other way round is wider.
		{[][4]float64{{-61, 14, -60, 16}, {-5, 42, 9, 51}, {55, -21, 56, -20}}, [4]float64{-61, -21, 56, 51}},
	}
	for _, tt := range tests {
		if got, ok := wrapBBox(tt.boxes); !ok || got != tt.want {
			t.Errorf("wrapBBox(%v) = %v, %v; want %v", tt.boxes, got, ok, tt.want)
		}
	}
	if _, ok := wrapBBox(nil); ok {
		t.Error("empty input")
	}
}

func TestOutward(t *testing.T) {
	got := outward([4]float64{-71.123456, 42.000001, -70.000001, 180.5})
	if want := [4]float64{-71.1235, 42, -70, 90}; got != want {
		t.Errorf("outward = %v, want %v", got, want)
	}
}

func TestValidate(t *testing.T) {
	ok := func() *manifest.RegionsFile {
		return &manifest.RegionsFile{SchemaVersion: 1, Version: "20261206T010203Z", License: License,
			Attribution: Attribution, Regions: []manifest.RegionEntry{
				{ID: "a", Name: "A", Subtype: "country", Country: "AA", BBox: [4]float64{170, -10, -170, 10}}}}
	}
	if err := Validate(ok()); err != nil {
		t.Fatalf("valid file: %v", err)
	}
	for name, mut := range map[string]func(*manifest.RegionsFile){
		"schema":    func(f *manifest.RegionsFile) { f.SchemaVersion = 2 },
		"version":   func(f *manifest.RegionsFile) { f.Version = "x" },
		"empty":     func(f *manifest.RegionsFile) { f.Regions = nil },
		"license":   func(f *manifest.RegionsFile) { f.License = "" },
		"credit":    func(f *manifest.RegionsFile) { f.Attribution = "" },
		"duplicate": func(f *manifest.RegionsFile) { f.Regions = append(f.Regions, f.Regions[0]) },
		"subtype":   func(f *manifest.RegionsFile) { f.Regions[0].Subtype = "locality" },
		"country":   func(f *manifest.RegionsFile) { f.Regions[0].Country = "aa" },
		"bbox":      func(f *manifest.RegionsFile) { f.Regions[0].BBox[1] = 20 },
	} {
		f := ok()
		mut(f)
		if Validate(f) == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestSnapshotRegionParams(t *testing.T) {
	geom := json.RawMessage(`{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1],[0,0]]]}`)
	s := manifest.NewSnapshot(manifest.File{}, []manifest.RegionEntry{{ID: "d-x", Name: "X", Geometry: geom},
		{ID: "d-y", Name: "Y"}}, "bundled")
	p := model.Params{"region": map[string]any{"id": "d-x", "name": "X", "bbox": []float64{0, 0, 1, 1}}, "other": 1}
	got := s.RegionParams(p)
	r, ok := got.Region()
	if !ok || string(r.Geometry) != string(geom) || got["other"] != 1 {
		t.Fatalf("region %+v", r)
	}
	if r, _ := p.Region(); len(r.Geometry) != 0 {
		t.Error("input params changed")
	}
	for _, in := range []model.Params{{"region": map[string]any{"id": "d-y"}}, {"region": map[string]any{"id": "nope"}}, {}} {
		if out := s.RegionParams(in); fmt.Sprint(out) != fmt.Sprint(in) {
			t.Errorf("RegionParams(%v) = %v", in, out)
		}
	}
	var nilSnap *manifest.Snapshot
	if out := nilSnap.RegionParams(p); fmt.Sprint(out) != fmt.Sprint(p) {
		t.Error("nil snapshot")
	}
}
