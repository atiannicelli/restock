// Package overturetiles implements the overture-pmtiles adapter and the pmtiles-dry-run size resolver: Overture's
// global PMTiles archives cut to a region and zoom range over HTTP range requests.
package overturetiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/paulmach/orb"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/overture"
	"github.com/atiannicelli/snug-harbor/harbord/internal/pmtiles"
)

// Name is the adapter name in the catalog.
const Name = "overture-pmtiles"

// DefaultTemplate is the default tiles_url_template.
const DefaultTemplate = "https://tiles.overturemaps.org/{release}/{theme}.pmtiles"

// Themes are the Overture themes with PMTiles archives.
var Themes = []string{"addresses", "base", "buildings", "divisions", "places", "transportation"}

// Config is $defs/config-overture-pmtiles.
type Config struct {
	STACURL          string   `json:"stac_url,omitempty"`
	TilesURLTemplate string   `json:"tiles_url_template,omitempty"`
	Release          string   `json:"release,omitempty"`
	Themes           []string `json:"themes"`
	Extent           string   `json:"extent"`
	MinZoom          *int     `json:"min_zoom,omitempty"`
	MaxZoom          *int     `json:"max_zoom,omitempty"`
	Overfetch        *float64 `json:"overfetch,omitempty"`
}

func decode(req core.Request) (*Config, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, err
	}
	if len(c.Themes) == 0 {
		return nil, fmt.Errorf("%s: config needs themes", Name)
	}
	seen := map[string]bool{}
	for _, t := range c.Themes {
		ok := false
		for _, k := range Themes {
			ok = ok || t == k
		}
		if !ok || seen[t] {
			return nil, fmt.Errorf("%s: bad or repeated theme %q", Name, t)
		}
		seen[t] = true
	}
	if c.Extent != "global" && c.Extent != "region" {
		return nil, fmt.Errorf("%s: extent must be global or region, not %q", Name, c.Extent)
	}
	if c.STACURL == "" {
		c.STACURL = overture.STACRoot
	}
	if c.TilesURLTemplate == "" {
		c.TilesURLTemplate = DefaultTemplate
	}
	if c.Release == "" {
		c.Release = "latest"
	}
	if strings.ContainsAny(c.Release, "/?#") {
		return nil, fmt.Errorf("%s: bad release %q", Name, c.Release)
	}
	for _, z := range []*int{c.MinZoom, c.MaxZoom} {
		if z != nil && (*z < 0 || *z > 15) {
			return nil, fmt.Errorf("%s: zoom %d out of range", Name, *z)
		}
	}
	if c.MinZoom != nil && c.MaxZoom != nil && *c.MinZoom > *c.MaxZoom {
		return nil, fmt.Errorf("%s: min_zoom above max_zoom", Name)
	}
	if c.Overfetch != nil && (*c.Overfetch < 0 || *c.Overfetch > 1) {
		return nil, fmt.Errorf("%s: overfetch must be between 0 and 1", Name)
	}
	return &c, nil
}

// TilesURL is the archive URL for a theme of a release.
func (c *Config) TilesURL(release, theme string) string {
	return strings.NewReplacer("{release}", release, "{theme}", theme).Replace(c.TilesURLTemplate)
}

// options returns the extract options for the request.
func (c *Config) options(req core.Request) (pmtiles.ExtractOptions, error) {
	o := pmtiles.ExtractOptions{MaxZoom: -1, Overfetch: 0.05}
	if c.MinZoom != nil {
		o.MinZoom = *c.MinZoom
	}
	if c.MaxZoom != nil {
		o.MaxZoom = *c.MaxZoom
	}
	if c.Overfetch != nil {
		o.Overfetch = *c.Overfetch
	}
	if c.Extent == "region" {
		g, err := Region(req.Region())
		if err != nil {
			return o, err
		}
		o.Region = g
	}
	return o, nil
}

// Region turns a region parameter into an extract region: its GeoJSON geometry when present, else its bbox.
func Region(r *model.Region) (orb.Geometry, error) {
	if r == nil {
		return nil, fmt.Errorf("%s: extent region needs a region parameter", Name)
	}
	if len(r.Geometry) > 0 && string(r.Geometry) != "null" {
		mp, err := ParseGeoJSON(r.Geometry)
		if err != nil {
			return nil, fmt.Errorf("%s: region %q geometry: %w", Name, r.Name, err)
		}
		return mp, nil
	}
	w, s, e, n := r.BBox[0], r.BBox[1], r.BBox[2], r.BBox[3]
	if r.BBox == [4]float64{} || s >= n || s < -90 || n > 90 || w < -180 || w > 180 || e < -180 || e > 180 || w == e {
		return nil, fmt.Errorf("%s: region %q has no usable bbox %v", Name, r.Name, r.BBox)
	}
	return orb.Bound{Min: orb.Point{w, s}, Max: orb.Point{e, n}}, nil
}

type geoJSON struct {
	Type        string          `json:"type"`
	Coordinates json.RawMessage `json:"coordinates"`
	Geometry    json.RawMessage `json:"geometry"`
	Geometries  []geoJSON       `json:"geometries"`
	Features    []geoJSON       `json:"features"`
}

// ParseGeoJSON reads the polygons of a GeoJSON Polygon, MultiPolygon, GeometryCollection, Feature or
// FeatureCollection.
func ParseGeoJSON(raw json.RawMessage) (orb.MultiPolygon, error) {
	var g geoJSON
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, err
	}
	var mp orb.MultiPolygon
	if err := g.collect(&mp, 0); err != nil {
		return nil, err
	}
	if len(mp) == 0 {
		return nil, errors.New("no polygons")
	}
	return mp, nil
}

func (g *geoJSON) collect(mp *orb.MultiPolygon, depth int) error {
	if depth > 4 {
		return errors.New("nested too deeply")
	}
	switch g.Type {
	case "Polygon":
		var p [][][]float64
		if err := json.Unmarshal(g.Coordinates, &p); err != nil {
			return err
		}
		poly, err := toPolygon(p)
		if err != nil {
			return err
		}
		*mp = append(*mp, poly)
	case "MultiPolygon":
		var ps [][][][]float64
		if err := json.Unmarshal(g.Coordinates, &ps); err != nil {
			return err
		}
		for _, p := range ps {
			poly, err := toPolygon(p)
			if err != nil {
				return err
			}
			*mp = append(*mp, poly)
		}
	case "GeometryCollection":
		for i := range g.Geometries {
			if err := g.Geometries[i].collect(mp, depth+1); err != nil {
				return err
			}
		}
	case "Feature":
		var inner geoJSON
		if err := json.Unmarshal(g.Geometry, &inner); err != nil {
			return err
		}
		return inner.collect(mp, depth+1)
	case "FeatureCollection":
		for i := range g.Features {
			if err := g.Features[i].collect(mp, depth+1); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported GeoJSON type %q", g.Type)
	}
	return nil
}

func toPolygon(rings [][][]float64) (orb.Polygon, error) {
	var poly orb.Polygon
	for _, r := range rings {
		var ring orb.Ring
		for _, pt := range r {
			if len(pt) < 2 || pt[0] < -180 || pt[0] > 180 || pt[1] < -90 || pt[1] > 90 {
				return nil, fmt.Errorf("bad position %v", pt)
			}
			ring = append(ring, orb.Point{pt[0], pt[1]})
		}
		if len(ring) < 4 {
			return nil, errors.New("ring with fewer than 4 positions")
		}
		poly = append(poly, ring)
	}
	if len(poly) == 0 {
		return nil, errors.New("empty polygon")
	}
	return poly, nil
}

// Adapter is the overture-pmtiles adapter.
type Adapter struct {
	// Concurrency is the number of parallel tile requests per extract (0 = the pmtiles default).
	Concurrency int
}

func (Adapter) Name() string { return Name }

// Check resolves the release from the STAC catalog; the version is the release id.
func (Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	if _, err := c.options(req); err != nil {
		return nil, err
	}
	release, err := overture.Resolve(ctx, env.HTTP, c.STACURL, c.Release)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	if release == "" || strings.ContainsAny(release, "/?#") {
		return nil, fmt.Errorf("%s: %w: STAC catalog gave release %q", Name, core.ErrFormat, release)
	}
	v := &core.Version{ID: release, Meta: map[string]any{"release": release, "themes": c.Themes, "extent": c.Extent}}
	if r := req.Region(); c.Extent == "region" && r != nil {
		v.Meta["region"] = r.Name
		v.Meta["bbox"] = r.BBox[:]
	}
	for _, t := range c.Themes {
		v.Files = append(v.Files, core.RemoteFile{Name: t + ".pmtiles", URL: c.TilesURL(release, t), Bytes: -1})
	}
	return v, nil
}

func (a Adapter) reader(env *core.Env, url string) *pmtiles.HTTPRangeReader {
	r := pmtiles.NewHTTPRangeReader(env.HTTP, url)
	r.Limiter = download.New(env).Limiter
	return r
}

// Fetch extracts each theme into staging/out/<theme>.pmtiles, skipping themes already extracted.
func (a Adapter) Fetch(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	c, err := decode(req)
	if err != nil {
		return err
	}
	opts, err := c.options(req)
	if err != nil {
		return err
	}
	opts.Concurrency = a.Concurrency
	out := fileset.Dir(staging, "")
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	for i, f := range v.Files {
		dest, err := fileset.SafeJoin(out, f.Name)
		if err != nil {
			return err
		}
		if _, err := pmtiles.Verify(ctx, dest); err == nil {
			continue
		}
		part := dest + ".part"
		msg := fmt.Sprintf("%s (%d of %d)", strings.TrimSuffix(f.Name, ".pmtiles"), i+1, len(v.Files))
		var prog func(done, total int64)
		if p != nil {
			p(0, -1, msg)
			prog = func(done, total int64) { p(done, total, msg) }
		}
		st, err := pmtiles.ExtractFile(ctx, a.reader(env, f.URL), opts, part, prog)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", Name, f.Name, err)
		}
		if err := os.Rename(part, dest); err != nil {
			return err
		}
		env.Log.Info("extracted pmtiles", "file", f.Name, "tiles", st.TileCount, "bytes", st.TotalBytes,
			"transferred", st.TransferBytes, "requests", st.Requests)
	}
	return nil
}

// Verify checks every theme's archive reads as PMTiles v3.
func (Adapter) Verify(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string) error {
	out := fileset.Out(staging)
	for _, f := range v.Files {
		dest, err := fileset.SafeJoin(out, f.Name)
		if err != nil {
			return err
		}
		if _, err := os.Stat(dest); err != nil {
			return fmt.Errorf("%s: %w: %s was not extracted", Name, core.ErrNotFound, f.Name)
		}
		if _, err := pmtiles.Verify(ctx, dest); err != nil {
			return fmt.Errorf("%s: %w", Name, err)
		}
	}
	return nil
}

// Build removes leftovers so staging/out holds only the archives.
func (Adapter) Build(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	parts, _ := filepath.Glob(filepath.Join(fileset.Out(staging), "*.part"))
	for _, f := range parts {
		os.Remove(f)
	}
	return nil
}

// DryRunResolver is the pmtiles-dry-run resolver: the exact size of every theme's extract, from the archives'
// directories alone.
type DryRunResolver struct {
	// Check finds the version when Resolve is given none (default: the overture-pmtiles adapter's Check).
	Check fileset.CheckFunc
}

func (DryRunResolver) Name() string { return "pmtiles-dry-run" }

func (r DryRunResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	opts, err := c.options(req)
	if err != nil {
		return nil, err
	}
	check := r.Check
	if check == nil {
		check = Adapter{}.Check
	}
	if v, err = fileset.Resolve(ctx, env, req, v, check); err != nil {
		return nil, err
	}
	size := &core.Size{Accuracy: "exact"}
	for _, f := range v.Files {
		st, err := pmtiles.DryRun(ctx, (Adapter{}).reader(env, f.URL), opts)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", Name, f.Name, err)
		}
		size.DownloadBytes += st.TotalBytes
		size.Files = append(size.Files, model.SizeFile{Name: f.Name, Bytes: st.TotalBytes, URL: f.URL})
	}
	return size, nil
}
