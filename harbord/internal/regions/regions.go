// Package regions builds regions.json, the countries and first-level regions the region picker and stow plan use,
// from Overture divisions GeoParquet with DuckDB.
package regions

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/duckdb/duckdb-go/v2"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/wkb"

	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/overture"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search/builder"
)

// SchemaVersion is the regions.json schema version.
const SchemaVersion = 1

// License and Attribution are the terms of Overture's divisions theme, which includes OpenStreetMap data.
const (
	License     = "ODbL-1.0"
	Attribution = "© OpenStreetMap contributors, © Overture Maps Foundation"
)

// DefaultTolerance is the simplification tolerance in degrees, about 1 km at the equator.
const DefaultTolerance = 0.01

// Options configure a build.
type Options struct {
	// Release is the Overture release id, or "" or "latest" for the newest one in the STAC manifest.
	Release  string
	STACRoot string
	// Files are the division_area GeoParquet paths or URLs. When empty they come from the release's STAC index.
	Files []string
	// Geometry adds a simplified polygon to every region. It reads the whole geometry column (several GB for the
	// world) and needs the DuckDB spatial extension.
	Geometry  bool
	Tolerance float64
	// ExtensionDir is the DuckDB extension directory; empty uses DuckDB's default.
	ExtensionDir string
	// Online lets DuckDB install missing extensions.
	Online bool
	HTTP   *http.Client
	Log    *slog.Logger
	Now    func() time.Time
}

var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

// Build reads the countries, dependencies and regions of the division_area files and returns the region list.
func Build(ctx context.Context, o Options) (*manifest.RegionsFile, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Tolerance <= 0 {
		o.Tolerance = DefaultTolerance
	}
	release := o.Release
	if release == "latest" {
		release = ""
	}
	files := o.Files
	if len(files) == 0 {
		root := o.STACRoot
		if root == "" {
			root = overture.STACRoot
		}
		client := o.HTTP
		if client == nil {
			client = http.DefaultClient
		}
		var err error
		if release, err = overture.Resolve(ctx, client, root, release); err != nil {
			return nil, fmt.Errorf("overture release: %w", err)
		}
		index, err := fetchIndex(ctx, client, builder.IndexURL(root, release))
		if err != nil {
			return nil, fmt.Errorf("overture %s STAC index: %w", release, err)
		}
		defer os.RemoveAll(filepath.Dir(index))
		found, err := builder.SelectFiles(ctx, index, []string{builder.DivisionArea}, [4]float64{-180, -90, 180, 90}, "aws")
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			files = append(files, f.URL)
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("release %s lists no division_area files", release)
		}
		o.Log.Info("division_area files", "release", release, "files", len(files))
	}

	db, err := open(ctx, o, files)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	cols, err := columns(ctx, db, files[0])
	if err != nil {
		return nil, fmt.Errorf("division_area schema: %w", err)
	}
	for _, c := range []string{"division_id", "subtype", "country", "names", "bbox", "geometry"} {
		if _, ok := cols[c]; !ok {
			return nil, fmt.Errorf("division_area has no %s column", c)
		}
	}

	divs, err := read(ctx, db, o, files, cols)
	if err != nil {
		return nil, err
	}
	if !o.Geometry {
		if err := readCrossing(ctx, db, files, cols, divs); err != nil {
			o.Log.Warn("antimeridian boxes stay world-wide", "err", err)
		}
	}
	regions, skipped := assemble(divs, o.Geometry)
	if skipped > 0 {
		o.Log.Info("skipped divisions without a name, box or valid country code", "count", skipped)
	}
	now := o.Now().UTC().Truncate(time.Second)
	return &manifest.RegionsFile{SchemaVersion: SchemaVersion, Version: now.Format(manifest.VersionLayout), BuiltAt: now,
		Release: release, License: License, Attribution: Attribution, Regions: regions}, nil
}

// fetchIndex downloads the release's STAC item index to a temporary directory.
func fetchIndex(ctx context.Context, client *http.Client, url string) (string, error) {
	body, _, err := download.Get(ctx, client, url, nil, 256<<20)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "harbor-regions-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "collections.parquet")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return path, nil
}

func open(ctx context.Context, o Options, files []string) (*sql.DB, error) {
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	set := []string{"SET autoinstall_known_extensions = false", "SET autoload_known_extensions = false",
		"SET enable_progress_bar = false"}
	if o.ExtensionDir != "" {
		set = append(set, "SET extension_directory = "+quote(o.ExtensionDir))
	}
	for _, s := range set {
		if _, err := db.ExecContext(ctx, s); err != nil {
			db.Close()
			return nil, fmt.Errorf("duckdb %s: %w", s, err)
		}
	}
	var exts []string
	for _, f := range files {
		if strings.Contains(f, "://") {
			exts = append(exts, "httpfs")
			break
		}
	}
	if o.Geometry {
		exts = append(exts, "spatial")
	}
	for _, ext := range exts {
		if err := load(ctx, db, ext, o.Online); err != nil {
			db.Close()
			return nil, fmt.Errorf("duckdb %s extension: %w", ext, err)
		}
	}
	for _, s := range []string{"SET s3_region = 'us-west-2'", "SET http_retries = 5", "SET http_timeout = 120"} {
		_, _ = db.ExecContext(ctx, s)
	}
	return db, nil
}

func load(ctx context.Context, db *sql.DB, ext string, install bool) error {
	if _, err := db.ExecContext(ctx, "LOAD "+ext); err == nil || !install {
		return err
	}
	if _, err := db.ExecContext(ctx, "INSTALL "+ext); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, "LOAD "+ext)
	return err
}

func columns(ctx context.Context, db *sql.DB, file string) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT column_name, column_type FROM (DESCRIBE SELECT * FROM read_parquet("+quote(file)+"))")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]string{}
	for rows.Next() {
		var n, t string
		if err := rows.Scan(&n, &t); err != nil {
			return nil, err
		}
		cols[n] = t
	}
	return cols, rows.Err()
}

// division accumulates the land rows of one division.
type division struct {
	id, subtype, country, primary string
	common                        map[string]string
	adminLevel                    *int
	box                           [4]float64   // west, south, east, north around every row's bbox column
	rows                          [][4]float64 // each row's bbox column
	geom                          orb.MultiPolygon
}

func source(files []string) string {
	q := make([]string, len(files))
	for i, f := range files {
		q[i] = quote(f)
	}
	return "read_parquet([" + strings.Join(q, ", ") + "], union_by_name = true)"
}

// landFilter keeps land areas; maritime areas extend countries out to sea.
func landFilter(cols map[string]string) string {
	if _, ok := cols["class"]; ok {
		return "coalesce(class, 'land') = 'land'"
	}
	if _, ok := cols["is_land"]; ok {
		return "coalesce(is_land, true)"
	}
	return "true"
}

func typedGeometry(cols map[string]string) bool {
	return strings.HasPrefix(strings.ToUpper(cols["geometry"]), "GEOMETRY")
}

func read(ctx context.Context, db *sql.DB, o Options, files []string, cols map[string]string) (map[string]*division, error) {
	common := "NULL::VARCHAR"
	if strings.Contains(strings.ToLower(cols["names"]), "common") {
		common = "CAST(to_json(names.common) AS VARCHAR)"
	}
	level := "NULL::INTEGER"
	if _, ok := cols["admin_level"]; ok {
		level = "CAST(admin_level AS INTEGER)"
	}
	geom := "NULL::BLOB"
	if o.Geometry {
		g := "geometry"
		if !typedGeometry(cols) {
			g = "ST_GeomFromWKB(geometry)"
		}
		// Simplify, buffer by more than simplifying moved the outline, then tidy the buffer's corners by less, so the
		// result still contains the whole land area.
		t := o.Tolerance
		geom = fmt.Sprintf("ST_AsWKB(ST_SimplifyPreserveTopology(ST_Buffer(ST_SimplifyPreserveTopology(%s, %s), %s, 2), %s))",
			g, num(t), num(1.5*t), num(t/2))
	}
	q := fmt.Sprintf(`SELECT division_id, subtype, country, names."primary", %s, %s,
		bbox.xmin, bbox.ymin, bbox.xmax, bbox.ymax, %s
		FROM %s WHERE subtype IN ('country', 'dependency', 'region') AND division_id IS NOT NULL AND %s`,
		common, level, geom, source(files), landFilter(cols))
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("read division_area: %w", err)
	}
	defer rows.Close()
	divs := map[string]*division{}
	for rows.Next() {
		var (
			id, subtype                  string
			country, primary, commonJSON sql.NullString
			lvl                          sql.NullInt64
			xmin, ymin, xmax, ymax       sql.NullFloat64
			g                            []byte
		)
		if err := rows.Scan(&id, &subtype, &country, &primary, &commonJSON, &lvl, &xmin, &ymin, &xmax, &ymax, &g); err != nil {
			return nil, err
		}
		d := divs[id]
		if d == nil {
			d = &division{id: id, subtype: subtype, country: country.String, primary: primary.String,
				box: [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}}
			if commonJSON.Valid {
				_ = json.Unmarshal([]byte(commonJSON.String), &d.common)
			}
			if lvl.Valid {
				v := int(lvl.Int64)
				d.adminLevel = &v
			}
			divs[id] = d
		}
		if xmin.Valid && ymin.Valid && xmax.Valid && ymax.Valid {
			r := [4]float64{xmin.Float64, ymin.Float64, xmax.Float64, ymax.Float64}
			d.rows = append(d.rows, r)
			d.box = [4]float64{min(d.box[0], r[0]), min(d.box[1], r[1]), max(d.box[2], r[2]), max(d.box[3], r[3])}
		}
		if len(g) > 0 {
			if err := d.addWKB(g); err != nil {
				return nil, fmt.Errorf("division %s geometry: %w", id, err)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read division_area: %w", err)
	}
	return divs, nil
}

func (d *division) addWKB(b []byte) error {
	g, err := wkb.Unmarshal(b)
	if err != nil {
		return err
	}
	var add func(g orb.Geometry)
	add = func(g orb.Geometry) {
		switch g := g.(type) {
		case orb.Polygon:
			d.geom = append(d.geom, g)
		case orb.MultiPolygon:
			d.geom = append(d.geom, g...)
		case orb.Collection:
			for _, c := range g {
				add(c)
			}
		}
	}
	add(g)
	return nil
}

// crosses reports whether a bbox column box is wider than half the world. Overture writes plain min/max boxes, so an
// area with parts on both sides of the antimeridian gets one that spans nearly every longitude. Areas that reach the
// South Pole really do span them all.
func crosses(b [4]float64) bool { return b[2]-b[0] > 180 && b[1] > -89.9 }

func (d *division) crossing() bool {
	for _, r := range d.rows {
		if crosses(r) {
			return true
		}
	}
	return false
}

// readCrossing reads the geometry of the few areas whose box is wider than half the world, so their box can wrap the
// antimeridian instead. The sign tests on the bbox let DuckDB skip row groups that lie in one hemisphere.
func readCrossing(ctx context.Context, db *sql.DB, files []string, cols map[string]string, divs map[string]*division) error {
	var ids []string
	for id, d := range divs {
		if d.crossing() {
			ids = append(ids, quote(id))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	sort.Strings(ids)
	g := "geometry"
	if typedGeometry(cols) {
		g = "ST_AsWKB(geometry)"
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT division_id, %s FROM %s
		WHERE bbox.xmin < 0 AND bbox.xmax > 0 AND bbox.xmax - bbox.xmin > 180 AND bbox.ymin > -89.9
		AND division_id IN (%s) AND %s`,
		g, source(files), strings.Join(ids, ", "), landFilter(cols)))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var b []byte
		if err := rows.Scan(&id, &b); err != nil {
			return err
		}
		if d := divs[id]; d != nil && len(b) > 0 {
			if err := d.addWKB(b); err != nil {
				return fmt.Errorf("division %s geometry: %w", id, err)
			}
		}
	}
	return rows.Err()
}

func (d *division) name() string {
	if n := d.common["en"]; n != "" {
		return n
	}
	return d.primary
}

// bbox is the box around the division's land. It wraps the antimeridian (west > east) when that is narrower. Rows
// whose bbox column spans every longitude count by their geometry instead; without it the box spans the world.
func (d *division) bbox() ([4]float64, bool) {
	var boxes [][4]float64
	crossing := false
	for _, r := range d.rows {
		if crosses(r) {
			crossing = true
			continue
		}
		boxes = append(boxes, r)
	}
	if crossing && len(d.geom) == 0 {
		return outward(d.box), true
	}
	for _, p := range d.geom {
		if len(p) > 0 && len(p[0]) > 0 {
			b := p[0].Bound()
			boxes = append(boxes, [4]float64{b.Min[0], b.Min[1], b.Max[0], b.Max[1]})
		}
	}
	b, ok := wrapBBox(boxes)
	if !ok {
		return [4]float64{}, false
	}
	return outward(b), true
}

// assemble turns the divisions into sorted region entries, linking each region to its country. It returns the
// number of divisions it left out.
func assemble(divs map[string]*division, withGeometry bool) ([]manifest.RegionEntry, int) {
	countries := map[string][]*division{}
	for _, d := range divs {
		if d.subtype != "region" {
			countries[d.country] = append(countries[d.country], d)
		}
	}
	for _, cs := range countries {
		// Prefer a country over a dependency with the same code, then the larger area.
		sort.Slice(cs, func(i, j int) bool {
			if (cs[i].subtype == "country") != (cs[j].subtype == "country") {
				return cs[i].subtype == "country"
			}
			if ai, aj := area(cs[i].box), area(cs[j].box); ai != aj {
				return ai > aj
			}
			return cs[i].id < cs[j].id
		})
	}
	var out []manifest.RegionEntry
	skipped := 0
	for _, d := range divs {
		name := d.name()
		box, ok := d.bbox()
		if !countryRe.MatchString(d.country) || name == "" || !ok {
			skipped++
			continue
		}
		e := manifest.RegionEntry{ID: d.id, Name: name, Subtype: "country", Country: d.country, BBox: box,
			AdminLevel: d.adminLevel}
		if d.primary != "" && d.primary != name {
			e.LocalName = d.primary
		}
		if d.subtype == "region" {
			e.Subtype = "region"
			if p := parent(countries[d.country], d); p != nil {
				pn := p.name()
				e.ParentName, e.ParentID = &pn, p.id
			}
		}
		if withGeometry {
			e.Geometry = encodeGeometry(d.geom)
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Country != b.Country {
			return a.Country < b.Country
		}
		if a.Subtype != b.Subtype {
			return a.Subtype == "country"
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID < b.ID
	})
	return out, skipped
}

// parent is the country whose box holds the region's centre, else the first candidate.
func parent(cands []*division, r *division) *division {
	if len(cands) == 0 {
		return nil
	}
	cx, cy := (r.box[0]+r.box[2])/2, (r.box[1]+r.box[3])/2
	for _, c := range cands {
		if cx >= c.box[0] && cx <= c.box[2] && cy >= c.box[1] && cy <= c.box[3] {
			return c
		}
	}
	return cands[0]
}

func area(b [4]float64) float64 {
	if math.IsInf(b[0], 0) {
		return 0
	}
	return (b[2] - b[0]) * (b[3] - b[1])
}

// wrapBBox is the smallest box (west, south, east, north) around the boxes. It crosses the antimeridian (west > east)
// when that is narrower, leaving out the widest band of longitudes no box touches.
func wrapBBox(boxes [][4]float64) ([4]float64, bool) {
	type span struct{ w, e float64 }
	var spans []span
	south, north := math.Inf(1), math.Inf(-1)
	for _, b := range boxes {
		if b[0] > b[2] || b[1] > b[3] {
			continue
		}
		spans = append(spans, span{max(b[0], -180), min(b[2], 180)})
		south, north = min(south, b[1]), max(north, b[3])
	}
	if len(spans) == 0 {
		return [4]float64{}, false
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].w < spans[j].w })
	merged := []span{spans[0]}
	for _, s := range spans[1:] {
		last := &merged[len(merged)-1]
		if s.w <= last.e {
			last.e = max(last.e, s.e)
			continue
		}
		merged = append(merged, s)
	}
	first, last := merged[0], merged[len(merged)-1]
	gap, west, east := first.w+360-last.e, first.w, last.e
	for i := 1; i < len(merged); i++ {
		if g := merged[i].w - merged[i-1].e; g > gap {
			gap, west, east = g, merged[i].w, merged[i-1].e
		}
	}
	return [4]float64{west, max(south, -90), east, min(north, 90)}, true
}

const scale = 1e4

// outward rounds a box out to four decimals (about 11 m) so it still holds the area.
func outward(b [4]float64) [4]float64 {
	return [4]float64{
		max(math.Floor(b[0]*scale)/scale, -180), max(math.Floor(b[1]*scale)/scale, -90),
		min(math.Ceil(b[2]*scale)/scale, 180), min(math.Ceil(b[3]*scale)/scale, 90),
	}
}

// encodeGeometry rounds and clamps the polygons to four decimals and writes them as a GeoJSON Polygon or
// MultiPolygon, dropping rings that collapse.
func encodeGeometry(mp orb.MultiPolygon) json.RawMessage {
	var out orb.MultiPolygon
	for _, p := range mp {
		var poly orb.Polygon
		for i, r := range p {
			ring := make(orb.Ring, 0, len(r))
			for _, pt := range r {
				q := orb.Point{
					min(max(math.Round(pt[0]*scale)/scale, -180), 180),
					min(max(math.Round(pt[1]*scale)/scale, -90), 90),
				}
				if n := len(ring); n > 0 && ring[n-1] == q {
					continue
				}
				ring = append(ring, q)
			}
			if len(ring) < 4 || ring[0] != ring[len(ring)-1] {
				if i == 0 {
					break
				}
				continue
			}
			poly = append(poly, ring)
		}
		if len(poly) > 0 {
			out = append(out, poly)
		}
	}
	var g any
	switch len(out) {
	case 0:
		return nil
	case 1:
		g = struct {
			Type        string      `json:"type"`
			Coordinates orb.Polygon `json:"coordinates"`
		}{"Polygon", out[0]}
	default:
		g = struct {
			Type        string           `json:"type"`
			Coordinates orb.MultiPolygon `json:"coordinates"`
		}{"MultiPolygon", out}
	}
	b, err := json.Marshal(g)
	if err != nil {
		return nil
	}
	return b
}

// Encode writes regions.json with one region per line, so the file diffs well between builds.
func Encode(w io.Writer, f *manifest.RegionsFile) error {
	head := *f
	head.Regions = nil
	hb, err := json.Marshal(head)
	if err != nil {
		return err
	}
	// The header ends with "regions":null}; open the array in its place.
	hb, ok := bytes.CutSuffix(hb, []byte("null}"))
	if !ok {
		return errors.New("unexpected regions.json header")
	}
	var buf bytes.Buffer
	buf.Write(hb)
	buf.WriteString("[")
	for i := range f.Regions {
		rb, err := json.Marshal(f.Regions[i])
		if err != nil {
			return err
		}
		if i > 0 {
			buf.WriteString(",")
		}
		buf.WriteString("\n")
		buf.Write(rb)
	}
	buf.WriteString("\n]}\n")
	_, err = w.Write(buf.Bytes())
	return err
}

// Validate checks the invariants the daemon and the region picker rely on.
func Validate(f *manifest.RegionsFile) error {
	if f.SchemaVersion != SchemaVersion {
		return fmt.Errorf("schema_version %d, want %d", f.SchemaVersion, SchemaVersion)
	}
	if _, err := time.Parse(manifest.VersionLayout, f.Version); err != nil {
		return fmt.Errorf("bad version %q", f.Version)
	}
	if f.License == "" || f.Attribution == "" {
		return errors.New("no license or attribution")
	}
	if len(f.Regions) == 0 {
		return errors.New("no regions")
	}
	seen := map[string]bool{}
	for _, r := range f.Regions {
		switch {
		case r.ID == "" || seen[r.ID]:
			return fmt.Errorf("missing or duplicate id %q", r.ID)
		case r.Name == "":
			return fmt.Errorf("%s: no name", r.ID)
		case r.Subtype != "country" && r.Subtype != "region":
			return fmt.Errorf("%s: subtype %q", r.ID, r.Subtype)
		case !countryRe.MatchString(r.Country):
			return fmt.Errorf("%s: country %q", r.ID, r.Country)
		case r.BBox[1] > r.BBox[3] || r.BBox[0] < -180 || r.BBox[2] > 180 || r.BBox[1] < -90 || r.BBox[3] > 90:
			return fmt.Errorf("%s: bbox %v", r.ID, r.BBox)
		}
		seen[r.ID] = true
	}
	return nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func num(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }
