package fileset

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
)

// ChecksumConfig is the manifest's checksum block ($defs/checksum).
type ChecksumConfig struct {
	Kind      string `json:"kind"`
	Algorithm string `json:"algorithm,omitempty"`
	URLSuffix string `json:"url_suffix,omitempty"`
	Pattern   string `json:"pattern,omitempty"`
	Value     string `json:"value,omitempty"`
}

// Alg returns the configured algorithm, defaulting to sha256.
func (c *ChecksumConfig) Alg() string {
	if c == nil || c.Algorithm == "" {
		return "sha256"
	}
	return download.NormalizeAlgorithm(c.Algorithm)
}

// HexLen returns the digest length in hex characters for an algorithm.
func HexLen(alg string) int {
	switch download.NormalizeAlgorithm(alg) {
	case "md5":
		return 32
	case "sha1":
		return 40
	}
	return 64
}

const maxChecksumBody = 4 << 20

// ApplyChecksums fills in each file's expected checksum as cfg says. index is the body of the page the files were
// listed in (for kind "index"). Kind "none" keeps checksums the source already supplied (such as GitHub digests).
func ApplyChecksums(ctx context.Context, env *core.Env, files []core.RemoteFile, cfg *ChecksumConfig, index []byte) error {
	if cfg == nil {
		return nil
	}
	alg := cfg.Alg()
	switch cfg.Kind {
	case "", "none":
		return nil
	case "pinned":
		v := strings.ToLower(strings.TrimSpace(cfg.Value))
		if len(v) != HexLen(alg) {
			return fmt.Errorf("pinned %s checksum %q has the wrong length", alg, cfg.Value)
		}
		for i := range files {
			files[i].Checksum = &core.Checksum{Algorithm: alg, Value: v}
		}
	case "sidecar":
		if cfg.URLSuffix == "" {
			return errors.New("sidecar checksum needs url_suffix")
		}
		for i := range files {
			u := files[i].URL + cfg.URLSuffix
			body, _, err := download.Get(ctx, env.HTTP, u, nil, maxChecksumBody)
			if err != nil {
				return checksumFetchErr(u, err)
			}
			h, err := FindHash(body, cfg.Pattern, alg, fileNames(files[i])...)
			if err != nil {
				return fmt.Errorf("%s: %w", u, err)
			}
			files[i].Checksum = &core.Checksum{Algorithm: alg, Value: h}
		}
	case "index":
		if cfg.Pattern == "" {
			return errors.New("index checksum needs a pattern")
		}
		for i := range files {
			h, err := FindHash(index, cfg.Pattern, alg, fileNames(files[i])...)
			if err != nil {
				return fmt.Errorf("index checksum for %s: %w", files[i].Name, err)
			}
			files[i].Checksum = &core.Checksum{Algorithm: alg, Value: h}
		}
	case "meta4":
		for i := range files {
			u := files[i].URL + ".meta4"
			body, _, err := download.Get(ctx, env.HTTP, u, nil, maxChecksumBody)
			if err != nil {
				return checksumFetchErr(u, err)
			}
			ml, err := ParseMeta4(body)
			if err != nil {
				return err
			}
			mf := ml.Find(fileNames(files[i])...)
			if mf == nil {
				return fmt.Errorf("%w: %s does not describe %s", core.ErrChecksum, u, files[i].Name)
			}
			mf.Apply(&files[i])
		}
	default:
		return fmt.Errorf("unknown checksum kind %q", cfg.Kind)
	}
	return nil
}

func checksumFetchErr(u string, err error) error {
	if errors.Is(err, core.ErrNotFound) {
		return fmt.Errorf("%w: published checksum %s is missing", core.ErrChecksum, u)
	}
	return fmt.Errorf("fetching checksum %s: %w", u, err)
}

func fileNames(f core.RemoteFile) []string {
	names := []string{path.Base(f.Name)}
	if n := FileNameFromURL(f.URL); n != "" && n != names[0] {
		names = append(names, n)
	}
	return names
}

// FindHash extracts a hex digest from a checksum page. With a pattern, its "hash" group is used, and when the pattern
// has a "file" group the match for one of names wins. Without a pattern, a line naming the file wins, else the first
// digest of the right length.
func FindHash(body []byte, pattern, alg string, names ...string) (string, error) {
	n := HexLen(alg)
	valid := func(h string) (string, bool) {
		h = strings.ToLower(strings.TrimSpace(h))
		if len(h) != n {
			return "", false
		}
		for _, c := range h {
			if !strings.ContainsRune("0123456789abcdef", c) {
				return "", false
			}
		}
		return h, true
	}
	if pattern != "" {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return "", fmt.Errorf("checksum pattern: %w", err)
		}
		hi, fi := re.SubexpIndex("hash"), re.SubexpIndex("file")
		if hi < 0 {
			return "", errors.New("checksum pattern has no 'hash' group")
		}
		for _, m := range re.FindAllSubmatch(body, -1) {
			if fi >= 0 && !matchesName(string(m[fi]), names) {
				continue
			}
			if h, ok := valid(string(m[hi])); ok {
				return h, nil
			}
		}
		return "", fmt.Errorf("%w: no %s checksum found", core.ErrChecksum, alg)
	}
	hexRe := regexp.MustCompile(`(?i)\b[0-9a-f]{` + strconv.Itoa(n) + `}\b`)
	for _, line := range bytes.Split(body, []byte("\n")) {
		for _, fld := range strings.Fields(string(line)) {
			if matchesName(strings.TrimLeft(fld, "*()"), names) {
				if m := hexRe.Find(line); m != nil {
					h, _ := valid(string(m))
					return h, nil
				}
			}
		}
	}
	if m := hexRe.Find(body); m != nil {
		h, _ := valid(string(m))
		return h, nil
	}
	return "", fmt.Errorf("%w: no %s checksum found", core.ErrChecksum, alg)
}

func matchesName(s string, names []string) bool {
	s = strings.Trim(s, "()")
	for _, n := range names {
		if s == n || path.Base(s) == n {
			return true
		}
	}
	return false
}

// FileNameFromURL returns the unescaped last path segment of a URL, or "".
func FileNameFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	b := path.Base(u.Path)
	if b == "/" || b == "." {
		return ""
	}
	return b
}

// Metalink is a parsed Metalink 4 (RFC 5854) document.
type Metalink struct {
	Files []Meta4File `xml:"file"`
}

// Meta4File is one file of a Metalink document.
type Meta4File struct {
	Name   string      `xml:"name,attr"`
	Size   int64       `xml:"size"`
	Hashes []Meta4Hash `xml:"hash"`
	URLs   []Meta4URL  `xml:"url"`
}

// Meta4Hash is a whole-file hash; Type is e.g. "sha-256".
type Meta4Hash struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

// Meta4URL is a mirror; lower Priority is preferred.
type Meta4URL struct {
	Priority int    `xml:"priority,attr"`
	Location string `xml:"location,attr"`
	URL      string `xml:",chardata"`
}

// ParseMeta4 parses a Metalink 4 document.
func ParseMeta4(data []byte) (*Metalink, error) {
	var m Metalink
	if err := xml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%w: metalink: %v", core.ErrFormat, err)
	}
	if len(m.Files) == 0 {
		return nil, fmt.Errorf("%w: metalink lists no files", core.ErrFormat)
	}
	return &m, nil
}

// Find returns the file with one of the given names, or the only file.
func (m *Metalink) Find(names ...string) *Meta4File {
	for i := range m.Files {
		if matchesName(m.Files[i].Name, names) {
			return &m.Files[i]
		}
	}
	if len(m.Files) == 1 {
		return &m.Files[0]
	}
	return nil
}

// Checksum returns the strongest whole-file hash (sha-256, then sha-1, then md5).
func (f *Meta4File) Checksum() *core.Checksum {
	for _, want := range []string{"sha256", "sha1", "md5"} {
		for _, h := range f.Hashes {
			if download.NormalizeAlgorithm(h.Type) == want {
				v := strings.ToLower(strings.TrimSpace(h.Value))
				if len(v) == HexLen(want) {
					return &core.Checksum{Algorithm: want, Value: v}
				}
			}
		}
	}
	return nil
}

// Mirrors returns the mirror URLs, most preferred first.
func (f *Meta4File) Mirrors() []string {
	urls := append([]Meta4URL(nil), f.URLs...)
	sort.SliceStable(urls, func(i, j int) bool {
		pi, pj := urls[i].Priority, urls[j].Priority
		if pi == 0 {
			pi = 1 << 30
		}
		if pj == 0 {
			pj = 1 << 30
		}
		return pi < pj
	})
	var out []string
	for _, u := range urls {
		if s := strings.TrimSpace(u.URL); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Apply copies the size, checksum and mirrors into rf, keeping rf.URL first.
func (f *Meta4File) Apply(rf *core.RemoteFile) {
	if f.Size > 0 {
		rf.Bytes = f.Size
	}
	if c := f.Checksum(); c != nil {
		rf.Checksum = c
	}
	seen := map[string]bool{rf.URL: true}
	for _, m := range rf.Mirrors {
		seen[m] = true
	}
	for _, m := range f.Mirrors() {
		if !seen[m] {
			seen[m] = true
			rf.Mirrors = append(rf.Mirrors, m)
		}
	}
}
