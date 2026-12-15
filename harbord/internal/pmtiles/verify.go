// Derived from go-pmtiles v1.31.2 (pmtiles/verify.go), Copyright 2021 Protomaps LLC, BSD-3-Clause.
// See LICENSE in this directory. Changes: no roaring bitmaps (clustered archives are checked in offset order),
// errors instead of log lines, and zoom checks that allow empty zooms.

package pmtiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

// ReadHeader reads the header of a local archive.
func ReadHeader(path string) (HeaderV3, error) {
	f, err := os.Open(path)
	if err != nil {
		return HeaderV3{}, err
	}
	defer f.Close()
	b := make([]byte, HeaderV3LenBytes)
	if _, err := io.ReadFull(f, b); err != nil {
		return HeaderV3{}, formatErr(fmt.Errorf("%w: %w", ErrMagic, err))
	}
	h, err := DeserializeHeader(b)
	if err != nil {
		return HeaderV3{}, formatErr(err)
	}
	return h, nil
}

// Verify checks that path is a well-formed PMTiles v3 archive: header, section bounds, file size, every directory,
// and the header's tile counts. Failures wrap core.ErrFormat.
func Verify(ctx context.Context, path string) (HeaderV3, error) {
	h, err := ReadHeader(path)
	if err != nil {
		return h, err
	}
	r, err := OpenFile(path)
	if err != nil {
		return h, err
	}
	defer r.Close()
	size := uint64(r.Size())
	bad := func(format string, args ...any) (HeaderV3, error) {
		return h, fmt.Errorf("%w: %s: %s", core.ErrFormat, path, fmt.Sprintf(format, args...))
	}
	if h.RootOffset == 0 || h.MetadataOffset == 0 || h.LeafDirectoryOffset == 0 || h.TileDataOffset == 0 {
		return bad("zero section offset")
	}
	sections := []struct {
		name        string
		off, length uint64
	}{
		{"root directory", h.RootOffset, h.RootLength},
		{"metadata", h.MetadataOffset, h.MetadataLength},
		{"leaf directories", h.LeafDirectoryOffset, h.LeafDirectoryLength},
		{"tile data", h.TileDataOffset, h.TileDataLength},
	}
	for _, s := range sections {
		if s.off > size || s.length > size-s.off {
			return bad("%s at %d+%d is outside the %d-byte file", s.name, s.off, s.length, size)
		}
	}
	plain := HeaderV3LenBytes + h.RootLength + h.MetadataLength + h.LeafDirectoryLength + h.TileDataLength
	padded := 16384 + h.MetadataLength + h.LeafDirectoryLength + h.TileDataLength
	if size != plain && size != padded {
		return bad("file is %d bytes but the header describes %d", size, plain)
	}
	if h.MinZoom > h.MaxZoom {
		return bad("min zoom %d above max zoom %d", h.MinZoom, h.MaxZoom)
	}

	var addressed, entries, contents, current uint64
	var offsets map[uint64]struct{}
	if !h.Clustered {
		offsets = map[uint64]struct{}{}
	}
	var walk func(off, length uint64, depth int) error
	walk = func(off, length uint64, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > 4 {
			return errors.New("leaf directories nested too deeply")
		}
		b, err := readExact(ctx, r, int64(off), int64(length))
		if err != nil {
			return err
		}
		dir, err := DeserializeEntries(b, h.InternalCompression)
		if err != nil {
			return err
		}
		for i, e := range dir {
			if i > 0 && e.TileID <= dir[i-1].TileID {
				return fmt.Errorf("directory entries out of order at tile %d", e.TileID)
			}
			if e.RunLength == 0 {
				if e.Offset+uint64(e.Length) > h.LeafDirectoryLength {
					return fmt.Errorf("leaf directory %d+%d outside its section", e.Offset, e.Length)
				}
				if err := walk(h.LeafDirectoryOffset+e.Offset, uint64(e.Length), depth+1); err != nil {
					return err
				}
				continue
			}
			if e.Offset+uint64(e.Length) > h.TileDataLength {
				return fmt.Errorf("tile %d at %d+%d outside the tile data", e.TileID, e.Offset, e.Length)
			}
			if z := idZoom(e.TileID); z < h.MinZoom || z > h.MaxZoom {
				return fmt.Errorf("tile %d at zoom %d outside zooms %d-%d", e.TileID, z, h.MinZoom, h.MaxZoom)
			}
			if z := idZoom(e.TileID + uint64(e.RunLength) - 1); z > h.MaxZoom {
				return fmt.Errorf("tile run %d+%d reaches zoom %d", e.TileID, e.RunLength, z)
			}
			addressed += uint64(e.RunLength)
			entries++
			if h.Clustered {
				switch {
				case e.Offset == current:
					contents++
					current += uint64(e.Length)
				case e.Offset > current:
					return fmt.Errorf("tile %d out of order in a clustered archive", e.TileID)
				}
			} else if _, ok := offsets[e.Offset]; !ok {
				offsets[e.Offset] = struct{}{}
				contents++
			}
		}
		return nil
	}
	if err := walk(h.RootOffset, h.RootLength, 0); err != nil {
		if ctx.Err() != nil {
			return h, err
		}
		return bad("%v", err)
	}
	if h.Clustered && current != h.TileDataLength {
		return bad("tiles cover %d of %d tile data bytes", current, h.TileDataLength)
	}
	if addressed != h.AddressedTilesCount {
		return bad("header says %d addressed tiles, directories have %d", h.AddressedTilesCount, addressed)
	}
	if entries != h.TileEntriesCount {
		return bad("header says %d tile entries, directories have %d", h.TileEntriesCount, entries)
	}
	if contents != h.TileContentsCount {
		return bad("header says %d tile contents, directories have %d", h.TileContentsCount, contents)
	}
	return h, nil
}
