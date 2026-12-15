package maps

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// header is the part of a PMTiles v3 header the service uses.
type header struct {
	TileType         byte
	MinZoom, MaxZoom int
	Bounds           [4]float64 // west, south, east, north
	CenterZoom       int
	CenterLon        float64
	CenterLat        float64
}

const headerLen = 127

var errNotPMTiles = errors.New("not a PMTiles v3 archive")

// readHeader reads and checks the fixed 127-byte PMTiles v3 header.
func readHeader(path string) (header, error) {
	f, err := os.Open(path)
	if err != nil {
		return header{}, err
	}
	defer f.Close()
	b := make([]byte, headerLen)
	if _, err := io.ReadFull(f, b); err != nil {
		return header{}, fmt.Errorf("%s: %w", path, errNotPMTiles)
	}
	return parseHeader(b, path)
}

func parseHeader(b []byte, path string) (header, error) {
	if len(b) < headerLen || string(b[:7]) != "PMTiles" || b[7] != 3 {
		return header{}, fmt.Errorf("%s: %w", path, errNotPMTiles)
	}
	e7 := func(off int) float64 { return float64(int32(binary.LittleEndian.Uint32(b[off:]))) / 1e7 }
	h := header{
		TileType:   b[99],
		MinZoom:    int(b[100]),
		MaxZoom:    int(b[101]),
		Bounds:     [4]float64{e7(102), e7(106), e7(110), e7(114)},
		CenterZoom: int(b[118]),
		CenterLon:  e7(119),
		CenterLat:  e7(123),
	}
	if h.MinZoom > h.MaxZoom || h.MaxZoom > 32 {
		return header{}, fmt.Errorf("%s: zoom range %d-%d: %w", path, h.MinZoom, h.MaxZoom, errNotPMTiles)
	}
	return h, nil
}
