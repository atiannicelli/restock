package daemon

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"sort"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/pmtiles"
)

type mapArchive struct {
	storeID, supplyID, theme, title string
}

// mapArchives lists the PMTiles archives of every ready map entry.
func (d *Daemon) mapArchives(ctx context.Context) []mapArchive {
	entries, err := d.storeList(ctx)
	if err != nil {
		return nil
	}
	snap := d.cat.Snapshot()
	var out []mapArchive
	for i := range entries {
		e := &entries[i]
		it, ok := snapItem(snap, e.SupplyID)
		if !ok || it.Serve.Service != "maps" || (e.State != "ready" && e.State != "updating") {
			continue
		}
		dir, ok := d.entryDir(e)
		if !ok {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(dir, "*.pmtiles"))
		sort.Strings(files)
		for _, f := range files {
			theme := strings.TrimSuffix(filepath.Base(f), ".pmtiles")
			out = append(out, mapArchive{storeID: e.ID, supplyID: e.SupplyID, theme: theme, title: e.Title + " (" + theme + ")"})
		}
	}
	return out
}

func (d *Daemon) mapsAvailable(ctx context.Context) bool {
	return len(d.mapArchives(ctx)) > 0
}

// probeTiles reads an archive's header and directories over HTTP and fetches the tile at its centre at the minimum,
// middle and maximum zoom. It returns the zooms that had no tile there.
func probeTiles(ctx context.Context, client *http.Client, url string) ([]int, error) {
	src := pmtiles.NewHTTPRangeReader(client, url)
	b, err := readAll(ctx, src, 0, pmtiles.HeaderV3LenBytes)
	if err != nil {
		return nil, err
	}
	h, err := pmtiles.DeserializeHeader(b)
	if err != nil {
		return nil, err
	}
	lon, lat := float64(h.CenterLonE7)/1e7, float64(h.CenterLatE7)/1e7
	var missing []int
	for _, z := range []uint8{h.MinZoom, (h.MinZoom + h.MaxZoom) / 2, h.MaxZoom} {
		x, y := tileXY(z, lon, lat)
		e, ok, err := findEntry(ctx, src, h, pmtiles.ZxyToID(z, x, y))
		if err != nil {
			return nil, fmt.Errorf("zoom %d: %w", z, err)
		}
		if !ok {
			missing = append(missing, int(z))
			continue
		}
		if _, err := readAll(ctx, src, int64(h.TileDataOffset+e.Offset), int64(e.Length)); err != nil {
			return nil, fmt.Errorf("zoom %d tile: %w", z, err)
		}
	}
	return missing, nil
}

func findEntry(ctx context.Context, src pmtiles.RangeReader, h pmtiles.HeaderV3, id uint64) (pmtiles.EntryV3, bool, error) {
	off, n := h.RootOffset, h.RootLength
	for depth := 0; depth < 4; depth++ {
		b, err := readAll(ctx, src, int64(off), int64(n))
		if err != nil {
			return pmtiles.EntryV3{}, false, err
		}
		entries, err := pmtiles.DeserializeEntries(b, h.InternalCompression)
		if err != nil {
			return pmtiles.EntryV3{}, false, err
		}
		e, ok := pmtiles.FindTile(entries, id)
		if !ok {
			return e, false, nil
		}
		if e.RunLength > 0 {
			return e, true, nil
		}
		off, n = h.LeafDirectoryOffset+e.Offset, uint64(e.Length)
	}
	return pmtiles.EntryV3{}, false, fmt.Errorf("directories nest too deep")
}

func readAll(ctx context.Context, src pmtiles.RangeReader, off, n int64) ([]byte, error) {
	r, err := src.NewRangeReader(ctx, off, n)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, n))
	if err == nil && int64(len(b)) != n {
		err = io.ErrUnexpectedEOF
	}
	return b, err
}

// tileXY is the Web Mercator tile holding a point.
func tileXY(z uint8, lon, lat float64) (uint32, uint32) {
	n := float64(uint32(1) << z)
	x := (lon + 180) / 360 * n
	s := math.Sin(lat * math.Pi / 180)
	y := (0.5 - math.Log((1+s)/(1-s))/(4*math.Pi)) * n
	return clampTile(x, n), clampTile(y, n)
}

func clampTile(v, n float64) uint32 {
	switch {
	case v < 0:
		return 0
	case v >= n:
		return uint32(n) - 1
	}
	return uint32(v)
}
