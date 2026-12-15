// Package geoparquet implements the overture-geoparquet adapter, which builds the offline search index
// (search.sqlite) from Overture GeoParquet with DuckDB, and the geoparquet-estimate size resolver.
package geoparquet

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/overture"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search/builder"
)

const (
	// Name is the adapter name in the manifest.
	Name = "overture-geoparquet"
	// ResolverName is the size resolver name in the manifest.
	ResolverName = "geoparquet-estimate"

	indexFile            = "collections.parquet"
	defaultMinConfidence = 0.5
)

// Config is $defs/config-overture-geoparquet.
type Config struct {
	STACURL       string   `json:"stac_url,omitempty"`
	Release       string   `json:"release,omitempty"`
	Types         []string `json:"types"`
	Extent        string   `json:"extent,omitempty"`
	Mirror        string   `json:"mirror,omitempty"`
	MinConfidence *float64 `json:"min_confidence,omitempty"`
	Output        string   `json:"output,omitempty"`
}

var knownTypes = []string{"places/place", "addresses/address", "divisions/division", "divisions/division_area"}

func decode(req core.Request) (*Config, *model.Region, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, nil, err
	}
	if len(c.Types) == 0 {
		return nil, nil, fmt.Errorf("%s: config needs types", Name)
	}
	for _, t := range c.Types {
		if !slices.Contains(knownTypes, t) {
			return nil, nil, fmt.Errorf("%s: unsupported type %q", Name, t)
		}
	}
	if c.Extent != "" && c.Extent != "region" {
		return nil, nil, fmt.Errorf("%s: unsupported extent %q", Name, c.Extent)
	}
	if c.Output != "" && c.Output != "sqlite-fts5-rtree" {
		return nil, nil, fmt.Errorf("%s: unsupported output %q", Name, c.Output)
	}
	if c.Mirror == "" {
		c.Mirror = "aws"
	}
	if c.Mirror != "aws" && c.Mirror != "azure" {
		return nil, nil, fmt.Errorf("%s: unsupported mirror %q", Name, c.Mirror)
	}
	if c.STACURL == "" {
		c.STACURL = overture.STACRoot
	}
	if c.MinConfidence == nil {
		c.MinConfidence = model.Ptr(defaultMinConfidence)
	}
	reg := req.Region()
	if reg == nil {
		return nil, nil, fmt.Errorf("%s: needs a region", Name)
	}
	return &c, reg, nil
}

// Adapter is the overture-geoparquet adapter. The zero value works; the fields tune DuckDB.
type Adapter struct {
	// ExtensionDir keeps DuckDB's httpfs and spatial extensions between builds. Empty means
	// <env.WorkDir>/duckdb-extensions.
	ExtensionDir string
	// MemoryLimit and Threads cap DuckDB (defaults 2GB and min(4, CPUs)).
	MemoryLimit string
	Threads     int
	// Spatial is auto (default), on or off: whether polygon regions are clipped exactly with DuckDB spatial.
	Spatial string
}

// Register adds the adapter and its size resolver.
func Register(reg *core.Registry) {
	a := &Adapter{}
	reg.AddAdapter(a)
	reg.AddResolver(&Resolver{Adapter: a})
}

func (a *Adapter) Name() string { return Name }

func (a *Adapter) extensionDir(env *core.Env) string {
	if a.ExtensionDir != "" {
		return a.ExtensionDir
	}
	if env.WorkDir == "" {
		return ""
	}
	return filepath.Join(env.WorkDir, "duckdb-extensions")
}

// Check resolves the release. The version id is the Overture release.
func (a *Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, reg, err := decode(req)
	if err != nil {
		return nil, err
	}
	cov, err := search.NewCoverage(reg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	release, err := overture.Resolve(ctx, env.HTTP, c.STACURL, c.Release)
	if err != nil {
		return nil, err
	}
	return &core.Version{
		ID:    release,
		Files: []core.RemoteFile{{Name: search.FileName, Bytes: -1}},
		Meta: map[string]any{
			"release": release,
			"index":   builder.IndexURL(c.STACURL, release),
			"bbox":    cov.BBox[:],
			"types":   c.Types,
		},
	}, nil
}

func indexURL(c *Config, v *core.Version) string {
	if s, ok := v.Meta["index"].(string); ok && s != "" {
		return s
	}
	return builder.IndexURL(c.STACURL, v.ID)
}

// Fetch downloads the release's STAC item index; Build reads the GeoParquet files it lists.
func (a *Adapter) Fetch(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	c, _, err := decode(req)
	if err != nil {
		return err
	}
	_, err = download.New(env).Download(ctx, core.RemoteFile{Name: indexFile, URL: indexURL(c, v), Bytes: -1},
		filepath.Join(staging, indexFile), p)
	return err
}

// Verify checks the downloaded index is a parquet file.
func (a *Adapter) Verify(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string) error {
	f, err := os.Open(filepath.Join(staging, indexFile))
	if err != nil {
		return err
	}
	defer f.Close()
	magic := make([]byte, 4)
	if _, err := f.ReadAt(magic, 0); err != nil || string(magic) != "PAR1" {
		return fmt.Errorf("%w: %s is not parquet", core.ErrFormat, indexFile)
	}
	return nil
}

// Build reads the region's rows with DuckDB and writes staging/out/search.sqlite, then checks it.
func (a *Adapter) Build(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	c, reg, err := decode(req)
	if err != nil {
		return err
	}
	cov, err := search.NewCoverage(reg)
	if err != nil {
		return fmt.Errorf("%s: %w", Name, err)
	}
	files, err := builder.SelectFiles(ctx, filepath.Join(staging, indexFile), builder.Collections(c.Types), cov.BBox, c.Mirror)
	if err != nil {
		return fmt.Errorf("%s: %w", Name, err)
	}
	if len(files) == 0 {
		return fmt.Errorf("%s: the Overture %s release has no data in the region", Name, v.ID)
	}
	byColl := map[string][]string{}
	for _, f := range files {
		byColl[f.Collection] = append(byColl[f.Collection], f.URL)
	}
	work := filepath.Join(staging, "work")
	if env.WorkDir != "" {
		work = filepath.Join(env.WorkDir, "search-build")
	}
	out := filepath.Join(staging, "out", search.FileName)
	stats, err := builder.Build(ctx, builder.Options{
		Release: v.ID, Region: reg, Types: c.Types, Files: byColl, MinConfidence: *c.MinConfidence, Out: out,
		WorkDir: work, ExtensionDir: a.extensionDir(env), Online: true, Spatial: a.Spatial,
		MemoryLimit: a.MemoryLimit, Threads: a.Threads, Progress: p, Log: env.Log,
	})
	if err != nil {
		return err
	}
	counts, err := search.VerifyFile(ctx, out)
	if err != nil {
		return fmt.Errorf("%w: %v", core.ErrFormat, err)
	}
	if counts["places"]+counts["addresses"]+counts["divisions"] == 0 {
		return fmt.Errorf("%w: the search index for the region is empty", core.ErrFormat)
	}
	if env.Log != nil {
		for _, t := range []string{"places", "addresses", "divisions"} {
			if counts[t] == 0 && wants(c.Types, t) {
				env.Log.Warn("search index has no rows of a requested type", "type", t, "release", v.ID)
			}
		}
		env.Log.Info("overture search index built", "release", v.ID, "files", len(files), "bytes", stats.Bytes,
			"took", stats.Duration)
	}
	return nil
}

func wants(types []string, table string) bool {
	for _, t := range types {
		if strings.HasPrefix(t, table+"/") {
			return true
		}
	}
	return false
}

// Bytes each indexed row adds to search.sqlite, measured on release 2026-11-18.0 by building each type alone and
// subtracting an empty index (140 KiB): 13,948 places and 39,506 addresses in 2 km of downtown Boston, and 331
// divisions (with their areas clipped to the region) in a 17 km box around Boston. Divisions cost the same in the
// 2 km box.
const (
	BytesPerPlace    = 770
	BytesPerAddress  = 240
	BytesPerDivision = 1300
	overheadBytes    = 140 << 10
)

// Resolver is the geoparquet-estimate size resolver: the rows of each type inside the region's bounding box, counted
// from the GeoParquet row-group statistics (only file footers are read), times the bytes a row adds to the index.
type Resolver struct {
	Adapter *Adapter

	mu    sync.Mutex
	cache map[string]*core.Size
}

func (r *Resolver) Name() string { return ResolverName }

func (r *Resolver) adapter() *Adapter {
	if r.Adapter == nil {
		return &Adapter{}
	}
	return r.Adapter
}

func (r *Resolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	c, reg, err := decode(req)
	if err != nil {
		return nil, err
	}
	a := r.adapter()
	if v == nil {
		if v, err = a.Check(ctx, env, req); err != nil {
			return nil, err
		}
	}
	cov, err := search.NewCoverage(reg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ResolverName, err)
	}
	key := fmt.Sprintf("%s|%v|%v|%s", indexURL(c, v), cov.BBox, c.Types, c.Mirror)
	r.mu.Lock()
	s, ok := r.cache[key]
	r.mu.Unlock()
	if ok {
		return s, nil
	}

	dir, err := os.MkdirTemp(env.WorkDir, "geoparquet-estimate-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	body, _, err := download.Get(ctx, env.HTTP, indexURL(c, v), nil, 256<<20)
	if err != nil {
		return nil, err
	}
	index := filepath.Join(dir, indexFile)
	if err := os.WriteFile(index, body, 0o644); err != nil {
		return nil, err
	}
	files, err := builder.SelectFiles(ctx, index, builder.Collections(c.Types), cov.BBox, c.Mirror)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ResolverName, err)
	}
	var est []builder.File
	for _, f := range files {
		if f.Collection != builder.DivisionArea {
			est = append(est, f)
		}
	}
	rows, err := builder.Estimate(ctx, est, cov.BBox, a.extensionDir(env), true)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ResolverName, err)
	}
	s = &core.Size{Accuracy: "estimate", DownloadBytes: EstimateBytes(rows)}
	s.Files = []model.SizeFile{{Name: search.FileName, Bytes: s.DownloadBytes}}
	r.mu.Lock()
	if r.cache == nil {
		r.cache = map[string]*core.Size{}
	}
	r.cache[key] = s
	r.mu.Unlock()
	return s, nil
}

// EstimateBytes is the size of a search.sqlite holding rows, keyed by Overture collection.
func EstimateBytes(rows map[string]int64) int64 {
	return overheadBytes + rows[builder.Place]*BytesPerPlace + rows[builder.Address]*BytesPerAddress +
		rows[builder.Division]*BytesPerDivision
}
