package search

import (
	"encoding/json"
	"errors"
	"math"

	"github.com/paulmach/orb"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Coverage tests whether points fall inside a region: its polygon when it has one, otherwise its bounding box.
type Coverage struct {
	BBox [4]float64
	Poly orb.MultiPolygon
	idx  *bandIndex
}

// NewCoverage builds the coverage test of a region.
func NewCoverage(r *model.Region) (*Coverage, error) {
	if r == nil {
		return nil, errors.New("no region")
	}
	b := r.BBox
	if b[1] > b[3] || b[0] < -180 || b[2] > 180 || b[1] < -90 || b[3] > 90 || (b[0] == b[2] && b[1] == b[3]) {
		return nil, errors.New("invalid region bbox")
	}
	c := &Coverage{BBox: b}
	if len(r.Geometry) > 0 && string(r.Geometry) != "null" {
		mp, err := parseRegionGeometry(r.Geometry)
		if err != nil {
			return nil, err
		}
		if len(mp) > 0 {
			c.Poly = mp
			c.idx = newBandIndex(mp)
		}
	}
	return c, nil
}

// Contains reports whether lon/lat is inside the region.
func (c *Coverage) Contains(lon, lat float64) bool {
	if !InBBox(c.BBox, lon, lat) {
		return false
	}
	if c.idx == nil {
		return true
	}
	return c.idx.contains(lon, lat)
}

// InBBox reports whether lon/lat is inside [west, south, east, north], which may cross the antimeridian.
func InBBox(b [4]float64, lon, lat float64) bool {
	if lat < b[1] || lat > b[3] {
		return false
	}
	if b[0] <= b[2] {
		return lon >= b[0] && lon <= b[2]
	}
	return lon >= b[0] || lon <= b[2]
}

// parseRegionGeometry reads the polygons of a GeoJSON geometry, feature or feature collection.
func parseRegionGeometry(raw json.RawMessage) (orb.MultiPolygon, error) {
	var g struct {
		Type        string            `json:"type"`
		Coordinates json.RawMessage   `json:"coordinates"`
		Geometry    json.RawMessage   `json:"geometry"`
		Geometries  []json.RawMessage `json:"geometries"`
		Features    []json.RawMessage `json:"features"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, err
	}
	var mp orb.MultiPolygon
	switch g.Type {
	case "Polygon":
		var p [][][2]float64
		if err := json.Unmarshal(g.Coordinates, &p); err != nil {
			return nil, err
		}
		mp = append(mp, toPolygon(p))
	case "MultiPolygon":
		var m [][][][2]float64
		if err := json.Unmarshal(g.Coordinates, &m); err != nil {
			return nil, err
		}
		for _, p := range m {
			mp = append(mp, toPolygon(p))
		}
	case "Feature":
		if len(g.Geometry) == 0 || string(g.Geometry) == "null" {
			return nil, nil
		}
		return parseRegionGeometry(g.Geometry)
	case "FeatureCollection", "GeometryCollection":
		for _, f := range append(g.Features, g.Geometries...) {
			m, err := parseRegionGeometry(f)
			if err != nil {
				return nil, err
			}
			mp = append(mp, m...)
		}
	}
	return mp, nil
}

func toPolygon(p [][][2]float64) orb.Polygon {
	poly := make(orb.Polygon, 0, len(p))
	for _, r := range p {
		ring := make(orb.Ring, len(r))
		for i, c := range r {
			ring[i] = orb.Point(c)
		}
		poly = append(poly, ring)
	}
	return poly
}

// bandIndex answers point-in-polygon for large polygons by bucketing edges into horizontal bands, so a test only
// looks at the edges that cross the point's latitude band (even-odd rule over all rings).
type bandIndex struct {
	miny, h float64
	bands   [][]int32
	edges   [][4]float64
}

func newBandIndex(mp orb.MultiPolygon) *bandIndex {
	b := mp.Bound()
	ix := &bandIndex{miny: b.Min[1]}
	for _, p := range mp {
		for _, r := range p {
			for i := 0; i+1 < len(r); i++ {
				a, c := r[i], r[i+1]
				if a[1] == c[1] {
					continue
				}
				ix.edges = append(ix.edges, [4]float64{a[0], a[1], c[0], c[1]})
			}
			if n := len(r); n > 1 && r[0] != r[n-1] && r[0][1] != r[n-1][1] {
				ix.edges = append(ix.edges, [4]float64{r[n-1][0], r[n-1][1], r[0][0], r[0][1]})
			}
		}
	}
	n := len(ix.edges) / 4
	n = max(1, min(n, 4096))
	ix.h = (b.Max[1] - b.Min[1]) / float64(n)
	if ix.h <= 0 {
		ix.h = 1
	}
	ix.bands = make([][]int32, n)
	for i, e := range ix.edges {
		lo, hi := ix.band(math.Min(e[1], e[3])), ix.band(math.Max(e[1], e[3]))
		for k := lo; k <= hi; k++ {
			ix.bands[k] = append(ix.bands[k], int32(i))
		}
	}
	return ix
}

func (ix *bandIndex) band(y float64) int {
	k := int((y - ix.miny) / ix.h)
	return max(0, min(k, len(ix.bands)-1))
}

func (ix *bandIndex) contains(x, y float64) bool {
	in := false
	for _, i := range ix.bands[ix.band(y)] {
		e := ix.edges[i]
		if (e[1] > y) != (e[3] > y) && x < (e[2]-e[0])*(y-e[1])/(e[3]-e[1])+e[0] {
			in = !in
		}
	}
	return in
}

const earthRadius = 6371008.8

// Haversine is the great-circle distance in metres.
func Haversine(lat1, lon1, lat2, lon2 float64) float64 {
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp, dl := p2-p1, (lon2-lon1)*math.Pi/180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * earthRadius * math.Asin(math.Min(1, math.Sqrt(a)))
}

// Bearing is the initial bearing from the first point to the second, 0 to 360 clockwise from north.
func Bearing(lat1, lon1, lat2, lon2 float64) float64 {
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dl := (lon2 - lon1) * math.Pi / 180
	y := math.Sin(dl) * math.Cos(p2)
	x := math.Cos(p1)*math.Sin(p2) - math.Sin(p1)*math.Cos(p2)*math.Cos(dl)
	b := math.Mod(math.Atan2(y, x)*180/math.Pi+360, 360)
	if b >= 359.95 {
		b = 0
	}
	return b
}

// window is a lon/lat box around a point, split at the antimeridian.
type window struct{ minx, maxx, miny, maxy float64 }

func windowsAround(lat, lon, metres float64) []window {
	dlat := metres / 111320
	miny, maxy := math.Max(-90, lat-dlat), math.Min(90, lat+dlat)
	cos := math.Cos(math.Max(math.Abs(miny), math.Abs(maxy)) * math.Pi / 180)
	if miny <= -90 || maxy >= 90 || cos < 1e-6 {
		return []window{{-180, 180, miny, maxy}}
	}
	dlon := metres / (111320 * cos)
	if dlon >= 180 {
		return []window{{-180, 180, miny, maxy}}
	}
	w, e := lon-dlon, lon+dlon
	switch {
	case w < -180:
		return []window{{w + 360, 180, miny, maxy}, {-180, e, miny, maxy}}
	case e > 180:
		return []window{{w, 180, miny, maxy}, {-180, e - 360, miny, maxy}}
	}
	return []window{{w, e, miny, maxy}}
}

func round(v float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}
