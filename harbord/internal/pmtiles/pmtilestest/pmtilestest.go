// Package pmtilestest builds small clustered PMTiles archives and serves them the way tiles.overturemaps.org does,
// for tests.
package pmtilestest

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/pmtiles"
)

// Archive returns a clustered archive with a distinct tile for every tile id at zooms 0 to maxZoom.
func Archive(t testing.TB, maxZoom uint8) []byte {
	t.Helper()
	var entries []pmtiles.EntryV3
	var data []byte
	end := pmtiles.ZxyToID(maxZoom+1, 0, 0)
	for id := uint64(0); id < end; id++ {
		c := Tile(id)
		entries = append(entries, pmtiles.EntryV3{TileID: id, Offset: uint64(len(data)), Length: uint32(len(c)), RunLength: 1})
		data = append(data, c...)
	}
	root, leaves, _, err := pmtiles.BuildDirectories(entries, 16384-pmtiles.HeaderV3LenBytes, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	var meta bytes.Buffer
	zw := gzip.NewWriter(&meta)
	zw.Write([]byte(`{"name":"test","vector_layers":[]}`))
	zw.Close()
	h := pmtiles.HeaderV3{
		Clustered: true, InternalCompression: pmtiles.Gzip, TileCompression: pmtiles.NoCompression, TileType: pmtiles.Mvt,
		MaxZoom: maxZoom, MinLonE7: -180e7, MinLatE7: -85e7, MaxLonE7: 180e7, MaxLatE7: 85e7,
		RootOffset: pmtiles.HeaderV3LenBytes, RootLength: uint64(len(root)),
		AddressedTilesCount: end, TileEntriesCount: end, TileContentsCount: end,
	}
	h.MetadataOffset = h.RootOffset + h.RootLength
	h.MetadataLength = uint64(meta.Len())
	h.LeafDirectoryOffset = h.MetadataOffset + h.MetadataLength
	h.LeafDirectoryLength = uint64(len(leaves))
	h.TileDataOffset = h.LeafDirectoryOffset + h.LeafDirectoryLength
	h.TileDataLength = uint64(len(data))
	out := pmtiles.SerializeHeader(h)
	out = append(out, root...)
	out = append(out, meta.Bytes()...)
	out = append(out, leaves...)
	return append(out, data...)
}

// Tile is the content of tile id in archives from Archive.
func Tile(id uint64) []byte {
	z, x, y := pmtiles.IDToZxy(id)
	return []byte(fmt.Sprintf("tile %d/%d/%d #%d", z, x, y, id))
}

// Server serves archives by path with Range GETs and rejects HEAD with 400.
type Server struct {
	*httptest.Server
	mu    sync.Mutex
	files map[string][]byte
	gets  int
}

// NewServer serves files (path -> content) until the test ends.
func NewServer(t testing.TB, files map[string][]byte) *Server {
	s := &Server{files: files}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// Set replaces or adds a file.
func (s *Server) Set(path string, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path] = b
}

// Gets is the number of GET requests served.
func (s *Server) Gets() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.gets++
	b, ok := s.files[r.URL.Path]
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	sum := sha256.Sum256(b)
	w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:8])+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
}
