// Package formatcheck checks that downloaded files are what their names say they are.
package formatcheck

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/pmtiles"
)

// ZIMMagic is the little-endian magic number at the start of every ZIM file.
const ZIMMagic = 0x044D495A

// ZIMHeader is the fixed 80-byte ZIM file header.
type ZIMHeader struct {
	Magic         uint32
	MajorVersion  uint16
	MinorVersion  uint16
	UUID          [16]byte
	EntryCount    uint32
	ClusterCount  uint32
	PathPtrPos    uint64
	TitlePtrPos   uint64
	ClusterPtrPos uint64
	MimeListPos   uint64
	MainPage      uint32
	LayoutPage    uint32
	ChecksumPos   uint64
}

// ReadZIMHeader reads and sanity-checks a ZIM file's header against the file size.
func ReadZIMHeader(path string) (*ZIMHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var h ZIMHeader
	if err := binary.Read(f, binary.LittleEndian, &h); err != nil {
		return nil, fmt.Errorf("%w: %s: short ZIM header", core.ErrFormat, filepath.Base(path))
	}
	if err := h.check(st.Size()); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", core.ErrFormat, filepath.Base(path), err)
	}
	return &h, nil
}

func (h *ZIMHeader) check(size int64) error {
	if h.Magic != ZIMMagic {
		return fmt.Errorf("not a ZIM file (magic %#x)", h.Magic)
	}
	if h.MajorVersion != 5 && h.MajorVersion != 6 {
		return fmt.Errorf("unsupported ZIM version %d.%d", h.MajorVersion, h.MinorVersion)
	}
	if h.ChecksumPos+16 != uint64(size) {
		return fmt.Errorf("truncated or padded: checksum at %d, file is %d bytes", h.ChecksumPos, size)
	}
	u := uint64(size)
	fits := func(pos, n uint64) bool { return pos >= 80 && pos <= u && n <= (u-pos) }
	if !fits(h.PathPtrPos, uint64(h.EntryCount)*8) || !fits(h.ClusterPtrPos, uint64(h.ClusterCount)*8) {
		return fmt.Errorf("pointer lists exceed the file")
	}
	if h.TitlePtrPos != 0 && h.TitlePtrPos != ^uint64(0) && !fits(h.TitlePtrPos, uint64(h.EntryCount)*4) {
		return fmt.Errorf("title list exceeds the file")
	}
	if !fits(h.MimeListPos, 1) {
		return fmt.Errorf("MIME list outside the file")
	}
	if h.EntryCount == 0 {
		return fmt.Errorf("no entries")
	}
	return nil
}

var magics = map[string][][]byte{
	".zip":  {[]byte("PK\x03\x04"), []byte("PK\x05\x06")},
	".apk":  {[]byte("PK\x03\x04")},
	".jar":  {[]byte("PK\x03\x04")},
	".gz":   {{0x1f, 0x8b}},
	".tgz":  {{0x1f, 0x8b}},
	".xz":   {{0xfd, '7', 'z', 'X', 'Z', 0x00}},
	".pdf":  {[]byte("%PDF-")},
	".epub": {[]byte("PK\x03\x04")},
	".bz2":  {[]byte("BZh")},
	".zst":  {{0x28, 0xb5, 0x2f, 0xfd}},
	".png":  {{0x89, 'P', 'N', 'G'}},
	".zim":  {{0x5a, 0x49, 0x4d, 0x04}},
	".pmtiles": {
		[]byte("PMTiles"),
	},
}

// Check verifies a file's format from its extension: full header checks for .zim and .pmtiles, magic bytes for
// common archive and document types, JSON validity for .json, and an HTML sniff for everything else so an error
// page saved under a data file's name is caught. Unknown types pass.
func Check(ctx context.Context, path string) error {
	name := strings.ToLower(filepath.Base(path))
	ext := filepath.Ext(name)
	switch {
	case ext == ".zim":
		_, err := ReadZIMHeader(path)
		return err
	case ext == ".pmtiles":
		_, err := pmtiles.Verify(ctx, path)
		return err
	case ext == ".json":
		return checkJSON(path)
	}
	head, err := readHead(path, 512)
	if err != nil {
		return err
	}
	if want, ok := magics[ext]; ok {
		for _, m := range want {
			if bytes.HasPrefix(head, m) {
				return nil
			}
		}
		return fmt.Errorf("%w: %s does not look like a %s file%s", core.ErrFormat, filepath.Base(path), ext, htmlHint(head))
	}
	if ext != ".html" && ext != ".htm" && ext != ".txt" && ext != ".xml" && ext != ".svg" && looksHTML(head) {
		return fmt.Errorf("%w: %s is an HTML page", core.ErrFormat, filepath.Base(path))
	}
	return nil
}

func checkJSON(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	depth, values := 0, 0
	for {
		tok, err := dec.Token()
		if err == io.EOF && depth == 0 && values > 0 {
			return nil
		}
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return fmt.Errorf("%w: %s is not valid JSON: %v", core.ErrFormat, filepath.Base(path), err)
		}
		if d, ok := tok.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
			} else {
				depth--
			}
		}
		if depth == 0 {
			values++
		}
	}
}

func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	k, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	return buf[:k], nil
}

func looksHTML(head []byte) bool {
	s := strings.ToLower(strings.TrimSpace(string(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")))))
	return strings.HasPrefix(s, "<!doctype html") || strings.HasPrefix(s, "<html") || strings.HasPrefix(s, "<head")
}

func htmlHint(head []byte) string {
	if looksHTML(head) {
		return " (got an HTML page)"
	}
	return ""
}
