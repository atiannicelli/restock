// Derived from go-pmtiles v1.31.2 (pmtiles/directory.go), Copyright 2021 Protomaps LLC, BSD-3-Clause.
// See LICENSE in this directory.

// Package pmtiles reads, extracts and verifies PMTiles v3 archives. It is a trimmed fork of go-pmtiles that uses
// restockd's HTTP client and replaces roaring bitmaps with tile-id interval sets.
package pmtiles

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Compression is the compression applied to tiles or directories.
type Compression uint8

const (
	UnknownCompression Compression = 0
	NoCompression      Compression = 1
	Gzip               Compression = 2
	Brotli             Compression = 3
	Zstd               Compression = 4
)

// TileType is the format of the tiles in an archive.
type TileType uint8

const (
	UnknownTileType TileType = 0
	Mvt             TileType = 1
	Png             TileType = 2
	Jpeg            TileType = 3
	Webp            TileType = 4
	Avif            TileType = 5
	Mlt             TileType = 6
)

// HeaderV3LenBytes is the size of the fixed binary header.
const HeaderV3LenBytes = 127

// HeaderV3 is the binary header of a PMTiles v3 archive.
type HeaderV3 struct {
	SpecVersion         uint8
	RootOffset          uint64
	RootLength          uint64
	MetadataOffset      uint64
	MetadataLength      uint64
	LeafDirectoryOffset uint64
	LeafDirectoryLength uint64
	TileDataOffset      uint64
	TileDataLength      uint64
	AddressedTilesCount uint64
	TileEntriesCount    uint64
	TileContentsCount   uint64
	Clustered           bool
	InternalCompression Compression
	TileCompression     Compression
	TileType            TileType
	MinZoom             uint8
	MaxZoom             uint8
	MinLonE7            int32
	MinLatE7            int32
	MaxLonE7            int32
	MaxLatE7            int32
	CenterZoom          uint8
	CenterLonE7         int32
	CenterLatE7         int32
}

// EntryV3 is one directory entry. RunLength 0 marks a pointer to a leaf directory.
type EntryV3 struct {
	TileID    uint64
	Offset    uint64
	Length    uint32
	RunLength uint32
}

// maxDirEntries bounds a directory's entry count so a corrupt archive can't make us allocate without limit.
const maxDirEntries = 1 << 26

type nopWriteCloser struct{ *bytes.Buffer }

func (nopWriteCloser) Close() error { return nil }

// SerializeEntries encodes a directory.
func SerializeEntries(entries []EntryV3, compression Compression) ([]byte, error) {
	var b bytes.Buffer
	var w io.WriteCloser
	switch compression {
	case NoCompression:
		w = nopWriteCloser{&b}
	case Gzip:
		w, _ = gzip.NewWriterLevel(&b, gzip.BestCompression)
	default:
		return nil, fmt.Errorf("pmtiles: directory compression %d not supported", compression)
	}
	tmp := make([]byte, binary.MaxVarintLen64)
	put := func(v uint64) {
		n := binary.PutUvarint(tmp, v)
		w.Write(tmp[:n])
	}
	put(uint64(len(entries)))
	lastID := uint64(0)
	for _, e := range entries {
		put(e.TileID - lastID)
		lastID = e.TileID
	}
	for _, e := range entries {
		put(uint64(e.RunLength))
	}
	for _, e := range entries {
		put(uint64(e.Length))
	}
	for i, e := range entries {
		if i > 0 && e.Offset == entries[i-1].Offset+uint64(entries[i-1].Length) {
			put(0)
		} else {
			put(e.Offset + 1)
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// DeserializeEntries decodes a directory.
func DeserializeEntries(data []byte, compression Compression) ([]EntryV3, error) {
	var r io.Reader
	switch compression {
	case NoCompression:
		r = bytes.NewReader(data)
	case Gzip:
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("pmtiles: directory: %w", err)
		}
		defer gz.Close()
		r = gz
	default:
		return nil, fmt.Errorf("pmtiles: directory compression %d not supported", compression)
	}
	br := bufio.NewReader(r)
	read := func() (uint64, error) {
		v, err := binary.ReadUvarint(br)
		if err != nil {
			return 0, fmt.Errorf("pmtiles: truncated directory: %w", err)
		}
		return v, nil
	}
	n, err := read()
	if err != nil {
		return nil, err
	}
	if n > maxDirEntries {
		return nil, fmt.Errorf("pmtiles: directory claims %d entries", n)
	}
	entries := make([]EntryV3, n)
	lastID := uint64(0)
	for i := range entries {
		d, err := read()
		if err != nil {
			return nil, err
		}
		lastID += d
		entries[i].TileID = lastID
	}
	for i := range entries {
		v, err := read()
		if err != nil {
			return nil, err
		}
		entries[i].RunLength = uint32(v)
	}
	for i := range entries {
		v, err := read()
		if err != nil {
			return nil, err
		}
		entries[i].Length = uint32(v)
	}
	for i := range entries {
		v, err := read()
		if err != nil {
			return nil, err
		}
		if i > 0 && v == 0 {
			entries[i].Offset = entries[i-1].Offset + uint64(entries[i-1].Length)
		} else if v == 0 {
			return nil, errors.New("pmtiles: invalid first directory offset")
		} else {
			entries[i].Offset = v - 1
		}
	}
	return entries, nil
}

// FindTile finds the entry holding tileID in a sorted directory.
func FindTile(entries []EntryV3, tileID uint64) (EntryV3, bool) {
	m, n := 0, len(entries)-1
	for m <= n {
		k := (n + m) >> 1
		switch {
		case tileID > entries[k].TileID:
			m = k + 1
		case tileID < entries[k].TileID:
			n = k - 1
		default:
			return entries[k], true
		}
	}
	if n >= 0 {
		if entries[n].RunLength == 0 {
			return entries[n], true
		}
		if tileID-entries[n].TileID < uint64(entries[n].RunLength) {
			return entries[n], true
		}
	}
	return EntryV3{}, false
}

// SerializeHeader encodes a header.
func SerializeHeader(h HeaderV3) []byte {
	b := make([]byte, HeaderV3LenBytes)
	copy(b[0:7], "PMTiles")
	b[7] = 3
	le := binary.LittleEndian
	le.PutUint64(b[8:], h.RootOffset)
	le.PutUint64(b[16:], h.RootLength)
	le.PutUint64(b[24:], h.MetadataOffset)
	le.PutUint64(b[32:], h.MetadataLength)
	le.PutUint64(b[40:], h.LeafDirectoryOffset)
	le.PutUint64(b[48:], h.LeafDirectoryLength)
	le.PutUint64(b[56:], h.TileDataOffset)
	le.PutUint64(b[64:], h.TileDataLength)
	le.PutUint64(b[72:], h.AddressedTilesCount)
	le.PutUint64(b[80:], h.TileEntriesCount)
	le.PutUint64(b[88:], h.TileContentsCount)
	if h.Clustered {
		b[96] = 1
	}
	b[97] = uint8(h.InternalCompression)
	b[98] = uint8(h.TileCompression)
	b[99] = uint8(h.TileType)
	b[100] = h.MinZoom
	b[101] = h.MaxZoom
	le.PutUint32(b[102:], uint32(h.MinLonE7))
	le.PutUint32(b[106:], uint32(h.MinLatE7))
	le.PutUint32(b[110:], uint32(h.MaxLonE7))
	le.PutUint32(b[114:], uint32(h.MaxLatE7))
	b[118] = h.CenterZoom
	le.PutUint32(b[119:], uint32(h.CenterLonE7))
	le.PutUint32(b[123:], uint32(h.CenterLatE7))
	return b
}

// ErrMagic means the data is not a PMTiles v3 archive.
var ErrMagic = errors.New("pmtiles: not a PMTiles v3 archive")

// DeserializeHeader decodes a header.
func DeserializeHeader(d []byte) (HeaderV3, error) {
	h := HeaderV3{}
	if len(d) < HeaderV3LenBytes {
		return h, fmt.Errorf("%w: %d header bytes", ErrMagic, len(d))
	}
	if string(d[0:7]) != "PMTiles" {
		return h, ErrMagic
	}
	if d[7] != 3 {
		return h, fmt.Errorf("%w: spec version %d", ErrMagic, d[7])
	}
	le := binary.LittleEndian
	h.SpecVersion = d[7]
	h.RootOffset = le.Uint64(d[8:])
	h.RootLength = le.Uint64(d[16:])
	h.MetadataOffset = le.Uint64(d[24:])
	h.MetadataLength = le.Uint64(d[32:])
	h.LeafDirectoryOffset = le.Uint64(d[40:])
	h.LeafDirectoryLength = le.Uint64(d[48:])
	h.TileDataOffset = le.Uint64(d[56:])
	h.TileDataLength = le.Uint64(d[64:])
	h.AddressedTilesCount = le.Uint64(d[72:])
	h.TileEntriesCount = le.Uint64(d[80:])
	h.TileContentsCount = le.Uint64(d[88:])
	h.Clustered = d[96] == 1
	h.InternalCompression = Compression(d[97])
	h.TileCompression = Compression(d[98])
	h.TileType = TileType(d[99])
	h.MinZoom = d[100]
	h.MaxZoom = d[101]
	h.MinLonE7 = int32(le.Uint32(d[102:]))
	h.MinLatE7 = int32(le.Uint32(d[106:]))
	h.MaxLonE7 = int32(le.Uint32(d[110:]))
	h.MaxLatE7 = int32(le.Uint32(d[114:]))
	h.CenterZoom = d[118]
	h.CenterLonE7 = int32(le.Uint32(d[119:]))
	h.CenterLatE7 = int32(le.Uint32(d[123:]))
	return h, nil
}

func buildRootsLeaves(entries []EntryV3, leafSize int, compression Compression) ([]byte, []byte, int, error) {
	var rootEntries []EntryV3
	var leaves []byte
	numLeaves := 0
	for idx := 0; idx < len(entries); idx += leafSize {
		numLeaves++
		end := min(idx+leafSize, len(entries))
		serialized, err := SerializeEntries(entries[idx:end], compression)
		if err != nil {
			return nil, nil, 0, err
		}
		rootEntries = append(rootEntries, EntryV3{entries[idx].TileID, uint64(len(leaves)), uint32(len(serialized)), 0})
		leaves = append(leaves, serialized...)
	}
	root, err := SerializeEntries(rootEntries, compression)
	return root, leaves, numLeaves, err
}

// BuildDirectories lays out the root and leaf directories for sorted entries so the root fits in targetRootLen.
func BuildDirectories(entries []EntryV3, targetRootLen int, compression Compression) (root, leaves []byte, numLeaves int, err error) {
	if len(entries) < 16384 {
		root, err := SerializeEntries(entries, compression)
		if err != nil {
			return nil, nil, 0, err
		}
		if len(root) <= targetRootLen {
			return root, []byte{}, 0, nil
		}
	}
	leafSize := max(float32(len(entries))/3500, 4096)
	for {
		root, leaves, numLeaves, err := buildRootsLeaves(entries, int(leafSize), compression)
		if err != nil {
			return nil, nil, 0, err
		}
		if len(root) <= targetRootLen {
			return root, leaves, numLeaves, nil
		}
		leafSize *= 1.2
	}
}
