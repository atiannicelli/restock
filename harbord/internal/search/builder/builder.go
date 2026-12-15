// Package builder builds the offline search index (search.sqlite) from Overture GeoParquet with DuckDB.
package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/wkb"
	"github.com/paulmach/orb/encoding/wkt"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
)

// Overture collections the builder reads.
const (
	Place        = "place"
	Address      = "address"
	Division     = "division"
	DivisionArea = "division_area"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// Options configure a build.
type Options struct {
	Release string
	Region  *model.Region
	// Types are the manifest types ("places/place", "addresses/address", "divisions/division",
	// "divisions/division_area"). Any divisions type reads both divisions and their areas.
	Types []string
	// Files are the GeoParquet paths or URLs of each collection (Place, Address, Division, DivisionArea).
	Files         map[string][]string
	MinConfidence float64
	// Out is the search.sqlite to write.
	Out string
	// WorkDir holds DuckDB's staging database and spill files; it defaults to Out + ".work" and is removed afterwards.
	WorkDir string
	// ExtensionDir is DuckDB's extension directory (DuckDB's default when empty).
	ExtensionDir string
	// Online lets DuckDB install missing extensions.
	Online bool
	// Spatial is auto (use the DuckDB spatial extension when it loads and the region has a polygon), on or off.
	Spatial     string
	MemoryLimit string
	Threads     int
	Progress    core.Progress
	Log         *slog.Logger
}

// Stats describe a finished build.
type Stats struct {
	Places    int64 `json:"places"`
	Addresses int64 `json:"addresses"`
	Divisions int64 `json:"divisions"`
	// Staged counts the rows DuckDB read inside the region's bounding box, per collection.
	Staged   map[string]int64 `json:"staged"`
	Bytes    int64            `json:"bytes"`
	Spatial  bool             `json:"spatial"`
	Duration time.Duration    `json:"duration"`
}

// Collections returns the Overture collections a list of manifest types needs.
func Collections(types []string) []string {
	var out []string
	add := func(c string) {
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	for _, t := range types {
		switch t {
		case "places/place":
			add(Place)
		case "addresses/address":
			add(Address)
		case "divisions/division", "divisions/division_area":
			add(Division)
			add(DivisionArea)
		}
	}
	return out
}

const (
	stageWeight = 600
	loadWeight  = 350
	totalWork   = 1000
)

type build struct {
	o        Options
	log      *slog.Logger
	cov      *search.Coverage
	d        *duck
	w        *writer
	stats    *Stats
	progress core.Progress
	staged   int64
	loaded   int64
}

// Build reads the region's rows from the GeoParquet files and writes o.Out.
func Build(ctx context.Context, o Options) (*Stats, error) {
	start := time.Now()
	if o.Region == nil {
		return nil, errors.New("search build: no region")
	}
	if o.Out == "" {
		return nil, errors.New("search build: no output path")
	}
	cov, err := search.NewCoverage(o.Region)
	if err != nil {
		return nil, fmt.Errorf("search build: %w", err)
	}
	b := &build{o: o, log: o.Log, cov: cov, stats: &Stats{Staged: map[string]int64{}}, progress: o.Progress}
	if b.log == nil {
		b.log = discard
	}
	if b.progress == nil {
		b.progress = func(int64, int64, string) {}
	}
	work := o.WorkDir
	if work == "" {
		work = o.Out + ".work"
	}
	if err := os.MkdirAll(filepath.Join(work, "duckdb-tmp"), 0o755); err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	if err := os.MkdirAll(filepath.Dir(o.Out), 0o755); err != nil {
		return nil, err
	}

	colls := Collections(o.Types)
	if !slices.Contains(colls, Place) && !slices.Contains(colls, Address) && !slices.Contains(colls, Division) {
		return nil, errors.New("search build: no supported types")
	}
	remote := false
	for _, c := range colls {
		for _, f := range o.Files[c] {
			remote = remote || isRemote(f)
		}
	}
	spatial := o.Spatial
	if spatial != "on" && len(cov.Poly) == 0 {
		spatial = "off"
	}
	stage := filepath.Join(work, "stage.duckdb")
	os.Remove(stage)
	b.d, err = openDuck(ctx, duckConfig{Path: stage, ExtensionDir: o.ExtensionDir, TempDir: filepath.Join(work, "duckdb-tmp"),
		MemoryLimit: o.MemoryLimit, Threads: o.Threads, Online: o.Online, HTTP: remote, Spatial: spatial}, b.log)
	if err != nil {
		return nil, fmt.Errorf("search build: %w", err)
	}
	defer b.d.Close()
	b.stats.Spatial = b.d.spatial

	if err := b.stageAll(ctx, colls); err != nil {
		return nil, fmt.Errorf("search build: %w", err)
	}
	tmp := o.Out + ".build"
	b.w, err = newWriter(ctx, tmp)
	if err != nil {
		return nil, fmt.Errorf("search build: %w", err)
	}
	done := false
	defer func() {
		if !done {
			b.w.close(true)
		}
	}()
	cats, groups, err := b.loadPlaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("search build: places: %w", err)
	}
	if err := b.loadAddresses(ctx); err != nil {
		return nil, fmt.Errorf("search build: addresses: %w", err)
	}
	if err := b.loadDivisions(ctx); err != nil {
		return nil, fmt.Errorf("search build: divisions: %w", err)
	}
	b.d.Close()
	os.Remove(stage)
	os.Remove(stage + ".wal")
	b.progress(stageWeight+loadWeight, totalWork, "Optimizing the search index")
	region, _ := json.Marshal(o.Region)
	types, _ := json.Marshal(o.Types)
	counts, _ := json.Marshal(map[string]int64{"places": b.stats.Places, "addresses": b.stats.Addresses, "divisions": b.stats.Divisions})
	meta := map[string]string{
		search.MetaSchemaVersion: strconv.Itoa(search.SchemaVersion),
		search.MetaRelease:       o.Release,
		search.MetaRegion:        string(region),
		search.MetaBuiltAt:       time.Now().UTC().Format(time.RFC3339),
		search.MetaCounts:        string(counts),
		search.MetaTypes:         string(types),
		search.MetaMinConfidence: strconv.FormatFloat(o.MinConfidence, 'f', -1, 64),
	}
	done = true
	if err := b.w.finish(ctx, o.Out, meta, cats, groups); err != nil {
		os.Remove(o.Out)
		return nil, fmt.Errorf("search build: %w", err)
	}
	if fi, err := os.Stat(o.Out); err == nil {
		b.stats.Bytes = fi.Size()
	}
	b.stats.Duration = time.Since(start)
	b.progress(totalWork, totalWork, "Search index built")
	b.log.Info("search index built", "places", b.stats.Places, "addresses", b.stats.Addresses,
		"divisions", b.stats.Divisions, "bytes", b.stats.Bytes, "spatial", b.stats.Spatial, "took", b.stats.Duration)
	return b.stats, nil
}

func stageTable(c string) string { return "stage_" + c }

// stageAll copies each collection's rows inside the region's bounding box into the local DuckDB staging database,
// one source file at a time, so later reads are local and bounded in memory.
func (b *build) stageAll(ctx context.Context, colls []string) error {
	var total, done int
	for _, c := range colls {
		total += len(b.o.Files[c])
	}
	var poly string
	if b.d.spatial && len(b.cov.Poly) > 0 {
		poly = wkt.MarshalString(b.cov.Poly)
	}
	for _, c := range colls {
		t := stageTable(c)
		if _, err := b.d.db.ExecContext(ctx, `CREATE TABLE `+t+` (j VARCHAR, g BLOB, xmin DOUBLE, ymin DOUBLE, xmax DOUBLE, ymax DOUBLE)`); err != nil {
			return err
		}
		for _, f := range b.o.Files[c] {
			b.progress(int64(stageWeight*done/max(total, 1)), totalWork, fmt.Sprintf("Reading %s data (%d of %d files)", strings.ReplaceAll(c, "_", " "), done+1, total))
			q, err := b.stageQuery(ctx, c, f, poly)
			if err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
			res, err := b.d.db.ExecContext(ctx, `INSERT INTO `+t+` `+q)
			if err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
			n, _ := res.RowsAffected()
			b.stats.Staged[c] += n
			done++
		}
		b.staged += b.stats.Staged[c]
	}
	b.progress(stageWeight, totalWork, "Indexing")
	return nil
}

func (b *build) stageQuery(ctx context.Context, c, file, poly string) (string, error) {
	cols, err := b.d.columns(ctx, file)
	if err != nil {
		return "", err
	}
	if _, ok := cols["bbox"]; !ok {
		return "", errors.New("no bbox column")
	}
	var fields []field
	where := []string{bboxFilter(b.cov.BBox)}
	switch c {
	case Place:
		fields = placeFields
		if _, ok := cols["confidence"]; ok {
			where = append(where, "(confidence IS NULL OR confidence >= "+num(b.o.MinConfidence)+")")
		}
		if _, ok := cols["operating_status"]; ok {
			where = append(where, "(operating_status IS NULL OR operating_status <> 'permanently_closed')")
		}
	case Address:
		fields = addressFields
	case Division:
		fields = divisionFields
	case DivisionArea:
		fields = areaFields
	}
	g := wkbExpr(cols)
	if poly != "" && c != Division && cols["geometry"] != "" {
		where = append(where, fmt.Sprintf("ST_Intersects(ST_GeomFromWKB(%s), ST_GeomFromText(%s))", g, quote(poly)))
	}
	return fmt.Sprintf(`SELECT %s, %s, bbox.xmin, bbox.ymin, bbox.xmax, bbox.ymax FROM read_parquet(%s) WHERE %s`,
		jsonObject(cols, fields), g, quote(file), strings.Join(where, " AND ")), nil
}

type stageRow struct {
	j   string
	g   []byte
	box [4]float64
}

// each reads a staging table in rowid order, size rows at a time.
func (b *build) each(ctx context.Context, c string, size int, fn func([]stageRow) error) error {
	n := b.stats.Staged[c]
	for lo := int64(0); lo < n; lo += int64(size) {
		rows, err := b.d.db.QueryContext(ctx, `SELECT j, g, xmin, ymin, xmax, ymax FROM `+stageTable(c)+
			` WHERE rowid >= ? AND rowid < ? ORDER BY rowid`, lo, lo+int64(size))
		if err != nil {
			return err
		}
		batch := make([]stageRow, 0, size)
		for rows.Next() {
			var r stageRow
			var j *string
			var box [4]*float64
			if err := rows.Scan(&j, &r.g, &box[0], &box[1], &box[2], &box[3]); err != nil {
				rows.Close()
				return err
			}
			if j != nil {
				r.j = *j
			}
			for i, v := range box {
				if v != nil {
					r.box[i] = *v
				}
			}
			batch = append(batch, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if err := fn(batch); err != nil {
			return err
		}
		b.loaded += int64(len(batch))
		b.progress(stageWeight+int64(float64(loadWeight)*float64(b.loaded)/float64(max(b.staged, 1))), totalWork,
			fmt.Sprintf("Indexing %s data", strings.ReplaceAll(c, "_", " ")))
	}
	return nil
}

// point returns a staged point's coordinates from its WKB, or its bbox centre.
func point(r stageRow) (float64, float64) {
	if len(r.g) > 0 {
		if g, err := wkb.Unmarshal(r.g); err == nil {
			if p, ok := g.(orb.Point); ok {
				return p[0], p[1]
			}
		}
	}
	return (r.box[0] + r.box[2]) / 2, (r.box[1] + r.box[3]) / 2
}

func (b *build) loadPlaces(ctx context.Context) (map[string]catCount, map[string]int, error) {
	cats, groups := map[string]catCount{}, map[string]int{}
	seen := map[string]bool{}
	var rowid int64
	err := b.each(ctx, Place, 20000, func(batch []stageRow) error {
		for _, r := range batch {
			lon, lat := point(r)
			if !b.cov.Contains(lon, lat) {
				continue
			}
			p, ok := decodePlace(r.j, lon, lat)
			if !ok || seen[p.id] {
				continue
			}
			seen[p.id] = true
			rowid++
			if err := b.writePlace(ctx, rowid, p); err != nil {
				return err
			}
			if p.category != "" {
				c := cats[p.category]
				c.grp = p.grp
				c.n++
				cats[p.category] = c
			}
			if p.grp != "" {
				groups[p.grp]++
			}
		}
		return nil
	})
	b.stats.Places = rowid
	return cats, groups, err
}

func (b *build) writePlace(ctx context.Context, rowid int64, p *place) error {
	w := b.w
	if err := w.exec(ctx, search.InsertPlace, rowid, p.id, p.name, p.namesJSON, nullable(p.category),
		mustJSON(p.alternates), nullable(p.grp), p.confidence, nil, nil, nil, nullable(p.postcode), nullable(p.locality),
		nullable(p.region), nullable(p.country), nullable(p.freeform), nullable(p.addressLine), mustJSON(p.phones),
		mustJSON(p.websites), mustJSON(p.emails), nullable(p.brandName), nullable(p.brandWikidata), p.sourcesJSON,
		p.lon, p.lat); err != nil {
		return err
	}
	for _, c := range p.cats {
		if err := w.exec(ctx, search.InsertPlaceCategory, c, rowid); err != nil {
			return err
		}
	}
	if err := w.exec(ctx, search.InsertPlaceFTS, rowid, p.ftsName, p.ftsCategory, p.ftsAdr); err != nil {
		return err
	}
	if err := w.exec(ctx, search.InsertPlaceRTree, rowid, p.lon, p.lon, p.lat, p.lat, nullable(p.grp)); err != nil {
		return err
	}
	return w.row(ctx)
}

func (b *build) loadAddresses(ctx context.Context) error {
	var rowid int64
	err := b.each(ctx, Address, 50000, func(batch []stageRow) error {
		for _, r := range batch {
			lon, lat := point(r)
			if !b.cov.Contains(lon, lat) {
				continue
			}
			a, ok := decodeAddress(r.j, lon, lat)
			if !ok {
				continue
			}
			rowid++
			w := b.w
			if err := w.exec(ctx, search.InsertAddress, rowid, a.id, nullable(a.number), nullable(a.street),
				nullable(a.unit), nullable(a.postcode), nullable(a.locality), nullable(a.region), nullable(a.country),
				a.label, a.lon, a.lat); err != nil {
				return err
			}
			if err := w.exec(ctx, search.InsertAddressFTS, rowid, a.fts); err != nil {
				return err
			}
			if err := w.exec(ctx, search.InsertAddressRTree, rowid, a.lon, a.lon, a.lat, a.lat); err != nil {
				return err
			}
			if err := w.row(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	b.stats.Addresses = rowid
	return err
}

func (b *build) loadDivisions(ctx context.Context) error {
	set := newDivisionSet(b.cov)
	if err := b.each(ctx, DivisionArea, 500, func(batch []stageRow) error {
		for _, r := range batch {
			set.addArea(r.j, r.g, r.box)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := b.each(ctx, Division, 20000, func(batch []stageRow) error {
		for _, r := range batch {
			set.addRow(r.j, r.g, r.box)
		}
		return nil
	}); err != nil {
		return err
	}
	var rowid int64
	for _, d := range set.divisions() {
		rowid++
		w := b.w
		var pop any
		if d.population != nil {
			pop = *d.population
		}
		var area any
		if len(d.area) > 0 {
			area = d.area
		}
		if err := w.exec(ctx, search.InsertDivision, rowid, d.id, d.name, d.namesJSON, d.subtype, d.country,
			nullable(d.region), pop, d.lon, d.lat, mustJSON(roundBox(d.bbox)), mustJSON(d.parents), area); err != nil {
			return err
		}
		if err := w.exec(ctx, search.InsertDivisionFTS, rowid, d.ftsName, d.ftsNames); err != nil {
			return err
		}
		if len(d.area) > 0 {
			if err := w.exec(ctx, search.InsertDivisionRTree, rowid, d.bound.Min[0], d.bound.Max[0], d.bound.Min[1], d.bound.Max[1]); err != nil {
				return err
			}
		}
		if err := w.row(ctx); err != nil {
			return err
		}
	}
	b.stats.Divisions = rowid
	return nil
}

func roundBox(b [4]float64) [4]float64 {
	for i := range b {
		b[i] = math.Round(b[i]*1e7) / 1e7
	}
	return b
}
