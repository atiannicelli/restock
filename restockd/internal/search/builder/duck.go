package builder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strconv"
	"strings"

	_ "github.com/duckdb/duckdb-go/v2"
)

// duck is a single-connection DuckDB session with the extensions the build could load.
type duck struct {
	db      *sql.DB
	log     *slog.Logger
	httpfs  bool
	spatial bool
}

type duckConfig struct {
	Path         string
	ExtensionDir string
	TempDir      string
	MemoryLimit  string
	Threads      int
	Online       bool
	HTTP         bool
	Spatial      string
	// HTTPTimeout (seconds) and HTTPRetries bound each remote read; zero uses 120 and 5. DuckDB can't interrupt a
	// read that is waiting on the network.
	HTTPTimeout int
	HTTPRetries int
}

func openDuck(ctx context.Context, c duckConfig, log *slog.Logger) (*duck, error) {
	db, err := sql.Open("duckdb", c.Path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	d := &duck{db: db, log: log}
	threads := c.Threads
	if threads <= 0 {
		threads = min(4, runtime.NumCPU())
	}
	mem := c.MemoryLimit
	if mem == "" {
		mem = "2GB"
	}
	set := []string{
		"SET autoinstall_known_extensions = false",
		"SET autoload_known_extensions = false",
		"SET enable_progress_bar = false",
		"SET threads = " + strconv.Itoa(threads),
		"SET memory_limit = " + quote(mem),
	}
	if c.TempDir != "" {
		set = append(set, "SET temp_directory = "+quote(c.TempDir))
	}
	if c.ExtensionDir != "" {
		set = append(set, "SET extension_directory = "+quote(c.ExtensionDir))
	}
	for _, s := range set {
		if _, err := db.ExecContext(ctx, s); err != nil {
			db.Close()
			return nil, fmt.Errorf("duckdb %s: %w", s, err)
		}
	}
	if c.HTTP {
		if err := d.load(ctx, "httpfs", c.Online); err != nil {
			db.Close()
			return nil, fmt.Errorf("duckdb httpfs extension: %w", err)
		}
		d.httpfs = true
		timeout, retries := c.HTTPTimeout, c.HTTPRetries
		if timeout <= 0 {
			timeout = 120
		}
		if retries <= 0 {
			retries = 5
		}
		for _, s := range []string{"SET s3_region = 'us-west-2'", "SET http_retries = " + strconv.Itoa(retries),
			"SET http_timeout = " + strconv.Itoa(timeout)} {
			if _, err := db.ExecContext(ctx, s); err != nil {
				log.Debug("duckdb setting", "sql", s, "err", err)
			}
		}
	}
	switch c.Spatial {
	case "off":
	case "on":
		if err := d.load(ctx, "spatial", c.Online); err != nil {
			db.Close()
			return nil, fmt.Errorf("duckdb spatial extension: %w", err)
		}
		d.spatial = true
	default:
		if err := d.load(ctx, "spatial", c.Online); err != nil {
			log.Info("duckdb spatial extension unavailable; filtering in Go", "err", err)
		} else {
			d.spatial = true
		}
	}
	return d, nil
}

// load loads an extension, installing it first when it is missing and install is set.
func (d *duck) load(ctx context.Context, ext string, install bool) error {
	if _, err := d.db.ExecContext(ctx, "LOAD "+ext); err == nil || !install {
		return err
	}
	if _, err := d.db.ExecContext(ctx, "INSTALL "+ext); err != nil {
		d.log.Warn("duckdb install", "extension", ext, "err", err)
	}
	_, err := d.db.ExecContext(ctx, "LOAD "+ext)
	return err
}

func (d *duck) Close() error { return d.db.Close() }

// columns returns the top-level column names and types of a parquet file.
func (d *duck) columns(ctx context.Context, file string) (map[string]string, error) {
	rows, err := d.db.QueryContext(ctx, "SELECT column_name, column_type FROM (DESCRIBE SELECT * FROM read_parquet("+quote(file)+"))")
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(cols) == 0 {
		return nil, errors.New("no columns")
	}
	return cols, nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func num(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }

// bboxFilter is a predicate on Overture's bbox column that DuckDB pushes down to parquet row-group statistics.
func bboxFilter(b [4]float64) string {
	y := fmt.Sprintf("bbox.ymin <= %s AND bbox.ymax >= %s", num(b[3]), num(b[1]))
	if b[0] <= b[2] {
		return fmt.Sprintf("bbox.xmin <= %s AND bbox.xmax >= %s AND %s", num(b[2]), num(b[0]), y)
	}
	return fmt.Sprintf("(bbox.xmin <= %s OR bbox.xmax >= %s) AND %s", num(b[2]), num(b[0]), y)
}

// wkbExpr returns the geometry column as WKB.
func wkbExpr(cols map[string]string) string {
	t := strings.ToUpper(cols["geometry"])
	switch {
	case t == "":
		return "NULL::BLOB"
	case strings.HasPrefix(t, "GEOMETRY"):
		return "ST_AsWKB(geometry)"
	}
	return "geometry"
}

// jsonObject builds a to_json expression of the listed fields that exist in cols.
func jsonObject(cols map[string]string, fields []field) string {
	var parts []string
	for _, f := range fields {
		t, ok := cols[f.col]
		if !ok {
			continue
		}
		e := f.col
		if f.expr != nil {
			e = f.expr(t)
		}
		parts = append(parts, quote(f.key)+": "+e)
	}
	if len(parts) == 0 {
		return "'{}'"
	}
	return "CAST(to_json({" + strings.Join(parts, ", ") + "}) AS VARCHAR)"
}

type field struct {
	key, col string
	expr     func(colType string) string
}

func plain(name string) field { return field{key: name, col: name} }

// namesField keeps the primary and common names and drops the bulky name rules.
func namesField(col string) field {
	return field{key: col, col: col, expr: func(t string) string {
		if !strings.Contains(strings.ToLower(t), "common") {
			return fmt.Sprintf(`{'primary': %s."primary"}`, col)
		}
		return fmt.Sprintf(`{'primary': %[1]s."primary", 'common': %[1]s.common}`, col)
	}}
}
