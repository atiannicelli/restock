package kiwix

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

type testEntry struct {
	ns       byte
	path     string
	title    string
	mime     string
	data     []byte
	redirect string // ns+path of the target
	cluster  int
}

type testZIM struct {
	major, minor uint16
	uuid         [16]byte
	entries      []testEntry
	// compressions per cluster: 1 none, 5 zstd.
	clusters []byte
}

// write builds a ZIM file: header, MIME list, path and title pointer lists, directory entries, cluster pointers,
// clusters and a checksum.
func (z testZIM) write(t testing.TB, path string) {
	t.Helper()
	le := binary.LittleEndian
	ents := append([]testEntry(nil), z.entries...)
	sort.Slice(ents, func(i, j int) bool {
		return string(ents[i].ns)+ents[i].path < string(ents[j].ns)+ents[j].path
	})
	index := map[string]int{}
	for i, e := range ents {
		index[string(e.ns)+e.path] = i
	}
	var mimes []string
	mimeIdx := map[string]int{}
	for _, e := range ents {
		if e.redirect == "" {
			if _, ok := mimeIdx[e.mime]; !ok {
				mimeIdx[e.mime] = len(mimes)
				mimes = append(mimes, e.mime)
			}
		}
	}
	// Blobs per cluster.
	blobs := make([][][]byte, len(z.clusters))
	blobOf := make([]int, len(ents))
	for i, e := range ents {
		if e.redirect != "" {
			continue
		}
		blobOf[i] = len(blobs[e.cluster])
		blobs[e.cluster] = append(blobs[e.cluster], e.data)
	}
	var clusterData [][]byte
	for c, comp := range z.clusters {
		var raw bytes.Buffer
		off := uint32(4 * (len(blobs[c]) + 1))
		for _, b := range blobs[c] {
			binary.Write(&raw, le, off)
			off += uint32(len(b))
		}
		binary.Write(&raw, le, off)
		for _, b := range blobs[c] {
			raw.Write(b)
		}
		body := raw.Bytes()
		if comp == 5 {
			enc, err := zstd.NewWriter(nil)
			if err != nil {
				t.Fatal(err)
			}
			body = enc.EncodeAll(body, nil)
			enc.Close()
		}
		clusterData = append(clusterData, append([]byte{comp}, body...))
	}

	var mimeList bytes.Buffer
	for _, m := range mimes {
		mimeList.WriteString(m)
		mimeList.WriteByte(0)
	}
	mimeList.WriteByte(0)

	var dirents [][]byte
	for i, e := range ents {
		var d bytes.Buffer
		if e.redirect != "" {
			binary.Write(&d, le, uint16(0xffff))
		} else {
			binary.Write(&d, le, uint16(mimeIdx[e.mime]))
		}
		d.WriteByte(0)
		d.WriteByte(e.ns)
		binary.Write(&d, le, uint32(0))
		if e.redirect != "" {
			target, ok := index[e.redirect]
			if !ok {
				t.Fatalf("redirect target %s missing", e.redirect)
			}
			binary.Write(&d, le, uint32(target))
		} else {
			binary.Write(&d, le, uint32(e.cluster))
			binary.Write(&d, le, uint32(blobOf[i]))
		}
		d.WriteString(e.path)
		d.WriteByte(0)
		d.WriteString(e.title)
		d.WriteByte(0)
		dirents = append(dirents, d.Bytes())
	}

	mimePos := uint64(80)
	pathPtrPos := mimePos + uint64(mimeList.Len())
	titlePtrPos := pathPtrPos + 8*uint64(len(ents))
	direntPos := titlePtrPos + 4*uint64(len(ents))
	pos := direntPos
	direntOffs := make([]uint64, len(ents))
	for i, d := range dirents {
		direntOffs[i] = pos
		pos += uint64(len(d))
	}
	clusterPtrPos := pos
	pos += 8 * uint64(len(clusterData))
	clusterOffs := make([]uint64, len(clusterData))
	for i, c := range clusterData {
		clusterOffs[i] = pos
		pos += uint64(len(c))
	}
	checksumPos := pos

	var f bytes.Buffer
	binary.Write(&f, le, uint32(zimMagic))
	binary.Write(&f, le, z.major)
	binary.Write(&f, le, z.minor)
	f.Write(z.uuid[:])
	binary.Write(&f, le, uint32(len(ents)))
	binary.Write(&f, le, uint32(len(clusterData)))
	binary.Write(&f, le, pathPtrPos)
	binary.Write(&f, le, titlePtrPos)
	binary.Write(&f, le, clusterPtrPos)
	binary.Write(&f, le, mimePos)
	binary.Write(&f, le, uint32(0xffffffff))
	binary.Write(&f, le, uint32(0xffffffff))
	binary.Write(&f, le, checksumPos)
	f.Write(mimeList.Bytes())
	for _, o := range direntOffs {
		binary.Write(&f, le, o)
	}
	for i := range ents {
		binary.Write(&f, le, uint32(i))
	}
	for _, d := range dirents {
		f.Write(d)
	}
	for _, o := range clusterOffs {
		binary.Write(&f, le, o)
	}
	for _, c := range clusterData {
		f.Write(c)
	}
	f.Write(make([]byte, 16))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, f.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

var testPNG = []byte("\x89PNG\r\n\x1a\nfake-icon")

// newTestZIM returns a new-namespace ZIM with metadata in a zstd cluster and the index, listing and icon in an
// uncompressed one.
func newTestZIM(title, name, lang string, uuidByte byte, fullText bool) testZIM {
	meta := func(k, v string) testEntry {
		return testEntry{ns: 'M', path: k, mime: "text/plain", data: []byte(v), cluster: 1}
	}
	z := testZIM{major: 6, minor: 1, uuid: [16]byte{uuidByte, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, clusters: []byte{1, 5}}
	tags := "test;offline"
	if fullText {
		tags += ";_ftindex:yes"
	}
	z.entries = []testEntry{
		meta("Title", title), meta("Name", name), meta("Flavour", "maxi"), meta("Language", lang),
		meta("Date", "2026-10-18"), meta("Description", title+" for tests"), meta("Creator", "Tester"),
		meta("Publisher", "openZIM"), meta("Tags", tags), meta("Counter", "text/html=3;image/png=2;image/jpeg=1"),
		{ns: 'M', path: "Illustration_48x48@1", mime: "image/png", data: testPNG, cluster: 0},
		{ns: 'C', path: "index.html", title: "Home", mime: "text/html", data: []byte("<html><head><title>Home</title></head><body><h1>Home</h1><p>Welcome</p></body></html>"), cluster: 1},
		{ns: 'C', path: "Water_purification", title: "Water purification", mime: "text/html", data: []byte("<p>Boil water</p>"), cluster: 1},
		{ns: 'C', path: "Fire", title: "Fire", mime: "text/html", data: []byte("<p>Fire</p>"), cluster: 1},
		{ns: 'C', path: "logo.png", mime: "image/png", data: testPNG, cluster: 0},
		{ns: 'W', path: "mainPage", redirect: "Cindex.html"},
		{ns: 'X', path: "listing/titleOrdered/v1", mime: "application/octet-stream", data: make([]byte, 12), cluster: 0},
	}
	if fullText {
		z.entries = append(z.entries, testEntry{ns: 'X', path: "fulltext/xapian", mime: "application/octet-stream", data: []byte("xapian-index"), cluster: 0})
	}
	return z
}

func TestReadZIMInfo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "survival_en_all_maxi_2026-10.zim")
	newTestZIM("Survival Wiki", "survival_en_all", "eng", 0xab, true).write(t, path)
	info, err := readZIMInfo(path)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	want := zimInfo{
		UUID: "ab010203-0405-0607-0809-0a0b0c0d0e0f", Title: "Survival Wiki", Name: "survival_en_all", Flavour: "maxi",
		Language: "eng", Date: "2026-10-18", Description: "Survival Wiki for tests", Creator: "Tester",
		Publisher: "openZIM", Tags: "test;offline;_ftindex:yes", ArticleCount: 3, MediaCount: 3, Counter: true,
		Bytes: st.Size(), FullText: true, FaviconMime: "image/png",
	}
	if !bytes.Equal(info.Favicon, testPNG) {
		t.Errorf("favicon = %q", info.Favicon)
	}
	info.Favicon = nil
	if !reflect.DeepEqual(*info, want) {
		t.Errorf("info =\n%+v\nwant\n%+v", *info, want)
	}
}

func TestReadZIMInfoOldNamespaces(t *testing.T) {
	z := testZIM{major: 5, minor: 0, uuid: [16]byte{1}, clusters: []byte{1}}
	z.entries = []testEntry{
		{ns: 'M', path: "Title", mime: "text/plain", data: []byte("Old")},
		{ns: 'M', path: "Language", mime: "text/plain", data: []byte("fra")},
		{ns: 'A', path: "One", mime: "text/html", data: []byte("1")},
		{ns: 'A', path: "Two", mime: "text/html", data: []byte("2")},
		{ns: 'I', path: "favicon.png", mime: "image/png", data: testPNG},
		{ns: '-', path: "favicon", redirect: "Ifavicon.png"},
	}
	path := filepath.Join(t.TempDir(), "old.zim")
	z.write(t, path)
	info, err := readZIMInfo(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Title != "Old" || info.ArticleCount != 2 || info.Counter || info.FullText || !bytes.Equal(info.Favicon, testPNG) {
		t.Errorf("info = %+v", info)
	}
}

func TestReadZIMInfoRejectsGarbage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.zim")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 200)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readZIMInfo(path); err == nil {
		t.Fatal("want error")
	}
}

func TestCounterSum(t *testing.T) {
	c := "text/html=10;image/png=3; image/jpeg = 2;application/javascript=4;video/webm=1"
	if n := counterSum(c, "image/", "video/", "audio/"); n != 6 {
		t.Errorf("media = %d", n)
	}
	if n := counterSum(c, "text/html"); n != 10 {
		t.Errorf("html = %d", n)
	}
}
