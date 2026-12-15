package pmtiles

import (
	"math"
	"slices"
	"sort"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/planar"
)

// idRange is the half-open tile id range [Start, End).
type idRange struct {
	Start, End uint64
}

// IDSet is a sorted set of disjoint, non-adjacent tile id ranges. In Hilbert order every tile's descendants at a
// given zoom form one contiguous range, so a region's tiles across zooms stay a short list of ranges.
type IDSet []idRange

// Count returns the number of tile ids in the set.
func (s IDSet) Count() uint64 {
	var n uint64
	for _, r := range s {
		n += r.End - r.Start
	}
	return n
}

// Contains reports whether id is in the set.
func (s IDSet) Contains(id uint64) bool {
	i := sort.Search(len(s), func(i int) bool { return s[i].End > id })
	return i < len(s) && s[i].Start <= id
}

// Intersects reports whether the set has any id in [start, end).
func (s IDSet) Intersects(start, end uint64) bool {
	i := sort.Search(len(s), func(i int) bool { return s[i].End > start })
	return i < len(s) && s[i].Start < end
}

// clip returns the parts of the set inside [start, end).
func (s IDSet) clip(start, end uint64) []idRange {
	var out []idRange
	for i := sort.Search(len(s), func(i int) bool { return s[i].End > start }); i < len(s) && s[i].Start < end; i++ {
		out = append(out, idRange{max(s[i].Start, start), min(s[i].End, end)})
	}
	return out
}

// appendRange appends [a, b) to a sorted set, merging with the last range when they touch.
func (s IDSet) appendRange(a, b uint64) IDSet {
	if a >= b {
		return s
	}
	if n := len(s); n > 0 && s[n-1].End >= a {
		s[n-1].End = max(s[n-1].End, b)
		return s
	}
	return append(s, idRange{a, b})
}

// coverBudget bounds the boundary tiles computed at the cover zoom, which keeps memory small for huge regions.
const coverBudget = 1 << 17

// maxMercatorLat is the latitude where web mercator tiles end.
const maxMercatorLat = 85.0511287798066

// Cover returns the ids of tiles from minZoom to maxZoom that intersect region (nil = the whole world). Tiles are
// computed exactly at a cover zoom (maxZoom unless the region's outline would need too many boundary tiles); higher
// zooms take every descendant of the covered tiles and lower zooms their ancestors.
func Cover(region orb.MultiPolygon, minZoom, maxZoom uint8) IDSet {
	if minZoom > maxZoom {
		return nil
	}
	if region == nil {
		return IDSet{{zoomStart(minZoom), zoomStart(maxZoom + 1)}}
	}
	region = clampRegion(region)
	if len(region) == 0 {
		return nil
	}
	zc := coverZoom(region, maxZoom)
	base := levelCover(region, zc)
	var set IDSet
	for z := minZoom; z <= maxZoom; z++ {
		acc := zoomStart(z)
		if z >= zc {
			k := 2 * uint64(z-zc)
			for _, r := range base {
				set = set.appendRange(acc+r.Start<<k, acc+r.End<<k)
			}
			continue
		}
		k := 2 * uint64(zc-z)
		for _, r := range base {
			set = set.appendRange(acc+r.Start>>k, acc+((r.End-1)>>k)+1)
		}
	}
	return set
}

func clampRegion(mp orb.MultiPolygon) orb.MultiPolygon {
	out := make(orb.MultiPolygon, 0, len(mp))
	for _, poly := range mp {
		var p orb.Polygon
		for _, ring := range poly {
			r := make(orb.Ring, len(ring))
			for i, pt := range ring {
				r[i] = orb.Point{
					math.Max(-180, math.Min(180, pt[0])),
					math.Max(-maxMercatorLat, math.Min(maxMercatorLat, pt[1])),
				}
			}
			if len(r) >= 3 {
				p = append(p, r)
			}
		}
		if len(p) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// coverZoom picks the highest zoom up to maxZoom whose estimated boundary tile count stays within coverBudget.
func coverZoom(region orb.MultiPolygon, maxZoom uint8) uint8 {
	var perim0 float64
	segs := 0
	for _, poly := range region {
		for _, ring := range poly {
			for i := 1; i < len(ring); i++ {
				a := fraction(ring[i-1], 0)
				b := fraction(ring[i], 0)
				perim0 += math.Abs(a[0]-b[0]) + math.Abs(a[1]-b[1])
				segs++
			}
		}
	}
	z := maxZoom
	for z > 0 && perim0*math.Exp2(float64(z))+float64(2*segs) > coverBudget {
		z--
	}
	return z
}

// levelCover returns the level-local Hilbert index ranges (id minus zoomStart(z)) of tiles at z touching region.
func levelCover(region orb.MultiPolygon, z uint8) []idRange {
	seen := map[uint64]struct{}{}
	for _, poly := range region {
		for _, ring := range poly {
			lineCover(ring, z, func(x, y uint32) {
				seen[ZxyToID(z, x, y)-zoomStart(z)] = struct{}{}
			})
		}
	}
	boundary := make([]uint64, 0, len(seen))
	for id := range seen {
		boundary = append(boundary, id)
	}
	slices.Sort(boundary)

	// Project the region into tile coordinates at z so inside tests match how tilecover drew the boundary.
	proj := make(orb.MultiPolygon, len(region))
	for i, poly := range region {
		proj[i] = make(orb.Polygon, len(poly))
		for j, ring := range poly {
			r := make(orb.Ring, len(ring))
			for k, pt := range ring {
				r[k] = fraction(pt, z)
			}
			proj[i][j] = r
		}
	}
	inside := func(local uint64) bool {
		_, x, y := IDToZxy(zoomStart(z) + local)
		return planar.MultiPolygonContains(proj, orb.Point{float64(x) + 0.5, float64(y) + 0.5})
	}

	total := uint64(1) << (2 * uint64(z))
	var out []idRange
	add := func(a, b uint64) {
		if a >= b {
			return
		}
		if k := len(out); k > 0 && out[k-1].End >= a {
			out[k-1].End = max(out[k-1].End, b)
			return
		}
		out = append(out, idRange{a, b})
	}
	prev := uint64(0)
	for _, id := range boundary {
		// Tiles between boundary tiles form a connected stretch of the Hilbert curve that crosses no edge, so they
		// are all inside or all outside.
		if id > prev && inside(prev) {
			add(prev, id)
		}
		add(id, id+1)
		prev = id + 1
	}
	if prev < total && inside(prev) {
		add(prev, total)
	}
	return out
}

// BBoxRegion returns a bbox (west, south, east, north) as a region; west > east crosses the antimeridian.
func BBoxRegion(west, south, east, north float64) orb.MultiPolygon {
	return bboxToMultiPolygon(west, south, east, north)
}

// RegionFromGeometry converts a Polygon, MultiPolygon or Bound into a region.
func RegionFromGeometry(g orb.Geometry) (orb.MultiPolygon, bool) {
	switch v := g.(type) {
	case orb.MultiPolygon:
		return v, true
	case orb.Polygon:
		return orb.MultiPolygon{v}, true
	case orb.Bound:
		return bboxToMultiPolygon(v.Min[0], v.Min[1], v.Max[0], v.Max[1]), true
	case orb.Ring:
		return orb.MultiPolygon{{v}}, true
	}
	return nil, false
}

// fraction returns a point's fractional web mercator tile coordinates at zoom z.
func fraction(p orb.Point, z uint8) orb.Point {
	n := math.Exp2(float64(z))
	lat := math.Max(-maxMercatorLat, math.Min(maxMercatorLat, p[1]))
	sin := math.Sin(lat * math.Pi / 180)
	y := 0.5 - math.Log((1+sin)/(1-sin))/(4*math.Pi)
	return orb.Point{(p[0]/360 + 0.5) * n, y * n}
}

// lineCover calls fn for every tile at zoom z that the ring's edges pass through, stepping cell by cell along each
// edge so the boundary is 4-connected.
func lineCover(ring orb.Ring, z uint8, fn func(x, y uint32)) {
	n := math.Exp2(float64(z))
	emit := func(x, y float64) {
		fn(uint32(math.Max(0, math.Min(n-1, x))), uint32(math.Max(0, math.Min(n-1, y))))
	}
	for i := 0; i < len(ring); i++ {
		a := fraction(ring[i], z)
		if i+1 == len(ring) {
			emit(math.Floor(a[0]), math.Floor(a[1]))
			break
		}
		b := fraction(ring[i+1], z)
		x, y := math.Floor(a[0]), math.Floor(a[1])
		emit(x, y)
		dx, dy := b[0]-a[0], b[1]-a[1]
		if dx == 0 && dy == 0 {
			continue
		}
		sx, sy := -1.0, -1.0
		if dx > 0 {
			sx = 1
		}
		if dy > 0 {
			sy = 1
		}
		tMaxX, tMaxY := math.Inf(1), math.Inf(1)
		tdx, tdy := math.Inf(1), math.Inf(1)
		if dx != 0 {
			d := 0.0
			if dx > 0 {
				d = 1
			}
			tMaxX = math.Abs((d + x - a[0]) / dx)
			tdx = math.Abs(1 / dx)
		}
		if dy != 0 {
			d := 0.0
			if dy > 0 {
				d = 1
			}
			tMaxY = math.Abs((d + y - a[1]) / dy)
			tdy = math.Abs(1 / dy)
		}
		for tMaxX < 1 || tMaxY < 1 {
			if tMaxX < tMaxY {
				tMaxX += tdx
				x += sx
			} else {
				tMaxY += tdy
				y += sy
			}
			emit(x, y)
		}
	}
}
