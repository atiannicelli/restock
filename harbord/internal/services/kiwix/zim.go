package kiwix

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	zimMagic     = 0x044D495A
	zimHeaderLen = 80
	mimeRedirect = 0xffff
	mimeLink     = 0xfffe
	mimeDeleted  = 0xfffd
	maxBlob      = 32 << 20
)

var errNoEntry = errors.New("zim: no such entry")

type zimHeader struct {
	Major, Minor  uint16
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

type zimReader struct {
	r     io.ReaderAt
	size  int64
	h     zimHeader
	mimes []string
}

type dirent struct {
	mime     uint16
	ns       byte
	redirect uint32
	cluster  uint32
	blob     uint32
	path     string
	title    string
}

func (d *dirent) key() string { return string(d.ns) + d.path }

func openZIM(r io.ReaderAt, size int64) (*zimReader, error) {
	buf := make([]byte, zimHeaderLen)
	if _, err := r.ReadAt(buf, 0); err != nil {
		return nil, fmt.Errorf("zim: header: %w", err)
	}
	le := binary.LittleEndian
	if le.Uint32(buf) != zimMagic {
		return nil, errors.New("zim: not a ZIM file")
	}
	z := &zimReader{r: r, size: size}
	h := &z.h
	h.Major, h.Minor = le.Uint16(buf[4:]), le.Uint16(buf[6:])
	copy(h.UUID[:], buf[8:24])
	h.EntryCount, h.ClusterCount = le.Uint32(buf[24:]), le.Uint32(buf[28:])
	h.PathPtrPos, h.TitlePtrPos = le.Uint64(buf[32:]), le.Uint64(buf[40:])
	h.ClusterPtrPos, h.MimeListPos = le.Uint64(buf[48:]), le.Uint64(buf[56:])
	h.MainPage, h.LayoutPage = le.Uint32(buf[64:]), le.Uint32(buf[68:])
	h.ChecksumPos = le.Uint64(buf[72:])
	if h.Major != 5 && h.Major != 6 {
		return nil, fmt.Errorf("zim: unsupported version %d.%d", h.Major, h.Minor)
	}
	for _, p := range []uint64{h.PathPtrPos, h.ClusterPtrPos, h.MimeListPos} {
		if p >= uint64(size) {
			return nil, errors.New("zim: truncated file")
		}
	}
	if h.PathPtrPos+8*uint64(h.EntryCount) > uint64(size) || h.ClusterPtrPos+8*uint64(h.ClusterCount) > uint64(size) {
		return nil, errors.New("zim: truncated file")
	}
	mb := make([]byte, min(int64(64<<10), size-int64(h.MimeListPos)))
	n, err := r.ReadAt(mb, int64(h.MimeListPos))
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	for _, s := range bytes.Split(mb[:n], []byte{0}) {
		if len(s) == 0 {
			break
		}
		z.mimes = append(z.mimes, string(s))
	}
	return z, nil
}

// newNamespaces reports whether the file uses the 2021 namespace scheme (content in C, metadata in M, X for indexes).
func (z *zimReader) newNamespaces() bool { return z.h.Major == 6 && z.h.Minor >= 1 }

func (z *zimReader) u64(off uint64) (uint64, error) {
	var b [8]byte
	if _, err := z.r.ReadAt(b[:], int64(off)); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(b[:]), nil
}

func (z *zimReader) entry(i uint32) (*dirent, error) {
	if i >= z.h.EntryCount {
		return nil, fmt.Errorf("zim: entry %d out of range", i)
	}
	off, err := z.u64(z.h.PathPtrPos + 8*uint64(i))
	if err != nil {
		return nil, err
	}
	return z.direntAt(int64(off))
}

func (z *zimReader) direntAt(off int64) (*dirent, error) {
	if off <= 0 || off >= z.size {
		return nil, errors.New("zim: bad directory entry offset")
	}
	for _, n := range []int64{1024, 64 << 10} {
		buf := make([]byte, min(n, z.size-off))
		m, err := z.r.ReadAt(buf, off)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if d, ok := parseDirent(buf[:m]); ok {
			return d, nil
		}
		if int64(m) < n {
			break
		}
	}
	return nil, errors.New("zim: bad directory entry")
}

func parseDirent(b []byte) (*dirent, bool) {
	if len(b) < 8 {
		return nil, false
	}
	le := binary.LittleEndian
	d := &dirent{mime: le.Uint16(b), ns: b[3]}
	var rest []byte
	switch d.mime {
	case mimeRedirect:
		if len(b) < 12 {
			return nil, false
		}
		d.redirect = le.Uint32(b[8:])
		rest = b[12:]
	case mimeLink, mimeDeleted:
		rest = b[8:]
	default:
		if len(b) < 16 {
			return nil, false
		}
		d.cluster, d.blob = le.Uint32(b[8:]), le.Uint32(b[12:])
		rest = b[16:]
	}
	path, rest, ok := bytes.Cut(rest, []byte{0})
	if !ok {
		return nil, false
	}
	title, _, ok := bytes.Cut(rest, []byte{0})
	if !ok {
		return nil, false
	}
	d.path, d.title = string(path), string(title)
	return d, true
}

// lowerBound returns the index of the first entry whose namespace+path is >= key.
func (z *zimReader) lowerBound(key string) (uint32, error) {
	var ferr error
	i := sort.Search(int(z.h.EntryCount), func(i int) bool {
		if ferr != nil {
			return true
		}
		d, err := z.entry(uint32(i))
		if err != nil {
			ferr = err
			return true
		}
		return d.key() >= key
	})
	return uint32(i), ferr
}

func (z *zimReader) find(ns byte, path string) (*dirent, error) {
	key := string(ns) + path
	i, err := z.lowerBound(key)
	if err != nil {
		return nil, err
	}
	if i >= z.h.EntryCount {
		return nil, errNoEntry
	}
	d, err := z.entry(i)
	if err != nil {
		return nil, err
	}
	if d.key() != key {
		return nil, errNoEntry
	}
	return d, nil
}

// countNamespace counts the entries in namespace ns.
func (z *zimReader) countNamespace(ns byte) (int64, error) {
	a, err := z.lowerBound(string(ns))
	if err != nil {
		return 0, err
	}
	b, err := z.lowerBound(string(ns + 1))
	if err != nil {
		return 0, err
	}
	return int64(b) - int64(a), nil
}

func (z *zimReader) resolve(d *dirent) (*dirent, error) {
	for range 8 {
		if d.mime != mimeRedirect {
			if d.mime == mimeLink || d.mime == mimeDeleted {
				return nil, errNoEntry
			}
			return d, nil
		}
		var err error
		if d, err = z.entry(d.redirect); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("zim: redirect loop")
}

func (z *zimReader) mime(d *dirent) string {
	if int(d.mime) < len(z.mimes) {
		return z.mimes[d.mime]
	}
	return ""
}

// blob returns an entry's content, or only its size when sizeOnly is set.
func (z *zimReader) blob(d *dirent, sizeOnly bool) ([]byte, int64, error) {
	d, err := z.resolve(d)
	if err != nil {
		return nil, 0, err
	}
	if d.cluster >= z.h.ClusterCount {
		return nil, 0, errors.New("zim: cluster out of range")
	}
	start, err := z.u64(z.h.ClusterPtrPos + 8*uint64(d.cluster))
	if err != nil {
		return nil, 0, err
	}
	end := uint64(z.size)
	if d.cluster+1 < z.h.ClusterCount {
		if next, err := z.u64(z.h.ClusterPtrPos + 8*uint64(d.cluster+1)); err == nil && next > start {
			end = next
		}
	} else if z.h.ChecksumPos > start && z.h.ChecksumPos <= uint64(z.size) {
		end = z.h.ChecksumPos
	}
	if start+1 >= end {
		return nil, 0, errors.New("zim: bad cluster offset")
	}
	var info [1]byte
	if _, err := z.r.ReadAt(info[:], int64(start)); err != nil {
		return nil, 0, err
	}
	body := io.NewSectionReader(z.r, int64(start)+1, int64(end-start-1))
	var rd io.Reader
	switch info[0] & 0x0f {
	case 0, 1:
		rd = body
	case 5:
		dec, err := zstd.NewReader(body, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
		if err != nil {
			return nil, 0, err
		}
		defer dec.Close()
		rd = dec
	case 4:
		if rd, err = unxz(body); err != nil {
			return nil, 0, err
		}
	default:
		return nil, 0, fmt.Errorf("zim: unsupported cluster compression %d", info[0]&0x0f)
	}
	osz := uint64(4)
	if info[0]&0x10 != 0 {
		osz = 8
	}
	readOff := func() (uint64, error) {
		var b [8]byte
		if _, err := io.ReadFull(rd, b[:osz]); err != nil {
			return 0, err
		}
		if osz == 4 {
			return uint64(binary.LittleEndian.Uint32(b[:])), nil
		}
		return binary.LittleEndian.Uint64(b[:]), nil
	}
	first, err := readOff()
	if err != nil {
		return nil, 0, fmt.Errorf("zim: cluster: %w", err)
	}
	if first%osz != 0 || first/osz < 2 || uint64(d.blob) >= first/osz-1 {
		return nil, 0, errors.New("zim: blob out of range")
	}
	offs := []uint64{first}
	for uint64(len(offs)) < uint64(d.blob)+2 {
		o, err := readOff()
		if err != nil {
			return nil, 0, fmt.Errorf("zim: cluster: %w", err)
		}
		offs = append(offs, o)
	}
	a, b := offs[d.blob], offs[d.blob+1]
	if b < a {
		return nil, 0, errors.New("zim: bad blob offsets")
	}
	size := int64(b - a)
	if sizeOnly {
		return nil, size, nil
	}
	if size > maxBlob {
		return nil, 0, errors.New("zim: blob too large")
	}
	pos := osz * uint64(len(offs))
	if a < pos {
		return nil, 0, errors.New("zim: bad blob offsets")
	}
	if _, err := io.CopyN(io.Discard, rd, int64(a-pos)); err != nil {
		return nil, 0, err
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(rd, data); err != nil {
		return nil, 0, err
	}
	return data, size, nil
}

// unxz decompresses an xz cluster (old ZIM files) with macOS's compression_tool; Go has no xz decoder in our deps.
func unxz(r io.Reader) (io.Reader, error) {
	in, err := io.ReadAll(io.LimitReader(r, 256<<20))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/compression_tool", "-decode", "-a", "lzma")
	cmd.Stdin = bytes.NewReader(in)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil && out.Len() == 0 {
		return nil, fmt.Errorf("zim: xz cluster: %v %s", err, strings.TrimSpace(stderr.String()))
	}
	return &out, nil
}

// zimInfo is what library.xml and the portal need from a ZIM file.
type zimInfo struct {
	UUID         string
	Title        string
	Name         string
	Flavour      string
	Language     string
	Date         string
	Description  string
	Creator      string
	Publisher    string
	Tags         string
	ArticleCount int64
	MediaCount   int64
	Counter      bool
	Bytes        int64
	FullText     bool
	Favicon      []byte
	FaviconMime  string
}

func readZIMInfo(path string) (*zimInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	z, err := openZIM(f, st.Size())
	if err != nil {
		return nil, err
	}
	u := z.h.UUID
	info := &zimInfo{
		UUID:  fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16]),
		Bytes: st.Size(),
	}
	meta := func(key string) string {
		d, err := z.find('M', key)
		if err != nil {
			return ""
		}
		b, _, err := z.blob(d, false)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	info.Title, info.Name, info.Flavour = meta("Title"), meta("Name"), meta("Flavour")
	info.Language, info.Date, info.Description = meta("Language"), meta("Date"), meta("Description")
	info.Creator, info.Publisher, info.Tags = meta("Creator"), meta("Publisher"), meta("Tags")

	counter := meta("Counter")
	info.Counter = counter != ""
	info.MediaCount = counterSum(counter, "image/", "video/", "audio/")
	if z.newNamespaces() {
		if d, err := z.find('X', "listing/titleOrdered/v1"); err == nil {
			if _, n, err := z.blob(d, true); err == nil {
				info.ArticleCount = n / 4
			}
		}
		if info.ArticleCount == 0 {
			info.ArticleCount, _ = z.countNamespace('C')
		}
	} else if info.ArticleCount = counterSum(counter, "text/html"); info.ArticleCount == 0 {
		info.ArticleCount, _ = z.countNamespace('A')
	}
	for _, k := range []struct {
		ns   byte
		path string
	}{{'X', "fulltext/xapian"}, {'Z', "/fulltextIndex/xapian"}} {
		if d, err := z.find(k.ns, k.path); err == nil {
			info.FullText = z.directAccess(d)
			break
		}
	}
	for _, k := range []struct {
		ns   byte
		path string
	}{{'M', "Illustration_48x48@1"}, {'-', "favicon"}, {'I', "favicon.png"}} {
		d, err := z.find(k.ns, k.path)
		if err != nil {
			continue
		}
		if r, err := z.resolve(d); err == nil {
			if b, _, err := z.blob(r, false); err == nil && len(b) > 0 && len(b) < 1<<20 {
				info.Favicon, info.FaviconMime = b, z.mime(r)
				if info.FaviconMime == "" || !strings.HasPrefix(info.FaviconMime, "image/") {
					info.FaviconMime = "image/png"
				}
				break
			}
		}
	}
	return info, nil
}

// counterSum sums the counts of a Counter value ("text/html=10;image/png=3") whose MIME type has one of prefixes.
func counterSum(counter string, prefixes ...string) int64 {
	var n int64
	for part := range strings.SplitSeq(counter, ";") {
		mime, count, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		mime = strings.TrimSpace(mime)
		for _, p := range prefixes {
			if strings.HasPrefix(mime, p) {
				v, _ := strconv.ParseInt(strings.TrimSpace(count), 10, 64)
				n += v
				break
			}
		}
	}
	return n
}

// directAccess reports whether an entry is stored uncompressed and non-empty, which a Xapian index must be to be used.
func (z *zimReader) directAccess(d *dirent) bool {
	d, err := z.resolve(d)
	if err != nil || d.cluster >= z.h.ClusterCount {
		return false
	}
	start, err := z.u64(z.h.ClusterPtrPos + 8*uint64(d.cluster))
	if err != nil {
		return false
	}
	var info [1]byte
	if _, err := z.r.ReadAt(info[:], int64(start)); err != nil || info[0]&0x0f > 1 {
		return false
	}
	_, n, err := z.blob(d, true)
	return err == nil && n > 0
}
