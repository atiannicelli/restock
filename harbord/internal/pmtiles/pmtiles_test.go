package pmtiles

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/planar"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

func TestHilbertNesting(t *testing.T) {
	for z := uint8(0); z < 7; z++ {
		n := uint32(1) << z
		for x := uint32(0); x < n; x++ {
			for y := uint32(0); y < n; y++ {
				id := ZxyToID(z, x, y)
				if gz, gx, gy := IDToZxy(id); gz != z || gx != x || gy != y {
					t.Fatalf("round trip %d/%d/%d -> %d/%d/%d", z, x, y, gz, gx, gy)
				}
				for _, d := range [][2]uint32{{0, 0}, {0, 1}, {1, 0}, {1, 1}} {
					c := ZxyToID(z+1, 2*x+d[0], 2*y+d[1])
					if (c-zoomStart(z+1))>>2 != id-zoomStart(z) {
						t.Fatalf("child of %d/%d/%d not nested", z, x, y)
					}
				}
			}
		}
	}
}

// bruteCover lists tiles intersecting region at maxZoom (centre inside, or an edge crossing the tile square) and
// their ancestors down to minZoom.
func bruteCover(region orb.MultiPolygon, minZoom, maxZoom uint8) map[uint64]bool {
	region = clampRegion(region)
	z := maxZoom
	n := uint32(1) << z
	proj := orb.MultiPolygon{}
	for _, poly := range region {
		var pp orb.Polygon
		for _, ring := range poly {
			var r orb.Ring
			for _, p := range ring {
				r = append(r, fraction(p, z))
			}
			pp = append(pp, r)
		}
		proj = append(proj, pp)
	}
	out := map[uint64]bool{}
	for x := uint32(0); x < n; x++ {
		for y := uint32(0); y < n; y++ {
			sq := orb.Bound{Min: orb.Point{float64(x), float64(y)}, Max: orb.Point{float64(x + 1), float64(y + 1)}}
			hit := planar.MultiPolygonContains(proj, sq.Center())
			for _, poly := range proj {
				for _, ring := range poly {
					for i := 0; i+1 < len(ring) && !hit; i++ {
						hit = segmentHitsBox(ring[i], ring[i+1], sq)
					}
				}
			}
			if !hit {
				continue
			}
			for zz := int(z); zz >= int(minZoom); zz-- {
				k := uint32(z) - uint32(zz)
				out[ZxyToID(uint8(zz), x>>k, y>>k)] = true
			}
		}
	}
	return out
}

func segmentHitsBox(a, b orb.Point, bx orb.Bound) bool {
	t0, t1 := 0.0, 1.0
	dx, dy := b[0]-a[0], b[1]-a[1]
	for _, c := range [][2]float64{{-dx, a[0] - bx.Min[0]}, {dx, bx.Max[0] - a[0]}, {-dy, a[1] - bx.Min[1]}, {dy, bx.Max[1] - a[1]}} {
		p, q := c[0], c[1]
		if p == 0 {
			if q < 0 {
				return false
			}
			continue
		}
		r := q / p
		if p < 0 {
			t0 = math.Max(t0, r)
		} else {
			t1 = math.Min(t1, r)
		}
		if t0 > t1 {
			return false
		}
	}
	return true
}

func setToMap(s IDSet) map[uint64]bool {
	m := map[uint64]bool{}
	for _, r := range s {
		for id := r.Start; id < r.End; id++ {
			m[id] = true
		}
	}
	return m
}

func TestCoverMatchesBruteForce(t *testing.T) {
	poly := orb.Polygon{
		{{-31.3, 12.7}, {12.1, -38.9}, {48.6, 3.3}, {21.7, 51.2}, {3.1, 9.4}, {-31.3, 12.7}},
		{{10.3, 1.1}, {20.9, 1.7}, {15.2, 12.6}, {10.3, 1.1}},
	}
	cases := []struct {
		name   string
		region orb.MultiPolygon
		minZ   uint8
		maxZ   uint8
	}{
		{"bbox", BBoxRegion(-12.34, 31.1, 27.77, 58.3), 0, 7},
		{"bbox-minzoom", BBoxRegion(-12.34, 31.1, 27.77, 58.3), 3, 6},
		{"antimeridian", BBoxRegion(170.3, -10.2, -170.6, 10.7), 0, 6},
		{"concave-with-hole", orb.MultiPolygon{poly}, 0, 7},
		{"small", BBoxRegion(2.2201, 48.8101, 2.4202, 48.9003), 0, 8},
	}
	for _, c := range cases {
		got := setToMap(Cover(c.region, c.minZ, c.maxZ))
		want := bruteCover(c.region, c.minZ, c.maxZ)
		for id := range want {
			if !got[id] {
				z, x, y := IDToZxy(id)
				t.Fatalf("%s: missing %d/%d/%d", c.name, z, x, y)
			}
		}
		for id := range got {
			if !want[id] {
				z, x, y := IDToZxy(id)
				t.Fatalf("%s: extra %d/%d/%d", c.name, z, x, y)
			}
		}
	}
}

func TestCoverIsSortedAndMerged(t *testing.T) {
	s := Cover(BBoxRegion(-12.34, 31.1, 27.77, 58.3), 0, 10)
	for i := 1; i < len(s); i++ {
		if s[i].Start <= s[i-1].End {
			t.Fatalf("ranges %v and %v overlap or touch", s[i-1], s[i])
		}
	}
	if !s.Contains(ZxyToID(0, 0, 0)) || s.Contains(ZxyToID(10, 0, 0)) {
		t.Fatal("Contains wrong")
	}
}

func TestCoverWorldAtHighZoom(t *testing.T) {
	start := time.Now()
	s := Cover(BBoxRegion(-180, -90, 180, 90), 0, 18)
	if want := zoomStart(19); s.Count() != want || len(s) != 1 {
		t.Fatalf("count %d ranges %d, want %d in one range", s.Count(), len(s), want)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("too slow")
	}
	if got := Cover(nil, 2, 4); len(got) != 1 || got[0] != (idRange{zoomStart(2), zoomStart(5)}) {
		t.Fatalf("world cover %v", got)
	}
}

// testArchive builds a clustered archive with every tile at z0-maxZ. Tiles whose id%10 < 4 share one "ocean"
// content, which makes runs and deduplicated offsets.
type testArchive struct {
	data  []byte
	tiles map[uint64][]byte
}

func tileContent(id uint64) []byte {
	if id%10 < 4 {
		return []byte("ocean")
	}
	return []byte(fmt.Sprintf("tile-%d-%s", id, bytes.Repeat([]byte{'x'}, int(id%17))))
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

func buildArchive(t *testing.T, maxZ uint8, leafSize int, nested bool, clustered bool) *testArchive {
	t.Helper()
	ta := &testArchive{tiles: map[uint64][]byte{}}
	var entries []EntryV3
	var tileData []byte
	seen := map[string]uint64{}
	for id := uint64(0); id < zoomStart(maxZ+1); id++ {
		c := tileContent(id)
		ta.tiles[id] = c
		if n := len(entries); n > 0 && entries[n-1].TileID+uint64(entries[n-1].RunLength) == id && string(ta.tiles[entries[n-1].TileID]) == string(c) {
			entries[n-1].RunLength++
			continue
		}
		off, ok := seen[string(c)]
		if !ok {
			off = uint64(len(tileData))
			tileData = append(tileData, c...)
			seen[string(c)] = off
		}
		entries = append(entries, EntryV3{id, off, uint32(len(c)), 1})
	}
	var root, leaves []byte
	var err error
	if leafSize == 0 {
		root, leaves, _, err = BuildDirectories(entries, 16384-HeaderV3LenBytes, Gzip)
	} else if !nested {
		root, leaves, _, err = buildRootsLeaves(entries, leafSize, Gzip)
	} else {
		// Two levels: leaves of tiles, then leaves of leaf pointers.
		var l1 []EntryV3
		for i := 0; i < len(entries); i += leafSize {
			b, _ := SerializeEntries(entries[i:min(i+leafSize, len(entries))], Gzip)
			l1 = append(l1, EntryV3{entries[i].TileID, uint64(len(leaves)), uint32(len(b)), 0})
			leaves = append(leaves, b...)
		}
		var rootEntries []EntryV3
		for i := 0; i < len(l1); i += 3 {
			b, _ := SerializeEntries(l1[i:min(i+3, len(l1))], Gzip)
			rootEntries = append(rootEntries, EntryV3{l1[i].TileID, uint64(len(leaves)), uint32(len(b)), 0})
			leaves = append(leaves, b...)
		}
		root, err = SerializeEntries(rootEntries, Gzip)
	}
	if err != nil {
		t.Fatal(err)
	}
	meta := gz([]byte(`{"name":"test","vector_layers":[]}`))
	h := HeaderV3{
		Clustered: clustered, InternalCompression: Gzip, TileCompression: Gzip, TileType: Mvt,
		MinZoom: 0, MaxZoom: maxZ, MinLonE7: -180e7, MinLatE7: -85e7, MaxLonE7: 180e7, MaxLatE7: 85e7, CenterZoom: 3,
		RootOffset: HeaderV3LenBytes, RootLength: uint64(len(root)),
	}
	h.MetadataOffset = h.RootOffset + h.RootLength
	h.MetadataLength = uint64(len(meta))
	h.LeafDirectoryOffset = h.MetadataOffset + h.MetadataLength
	h.LeafDirectoryLength = uint64(len(leaves))
	h.TileDataOffset = h.LeafDirectoryOffset + h.LeafDirectoryLength
	h.TileDataLength = uint64(len(tileData))
	h.TileEntriesCount = uint64(len(entries))
	h.AddressedTilesCount = zoomStart(maxZ + 1)
	h.TileContentsCount = uint64(len(seen))
	var buf bytes.Buffer
	buf.Write(SerializeHeader(h))
	buf.Write(root)
	buf.Write(meta)
	buf.Write(leaves)
	buf.Write(tileData)
	ta.data = buf.Bytes()
	return ta
}

type archiveServer struct {
	*httptest.Server
	etag  atomic.Value
	gets  atomic.Int32
	heads atomic.Int32
	// changeAfter switches the ETag after this many GETs (0 = never).
	changeAfter int32
}

func serveArchive(t *testing.T, data []byte) *archiveServer {
	s := &archiveServer{}
	s.etag.Store(`"abc123"`)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			s.heads.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if n := s.gets.Add(1); s.changeAfter > 0 && n > s.changeAfter {
			s.etag.Store(`"changed"`)
		}
		w.Header().Set("ETag", s.etag.Load().(string))
		http.ServeContent(w, r, "a.pmtiles", time.Unix(1700000000, 0), bytes.NewReader(data))
	}))
	t.Cleanup(s.Close)
	return s
}

// readAll returns every addressed tile of a local archive with its content.
func readAllTiles(t *testing.T, path string) map[uint64][]byte {
	t.Helper()
	h, err := ReadHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	out := map[uint64][]byte{}
	var walk func(off, length uint64)
	walk = func(off, length uint64) {
		dir, err := DeserializeEntries(data[off:off+length], h.InternalCompression)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range dir {
			if e.RunLength == 0 {
				walk(h.LeafDirectoryOffset+e.Offset, uint64(e.Length))
				continue
			}
			c := data[h.TileDataOffset+e.Offset : h.TileDataOffset+e.Offset+uint64(e.Length)]
			for i := uint64(0); i < uint64(e.RunLength); i++ {
				out[e.TileID+i] = c
			}
		}
	}
	walk(h.RootOffset, h.RootLength)
	return out
}

func TestExtractBBox(t *testing.T) {
	cases := []struct {
		name      string
		leafSize  int
		nested    bool
		overfetch float64
		opts      ExtractOptions
	}{
		{"root-only", 0, false, 0.05, ExtractOptions{Region: orb.Bound{Min: orb.Point{-12.34, 31.1}, Max: orb.Point{27.77, 58.3}}, MaxZoom: -1}},
		{"leaves", 50, false, 0, ExtractOptions{Region: orb.Bound{Min: orb.Point{-12.34, 31.1}, Max: orb.Point{27.77, 58.3}}, MinZoom: 2, MaxZoom: 5, Concurrency: 3}},
		{"nested-leaves", 40, true, 1, ExtractOptions{Region: orb.Bound{Min: orb.Point{170.3, -10.2}, Max: orb.Point{-170.6, 10.7}}, MaxZoom: 6}},
		{"world-overview", 64, false, 0.05, ExtractOptions{MaxZoom: 3}},
		{"empty-ish", 0, false, 0.05, ExtractOptions{Region: orb.Bound{Min: orb.Point{2.2201, 48.8101}, Max: orb.Point{2.4202, 48.9003}}, MinZoom: 4, MaxZoom: 6}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ta := buildArchive(t, 6, c.leafSize, c.nested, true)
			srv := serveArchive(t, ta.data)
			opts := c.opts
			opts.Overfetch = c.overfetch
			ctx := context.Background()

			dry, err := DryRun(ctx, NewHTTPRangeReader(srv.Client(), srv.URL), opts)
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "out.pmtiles")
			var lastDone, lastTotal int64
			st, err := ExtractFile(ctx, NewHTTPRangeReader(srv.Client(), srv.URL), opts, out, func(d, tot int64) { lastDone, lastTotal = d, tot })
			if err != nil {
				t.Fatal(err)
			}
			fi, _ := os.Stat(out)
			if dry.TotalBytes != fi.Size() || st.TotalBytes != fi.Size() {
				t.Fatalf("dry run %d, extract %d, file %d bytes", dry.TotalBytes, st.TotalBytes, fi.Size())
			}
			if lastDone != lastTotal || lastTotal != st.TransferBytes {
				t.Fatalf("progress %d/%d, transfer %d", lastDone, lastTotal, st.TransferBytes)
			}
			if _, err := Verify(ctx, out); err != nil {
				t.Fatal(err)
			}
			if srv.heads.Load() != 0 {
				t.Fatal("HEAD request made")
			}

			minZ, maxZ := uint8(max(opts.MinZoom, 0)), uint8(6)
			if opts.MaxZoom >= 0 {
				maxZ = uint8(opts.MaxZoom)
			}
			var region orb.MultiPolygon
			if opts.Region != nil {
				region, _ = RegionFromGeometry(opts.Region)
			}
			want := setToMap(Cover(region, minZ, maxZ))
			if region != nil {
				brute := bruteCover(region, minZ, maxZ)
				if len(brute) != len(want) {
					t.Fatalf("cover %d tiles, brute force %d", len(want), len(brute))
				}
			}
			got := readAllTiles(t, out)
			if len(got) != len(want) || st.TileCount != int64(len(want)) {
				t.Fatalf("got %d tiles (stats %d), want %d", len(got), st.TileCount, len(want))
			}
			for id := range want {
				if !bytes.Equal(got[id], ta.tiles[id]) {
					t.Fatalf("tile %d content %q, want %q", id, got[id], ta.tiles[id])
				}
			}
			h, _ := ReadHeader(out)
			if h.MinZoom != minZ || h.MaxZoom != maxZ || !h.Clustered {
				t.Fatalf("header %+v", h)
			}
		})
	}
}

func TestExtractFailsWhenArchiveChanges(t *testing.T) {
	ta := buildArchive(t, 6, 0, false, true)
	srv := serveArchive(t, ta.data)
	srv.changeAfter = 1
	out := filepath.Join(t.TempDir(), "out.pmtiles")
	_, err := ExtractFile(context.Background(), NewHTTPRangeReader(srv.Client(), srv.URL), ExtractOptions{MaxZoom: -1, Concurrency: 1}, out, nil)
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("partial output left behind")
	}
}

func TestExtractRejectsUnclustered(t *testing.T) {
	ta := buildArchive(t, 3, 0, false, false)
	srv := serveArchive(t, ta.data)
	_, err := DryRun(context.Background(), NewHTTPRangeReader(srv.Client(), srv.URL), ExtractOptions{MaxZoom: -1})
	if !errors.Is(err, core.ErrFormat) {
		t.Fatalf("err = %v", err)
	}
}

func TestHTTPRangeReaderNotFound(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	_, err := DryRun(context.Background(), NewHTTPRangeReader(srv.Client(), srv.URL), ExtractOptions{MaxZoom: -1})
	if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestHTTPRangeReaderRetriesAndRanges(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 1000)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.ServeContent(w, r, "x", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	rr := NewHTTPRangeReader(srv.Client(), srv.URL)
	b, err := readExact(context.Background(), rr, 1234, 10)
	if err != nil || string(b) != "4567890123" {
		t.Fatalf("%q %v", b, err)
	}
	if rr.Size() != int64(len(data)) {
		t.Fatalf("size %d", rr.Size())
	}
}

func TestVerifyDetectsDamage(t *testing.T) {
	ta := buildArchive(t, 5, 64, false, true)
	dir := t.TempDir()
	good := filepath.Join(dir, "good.pmtiles")
	os.WriteFile(good, ta.data, 0o644)
	if _, err := Verify(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	bad := map[string][]byte{
		"truncated": ta.data[:len(ta.data)-5],
		"magic":     append([]byte("PMTilez"), ta.data[7:]...),
		"short":     ta.data[:50],
	}
	counts := append([]byte{}, ta.data...)
	counts[72]++ // AddressedTilesCount
	bad["counts"] = counts
	for name, b := range bad {
		p := filepath.Join(dir, name)
		os.WriteFile(p, b, 0o644)
		if _, err := Verify(context.Background(), p); !errors.Is(err, core.ErrFormat) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func TestMergeRanges(t *testing.T) {
	ranges := []srcDstRange{{0, 0, 50}, {60, 50, 10}, {200, 60, 10}}
	got, transfer := mergeRanges(ranges, 0.2)
	if len(got) != 2 || transfer != 80 {
		t.Fatalf("%+v %d", got, transfer)
	}
	if got[0].Rng != (srcDstRange{0, 0, 70}) || len(got[0].CopyDiscards) != 2 || got[0].CopyDiscards[0] != (copyDiscard{50, 10}) {
		t.Fatalf("%+v", got[0])
	}
	tiles, leaves := relevantEntries(IDSet{{1, 3}, {4, 5}}, 4, []EntryV3{{0, 0, 10, 6}})
	sort.Slice(tiles, func(i, j int) bool { return tiles[i].TileID < tiles[j].TileID })
	if len(leaves) != 0 || len(tiles) != 2 || tiles[0] != (EntryV3{1, 0, 10, 2}) || tiles[1] != (EntryV3{4, 0, 10, 1}) {
		t.Fatalf("%+v", tiles)
	}
}
