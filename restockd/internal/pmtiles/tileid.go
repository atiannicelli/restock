// Derived from go-pmtiles v1.31.2 (pmtiles/tile_id.go), Copyright 2021 Protomaps LLC, BSD-3-Clause.
// See LICENSE in this directory.

package pmtiles

import "math/bits"

func rotate(n, x, y, rx, ry uint32) (uint32, uint32) {
	if ry == 0 {
		if rx != 0 {
			x = n - 1 - x
			y = n - 1 - y
		}
		return y, x
	}
	return x, y
}

// zoomStart is the first tile id of zoom z: (4^z - 1) / 3.
func zoomStart(z uint8) uint64 { return (uint64(1)<<(2*uint64(z)) - 1) / 3 }

// ZxyToID converts tile coordinates to a Hilbert tile id.
func ZxyToID(z uint8, x, y uint32) uint64 {
	acc := zoomStart(z)
	if z == 0 {
		return acc
	}
	n := uint32(z - 1)
	for s := uint32(1) << n; s > 0; s >>= 1 {
		rx := s & x
		ry := s & y
		acc += uint64((3*rx)^ry) << n
		x, y = rotate(s, x, y, rx, ry)
		n--
	}
	return acc
}

// IDToZxy converts a Hilbert tile id to tile coordinates.
func IDToZxy(i uint64) (uint8, uint32, uint32) {
	z := uint8(bits.Len64(3*i+1)-1) / 2
	t := i - zoomStart(z)
	var tx, ty uint32
	for a := uint8(0); a < z; a++ {
		s := uint32(1) << a
		rx := 1 & (uint32(t) >> 1)
		ry := 1 & (uint32(t) ^ rx)
		tx, ty = rotate(s, tx, ty, rx, ry)
		tx += rx << a
		ty += ry << a
		t >>= 2
	}
	return z, tx, ty
}

// idZoom returns the zoom level of a tile id.
func idZoom(i uint64) uint8 { return uint8(bits.Len64(3*i+1)-1) / 2 }
