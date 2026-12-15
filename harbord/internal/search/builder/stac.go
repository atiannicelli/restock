package builder

import (
	"context"
	"fmt"
	"math"
	"strings"
)

// File is one GeoParquet file of a release, from the release's STAC item index (collections.parquet).
type File struct {
	Collection string
	URL        string
	Rows       int64
	Bytes      int64
	BBox       [4]float64
}

// IndexURL is the release's STAC item index next to the STAC manifest root.
func IndexURL(stacRoot, release string) string {
	base := strings.TrimSuffix(stacRoot, "catalog.json")
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return base + release + "/collections.parquet"
}

// SelectFiles lists the files of the collections whose bounding box intersects bbox. mirror picks the asset URL: aws
// (default) or azure.
func SelectFiles(ctx context.Context, index string, collections []string, bbox [4]float64, mirror string) ([]File, error) {
	d, err := openDuck(ctx, duckConfig{Threads: 1, MemoryLimit: "256MB", Spatial: "off"}, discard)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.selectFiles(ctx, index, collections, bbox, mirror)
}

func (d *duck) selectFiles(ctx context.Context, index string, collections []string, bbox [4]float64, mirror string) ([]File, error) {
	if len(collections) == 0 {
		return nil, nil
	}
	cols, err := d.columns(ctx, index)
	if err != nil {
		return nil, fmt.Errorf("stac index: %w", err)
	}
	href := "assets.aws.href"
	if mirror == "azure" {
		href = "assets.azure.href"
	}
	size := "NULL::BIGINT"
	if strings.Contains(cols["assets"], `"file:size"`) {
		size = `assets.aws."file:size"`
	}
	in := make([]string, len(collections))
	for i, c := range collections {
		in[i] = quote(c)
	}
	rows, err := d.db.QueryContext(ctx, fmt.Sprintf(`SELECT collection, %s, num_rows, %s, bbox.xmin, bbox.ymin, bbox.xmax, bbox.ymax
		FROM read_parquet(%s) WHERE collection IN (%s) ORDER BY collection, id`, href, size, quote(index), strings.Join(in, ", ")))
	if err != nil {
		return nil, fmt.Errorf("stac index: %w", err)
	}
	defer rows.Close()
	var out []File
	for rows.Next() {
		var f File
		var url *string
		var n, b *int64
		if err := rows.Scan(&f.Collection, &url, &n, &b, &f.BBox[0], &f.BBox[1], &f.BBox[2], &f.BBox[3]); err != nil {
			return nil, err
		}
		if url == nil || *url == "" || !intersects(f.BBox, bbox) {
			continue
		}
		f.URL, f.Rows, f.Bytes = *url, deref(n, -1), deref(b, -1)
		out = append(out, f)
	}
	return out, rows.Err()
}

func deref(p *int64, def int64) int64 {
	if p == nil {
		return def
	}
	return *p
}

// intersects reports whether a file bbox (west <= east) intersects a region bbox that may cross the antimeridian.
func intersects(f, r [4]float64) bool {
	if f[1] > r[3] || f[3] < r[1] {
		return false
	}
	if r[0] <= r[2] {
		return f[0] <= r[2] && f[2] >= r[0]
	}
	return f[0] <= r[2] || f[2] >= r[0]
}

// overlap is the fraction of box a (west <= east) that lies inside region r.
func overlap(a, r [4]float64) float64 {
	if !intersects(a, r) {
		return 0
	}
	w, h := a[2]-a[0], a[3]-a[1]
	dy := math.Min(a[3], r[3]) - math.Max(a[1], r[1])
	var dx float64
	if r[0] <= r[2] {
		dx = math.Min(a[2], r[2]) - math.Max(a[0], r[0])
	} else {
		dx = math.Max(0, math.Min(a[2], r[2])-a[0]) + math.Max(0, a[2]-math.Max(a[0], r[0]))
	}
	fx, fy := 1.0, 1.0
	if w > 0 {
		fx = math.Max(0, math.Min(1, dx/w))
	}
	if h > 0 {
		fy = math.Max(0, math.Min(1, dy/h))
	}
	return fx * fy
}

// exactRows is the most rows of overlapping row groups per collection that estimateRows counts exactly, reading only
// their bbox columns (about 10 MB for a million rows). Larger regions mostly cover whole row groups, where the
// statistics alone are close.
var exactRows int64 = 1_000_000

type rowGroup struct {
	n   int64
	box [4]float64
}

// rowGroups reads the row counts and bbox column statistics of a parquet file's row groups from its footer.
func (d *duck) rowGroups(ctx context.Context, file string) ([]rowGroup, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT row_group_id, any_value(row_group_num_rows), path_in_schema,
		min(TRY_CAST(stats_min AS DOUBLE)), max(TRY_CAST(stats_max AS DOUBLE))
		FROM parquet_metadata(`+quote(file)+`) WHERE path_in_schema IN ('bbox, xmin', 'bbox, xmax', 'bbox, ymin', 'bbox, ymax')
		GROUP BY ALL ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rowGroup
	ids := map[int64]int{}
	for rows.Next() {
		var id, n int64
		var path string
		var lo, hi *float64
		if err := rows.Scan(&id, &n, &path, &lo, &hi); err != nil {
			return nil, err
		}
		i, ok := ids[id]
		if !ok {
			i = len(out)
			ids[id] = i
			out = append(out, rowGroup{n: n, box: [4]float64{-180, -90, 180, 90}})
		}
		if lo == nil || hi == nil {
			continue
		}
		switch path {
		case "bbox, xmin":
			out[i].box[0] = *lo
		case "bbox, ymin":
			out[i].box[1] = *lo
		case "bbox, xmax":
			out[i].box[2] = *hi
		case "bbox, ymax":
			out[i].box[3] = *hi
		}
	}
	return out, rows.Err()
}

// estimateRows estimates how many rows of each file fall inside bbox, keyed by collection. It reads the files'
// row-group statistics of the bbox column first. When the row groups that overlap bbox hold few enough rows, it
// counts the rows exactly with a bbox predicate; otherwise row groups inside the region count fully and partly
// overlapping ones by the overlapping share of their extent.
func (d *duck) estimateRows(ctx context.Context, files []File, bbox [4]float64) (map[string]float64, error) {
	type part struct {
		f           File
		est         float64
		overlapping int64
	}
	parts := make([]part, 0, len(files))
	overlapping := map[string]int64{}
	for _, f := range files {
		groups, err := d.rowGroups(ctx, f.URL)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.URL, err)
		}
		if len(groups) == 0 {
			groups = []rowGroup{{n: max(f.Rows, 0), box: f.BBox}}
		}
		p := part{f: f}
		for _, g := range groups {
			if intersects(g.box, bbox) {
				p.est += float64(g.n) * overlap(g.box, bbox)
				p.overlapping += g.n
			}
		}
		overlapping[f.Collection] += p.overlapping
		parts = append(parts, p)
	}
	out := map[string]float64{}
	for _, p := range parts {
		if p.overlapping > 0 && overlapping[p.f.Collection] <= exactRows {
			var n int64
			if err := d.db.QueryRowContext(ctx, `SELECT count(*) FROM read_parquet(`+quote(p.f.URL)+`) WHERE `+
				bboxFilter(bbox)).Scan(&n); err != nil {
				return nil, fmt.Errorf("%s: %w", p.f.URL, err)
			}
			p.est = float64(n)
		}
		out[p.f.Collection] += p.est
	}
	return out, nil
}

// Estimate estimates the rows of each collection inside bbox from the files' row-group statistics, counting them
// exactly when the overlapping row groups are small. The files may be local paths or URLs (which need the DuckDB
// httpfs extension; online installs it). It returns when ctx ends even if a remote read is stalled; DuckDB is closed
// once that read gives up.
func Estimate(ctx context.Context, files []File, bbox [4]float64, extensionDir string, online bool) (map[string]int64, error) {
	type result struct {
		rows map[string]int64
		err  error
	}
	done := make(chan result, 1)
	go func() {
		rows, err := estimate(ctx, files, bbox, extensionDir, online)
		done <- result{rows, err}
	}()
	select {
	case r := <-done:
		return r.rows, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func estimate(ctx context.Context, files []File, bbox [4]float64, extensionDir string, online bool) (map[string]int64, error) {
	remote := false
	for _, f := range files {
		remote = remote || isRemote(f.URL)
	}
	d, err := openDuck(ctx, duckConfig{Threads: 2, MemoryLimit: "512MB", ExtensionDir: extensionDir, Online: online,
		HTTP: remote, Spatial: "off", HTTPTimeout: 30, HTTPRetries: 2}, discard)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	est, err := d.estimateRows(ctx, files, bbox)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(est))
	for k, v := range est {
		out[k] = int64(math.Round(v))
	}
	return out, nil
}

func isRemote(u string) bool {
	for _, p := range []string{"http://", "https://", "s3://", "az://", "abfss://"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}
