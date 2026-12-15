// Derived from go-pmtiles v1.31.2 (pmtiles/extract.go), Copyright 2021 Protomaps LLC, BSD-3-Clause.
// See LICENSE in this directory. Changes: interval sets instead of roaring bitmaps, pluggable range readers,
// recursive leaf directories, a dry run that reads only directories, and retries per tile range.

package pmtiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paulmach/orb"
	"golang.org/x/sync/errgroup"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
)

// ExtractOptions selects what an extract keeps.
type ExtractOptions struct {
	// Region is a Polygon, MultiPolygon or Bound (nil = the whole world). A Bound with Min.X > Max.X crosses the
	// antimeridian.
	Region orb.Geometry
	// MinZoom is raised to the archive's min zoom when lower.
	MinZoom int
	// MaxZoom < 0 means the archive's max zoom; it is lowered to the archive's when higher.
	MaxZoom int
	// Overfetch is the share of extra bytes allowed per request to merge nearby ranges (0.05 = 5%).
	Overfetch float64
	// Concurrency is the number of parallel tile requests (default 4).
	Concurrency int
}

// Stats describes an extract.
type Stats struct {
	MinZoom, MaxZoom uint8
	TileCount        int64 // addressed tiles
	TileEntries      int64
	TileContents     int64
	TileBytes        int64 // size of the output's tile data section
	TotalBytes       int64 // size of the output file
	TransferBytes    int64 // tile bytes read from the source, overfetch included
	Requests         int   // range requests made, or that Extract would make
	Header           HeaderV3
}

type srcDstRange struct {
	SrcOffset uint64
	DstOffset uint64
	Length    uint64
}

type copyDiscard struct {
	Wanted  uint64
	Discard uint64
}

type overfetchRange struct {
	Rng          srcDstRange
	CopyDiscards []copyDiscard
}

// relevantEntries returns the tile entries of dir inside set (runs trimmed to the set) and the leaf entries whose
// span intersects it.
func relevantEntries(set IDSet, maxZoom uint8, dir []EntryV3) (tiles, leaves []EntryV3) {
	lastTile := zoomStart(maxZoom + 1)
	for i, e := range dir {
		if e.RunLength == 0 {
			end := lastTile
			if i+1 < len(dir) {
				end = dir[i+1].TileID
			}
			if end > e.TileID && set.Intersects(e.TileID, end) {
				leaves = append(leaves, e)
			}
			continue
		}
		for _, r := range set.clip(e.TileID, e.TileID+uint64(e.RunLength)) {
			tiles = append(tiles, EntryV3{r.Start, e.Offset, e.Length, uint32(r.End - r.Start)})
		}
	}
	return tiles, leaves
}

// reencodeEntries lays tile entries (sorted by tile id) out contiguously for the new archive. It returns the new
// entries, the source ranges to copy in destination order, the tile data length, addressed tiles and tile contents.
func reencodeEntries(dir []EntryV3) ([]EntryV3, []srcDstRange, uint64, uint64, uint64) {
	reencoded := make([]EntryV3, 0, len(dir))
	seen := make(map[uint64]uint64)
	var ranges []srcDstRange
	var addressed, dst uint64
	for _, e := range dir {
		if off, ok := seen[e.Offset]; ok {
			reencoded = append(reencoded, EntryV3{e.TileID, off, e.Length, e.RunLength})
		} else {
			if n := len(ranges); n > 0 && ranges[n-1].SrcOffset+ranges[n-1].Length == e.Offset {
				ranges[n-1].Length += uint64(e.Length)
			} else {
				ranges = append(ranges, srcDstRange{e.Offset, dst, uint64(e.Length)})
			}
			reencoded = append(reencoded, EntryV3{e.TileID, dst, e.Length, e.RunLength})
			seen[e.Offset] = dst
			dst += uint64(e.Length)
		}
		addressed += uint64(e.RunLength)
	}
	return reencoded, ranges, dst, addressed, uint64(len(seen))
}

type mergeItem struct {
	rng         srcDstRange
	cds         []copyDiscard
	bytesToNext uint64
	prev, next  *mergeItem
}

// mergeRanges merges neighbouring ranges, closest first, until the overfetch budget (a share of the total) is used.
// The result is sorted by length, longest first.
func mergeRanges(ranges []srcDstRange, overfetch float64) ([]overfetchRange, uint64) {
	if len(ranges) == 0 {
		return nil, 0
	}
	items := make([]*mergeItem, len(ranges))
	var total uint64
	for i, r := range ranges {
		gap := uint64(math.MaxUint64)
		if i+1 < len(ranges) && ranges[i+1].SrcOffset >= r.SrcOffset+r.Length {
			gap = ranges[i+1].SrcOffset - (r.SrcOffset + r.Length)
		}
		items[i] = &mergeItem{rng: r, bytesToNext: gap, cds: []copyDiscard{{r.Length, 0}}}
		total += r.Length
	}
	for i, it := range items {
		if i > 0 {
			it.prev = items[i-1]
		}
		if i+1 < len(items) {
			it.next = items[i+1]
		}
	}
	budget := uint64(float64(total) * overfetch)
	shortest := slices.Clone(items)
	sort.SliceStable(shortest, func(i, j int) bool { return shortest[i].bytesToNext < shortest[j].bytesToNext })
	for len(shortest) > 1 && shortest[0].bytesToNext <= budget && shortest[0].next != nil {
		it := shortest[0]
		nx := it.next
		nx.rng = srcDstRange{it.rng.SrcOffset, it.rng.DstOffset, it.rng.Length + it.bytesToNext + nx.rng.Length}
		nx.prev = it.prev
		if it.prev != nil {
			it.prev.next = nx
		}
		it.cds[len(it.cds)-1].Discard = it.bytesToNext
		nx.cds = append(it.cds, nx.cds...)
		budget -= it.bytesToNext
		shortest = shortest[1:]
	}
	sort.SliceStable(shortest, func(i, j int) bool { return shortest[i].rng.Length > shortest[j].rng.Length })
	out := make([]overfetchRange, len(shortest))
	var transfer uint64
	for i, it := range shortest {
		out[i] = overfetchRange{it.rng, it.cds}
		transfer += it.rng.Length
	}
	return out, transfer
}

type stowPlan struct {
	src       RangeReader
	srcHeader HeaderV3
	header    HeaderV3
	root      []byte
	leaves    []byte
	metadata  []byte
	tiles     []overfetchRange
	stats     Stats
}

func formatErr(err error) error {
	if errors.Is(err, core.ErrFormat) {
		return err
	}
	return fmt.Errorf("%w: %w", core.ErrFormat, err)
}

func makeStowPlan(ctx context.Context, src RangeReader, opts ExtractOptions) (*stowPlan, error) {
	first, err := readRange(ctx, src, 0, 16384)
	if err != nil {
		return nil, err
	}
	h, err := DeserializeHeader(first)
	if err != nil {
		return nil, formatErr(err)
	}
	if !h.Clustered {
		return nil, formatErr(errors.New("pmtiles: source archive must be clustered for extracts"))
	}
	if h.InternalCompression != Gzip && h.InternalCompression != NoCompression {
		return nil, formatErr(fmt.Errorf("pmtiles: directory compression %d not supported", h.InternalCompression))
	}
	minZ := max(opts.MinZoom, int(h.MinZoom))
	maxZ := int(h.MaxZoom)
	if opts.MaxZoom >= 0 {
		maxZ = min(opts.MaxZoom, maxZ)
	}
	if minZ > maxZ {
		return nil, fmt.Errorf("pmtiles: min zoom %d is above max zoom %d", minZ, maxZ)
	}
	var region orb.MultiPolygon
	if opts.Region != nil {
		var ok bool
		if region, ok = RegionFromGeometry(opts.Region); !ok {
			return nil, fmt.Errorf("pmtiles: unsupported region geometry %T", opts.Region)
		}
	}
	set := Cover(region, uint8(minZ), uint8(maxZ))
	p := &stowPlan{src: src, srcHeader: h}
	p.stats.Requests = 1

	var rootBytes []byte
	if h.RootOffset+h.RootLength <= uint64(len(first)) {
		rootBytes = first[h.RootOffset : h.RootOffset+h.RootLength]
	} else {
		if rootBytes, err = readExact(ctx, src, int64(h.RootOffset), int64(h.RootLength)); err != nil {
			return nil, err
		}
		p.stats.Requests++
	}
	if h.MetadataOffset+h.MetadataLength <= uint64(len(first)) {
		p.metadata = first[h.MetadataOffset : h.MetadataOffset+h.MetadataLength]
	}
	rootDir, err := DeserializeEntries(rootBytes, h.InternalCompression)
	if err != nil {
		return nil, formatErr(err)
	}
	tileEntries, leaves := relevantEntries(set, uint8(maxZ), rootDir)

	for depth := 0; len(leaves) > 0; depth++ {
		if depth >= 4 {
			return nil, formatErr(errors.New("pmtiles: leaf directories nested too deeply"))
		}
		var ranges []srcDstRange
		for _, l := range leaves {
			ranges = append(ranges, srcDstRange{h.LeafDirectoryOffset + l.Offset, 0, uint64(l.Length)})
		}
		slices.SortFunc(ranges, func(a, b srcDstRange) int {
			if a.SrcOffset < b.SrcOffset {
				return -1
			} else if a.SrcOffset > b.SrcOffset {
				return 1
			}
			return 0
		})
		ranges = slices.CompactFunc(ranges, func(a, b srcDstRange) bool { return a.SrcOffset == b.SrcOffset })
		merged, _ := mergeRanges(ranges, opts.Overfetch)
		var next []EntryV3
		for _, or := range merged {
			chunk, err := readExact(ctx, src, int64(or.Rng.SrcOffset), int64(or.Rng.Length))
			if err != nil {
				return nil, err
			}
			p.stats.Requests++
			pos := uint64(0)
			for _, cd := range or.CopyDiscards {
				dir, err := DeserializeEntries(chunk[pos:pos+cd.Wanted], h.InternalCompression)
				if err != nil {
					return nil, formatErr(err)
				}
				t, l := relevantEntries(set, uint8(maxZ), dir)
				tileEntries = append(tileEntries, t...)
				next = append(next, l...)
				pos += cd.Wanted + cd.Discard
			}
		}
		leaves = next
	}
	slices.SortFunc(tileEntries, func(a, b EntryV3) int {
		if a.TileID < b.TileID {
			return -1
		} else if a.TileID > b.TileID {
			return 1
		}
		return 0
	})

	reencoded, parts, tileDataLen, addressed, contents := reencodeEntries(tileEntries)
	p.tiles, _ = mergeRanges(parts, opts.Overfetch)
	var transfer uint64
	for _, r := range p.tiles {
		transfer += r.Rng.Length
	}
	p.root, p.leaves, _, err = BuildDirectories(reencoded, 16384-HeaderV3LenBytes, h.InternalCompression)
	if err != nil {
		return nil, err
	}

	nh := h
	nh.RootOffset = HeaderV3LenBytes
	nh.RootLength = uint64(len(p.root))
	nh.MetadataOffset = nh.RootOffset + nh.RootLength
	nh.LeafDirectoryOffset = nh.MetadataOffset + nh.MetadataLength
	nh.LeafDirectoryLength = uint64(len(p.leaves))
	nh.TileDataOffset = nh.LeafDirectoryOffset + nh.LeafDirectoryLength
	nh.TileDataLength = tileDataLen
	nh.AddressedTilesCount = addressed
	nh.TileEntriesCount = uint64(len(reencoded))
	nh.TileContentsCount = contents
	nh.MinZoom = uint8(minZ)
	nh.MaxZoom = uint8(maxZ)
	if region != nil {
		setBounds(&nh, h, opts.Region, region)
	}
	nh.CenterZoom = max(nh.MinZoom, min(nh.CenterZoom, nh.MaxZoom))
	p.header = nh

	p.stats.MinZoom, p.stats.MaxZoom = nh.MinZoom, nh.MaxZoom
	p.stats.TileCount = int64(addressed)
	p.stats.TileEntries = int64(len(reencoded))
	p.stats.TileContents = int64(contents)
	p.stats.TileBytes = int64(tileDataLen)
	p.stats.TotalBytes = int64(nh.TileDataOffset + nh.TileDataLength)
	p.stats.TransferBytes = int64(transfer)
	p.stats.Requests += len(p.tiles)
	if p.metadata == nil && h.MetadataLength > 0 {
		p.stats.Requests++
	}
	p.stats.Header = nh
	return p, nil
}

func setBounds(nh *HeaderV3, src HeaderV3, g orb.Geometry, region orb.MultiPolygon) {
	b := region.Bound()
	minLon, minLat := math.Max(b.Min[0], -180), math.Max(b.Min[1], -maxMercatorLat)
	maxLon, maxLat := math.Min(b.Max[0], 180), math.Min(b.Max[1], maxMercatorLat)
	sMinLon, sMinLat := float64(src.MinLonE7)/1e7, float64(src.MinLatE7)/1e7
	sMaxLon, sMaxLat := float64(src.MaxLonE7)/1e7, float64(src.MaxLatE7)/1e7
	if sMinLon < sMaxLon && sMinLat < sMaxLat && minLon < sMaxLon && maxLon > sMinLon && minLat < sMaxLat && maxLat > sMinLat {
		minLon, minLat = math.Max(minLon, sMinLon), math.Max(minLat, sMinLat)
		maxLon, maxLat = math.Min(maxLon, sMaxLon), math.Min(maxLat, sMaxLat)
	}
	centerLon, centerLat := (minLon+maxLon)/2, (minLat+maxLat)/2
	if bb, ok := g.(orb.Bound); ok && bb.Min[0] > bb.Max[0] {
		centerLon = (bb.Min[0] + bb.Max[0] + 360) / 2
		if centerLon > 180 {
			centerLon -= 360
		}
	}
	nh.MinLonE7, nh.MinLatE7 = int32(minLon*1e7), int32(minLat*1e7)
	nh.MaxLonE7, nh.MaxLatE7 = int32(maxLon*1e7), int32(maxLat*1e7)
	nh.CenterLonE7, nh.CenterLatE7 = int32(centerLon*1e7), int32(centerLat*1e7)
}

// DryRun computes an extract's exact output size and tile counts, reading only the source's directories.
func DryRun(ctx context.Context, src RangeReader, opts ExtractOptions) (Stats, error) {
	p, err := makeStowPlan(ctx, src, opts)
	if err != nil {
		return Stats{}, err
	}
	return p.stats, nil
}

// Extract copies the tiles of src selected by opts into dst as a new clustered archive. The header is written last,
// so an interrupted extract never looks valid. progress, when set, gets tile bytes transferred so far and the total.
func Extract(ctx context.Context, src RangeReader, opts ExtractOptions, dst io.WriterAt, progress func(done, total int64)) (Stats, error) {
	p, err := makeStowPlan(ctx, src, opts)
	if err != nil {
		return Stats{}, err
	}
	if f, ok := dst.(*os.File); ok {
		if err := f.Truncate(p.stats.TotalBytes); err != nil {
			return Stats{}, err
		}
	}
	h := p.header
	if _, err := dst.WriteAt(p.root, int64(h.RootOffset)); err != nil {
		return Stats{}, err
	}
	meta := p.metadata
	if meta == nil && h.MetadataLength > 0 {
		if meta, err = readExact(ctx, src, int64(p.srcHeader.MetadataOffset), int64(h.MetadataLength)); err != nil {
			return Stats{}, err
		}
	}
	if _, err := dst.WriteAt(meta, int64(h.MetadataOffset)); err != nil {
		return Stats{}, err
	}
	if _, err := dst.WriteAt(p.leaves, int64(h.LeafDirectoryOffset)); err != nil {
		return Stats{}, err
	}

	var done atomic.Int64
	var pmu sync.Mutex
	var last time.Time
	report := func(force bool) {
		if progress == nil {
			return
		}
		pmu.Lock()
		defer pmu.Unlock()
		if !force && time.Since(last) < 200*time.Millisecond {
			return
		}
		last = time.Now()
		progress(done.Load(), p.stats.TransferBytes)
	}

	g, ctx := errgroup.WithContext(ctx)
	copyOnce := func(or overfetchRange) (int64, error) {
		r, err := src.NewRangeReader(ctx, int64(p.srcHeader.TileDataOffset+or.Rng.SrcOffset), int64(or.Rng.Length))
		if err != nil {
			return 0, err
		}
		defer r.Close()
		w := io.NewOffsetWriter(dst, int64(h.TileDataOffset+or.Rng.DstOffset))
		cr := &countReader{r: r, n: &done, report: report}
		for _, cd := range or.CopyDiscards {
			if _, err := io.CopyN(w, cr, int64(cd.Wanted)); err != nil {
				return cr.read, err
			}
			if _, err := io.CopyN(io.Discard, cr, int64(cd.Discard)); err != nil {
				return cr.read, err
			}
		}
		return cr.read, nil
	}
	copyRange := func(or overfetchRange) error {
		for attempt := 0; ; attempt++ {
			n, err := copyOnce(or)
			if err == nil {
				return nil
			}
			done.Add(-n)
			if errors.Is(err, io.EOF) {
				err = fmt.Errorf("%w: %w", io.ErrUnexpectedEOF, err)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, ErrChanged) || attempt >= 3 || !download.Retryable(err) {
				return err
			}
			d := time.Duration(500<<attempt) * time.Millisecond
			t := time.NewTimer(d/2 + rand.N(d/2+1))
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
	}

	workers := opts.Concurrency
	if workers <= 0 {
		workers = 4
	}
	var qmu sync.Mutex
	queue := p.tiles
	for i := 0; i < workers; i++ {
		fromBack := i == 0 && workers > 1
		g.Go(func() error {
			for {
				qmu.Lock()
				if len(queue) == 0 {
					qmu.Unlock()
					return nil
				}
				var or overfetchRange
				if fromBack {
					or, queue = queue[len(queue)-1], queue[:len(queue)-1]
				} else {
					or, queue = queue[0], queue[1:]
				}
				qmu.Unlock()
				if err := copyRange(or); err != nil {
					qmu.Lock()
					queue = nil
					qmu.Unlock()
					return err
				}
			}
		})
	}
	if err := g.Wait(); err != nil {
		return Stats{}, err
	}
	report(true)
	if _, err := dst.WriteAt(SerializeHeader(h), 0); err != nil {
		return Stats{}, err
	}
	return p.stats, nil
}

type countReader struct {
	r      io.Reader
	n      *atomic.Int64
	read   int64
	report func(bool)
}

func (c *countReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	if n > 0 {
		c.read += int64(n)
		c.n.Add(int64(n))
		c.report(false)
	}
	return n, err
}

// ExtractFile runs Extract into a new file at path, removing it again if the extract fails.
func ExtractFile(ctx context.Context, src RangeReader, opts ExtractOptions, path string, progress func(done, total int64)) (Stats, error) {
	f, err := os.Create(path)
	if err != nil {
		return Stats{}, err
	}
	st, err := Extract(ctx, src, opts, f, progress)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return Stats{}, err
	}
	return st, nil
}
