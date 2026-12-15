// Derived from go-pmtiles v1.31.2 (pmtiles/region.go), Copyright 2021 Protomaps LLC, BSD-3-Clause.
// See LICENSE in this directory.

package pmtiles

import "github.com/paulmach/orb"

func bboxToMultiPolygon(minLon, minLat, maxLon, maxLat float64) orb.MultiPolygon {
	if minLon > maxLon {
		return orb.MultiPolygon{
			{{{minLon, maxLat}, {180, maxLat}, {180, minLat}, {minLon, minLat}, {minLon, maxLat}}},
			{{{-180, maxLat}, {maxLon, maxLat}, {maxLon, minLat}, {-180, minLat}, {-180, maxLat}}},
		}
	}
	return orb.MultiPolygon{{{{minLon, maxLat}, {maxLon, maxLat}, {maxLon, minLat}, {minLon, minLat}, {minLon, maxLat}}}}
}
