// Package httpindex implements the http-index adapter (files listed on an HTML page or in a JSON index) and the
// index-field size resolver.
package httpindex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/html"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
)

// Name is the adapter name in the manifest.
const Name = "http-index"

const maxIndexBytes = 32 << 20

// Config is $defs/config-http-index.
type Config struct {
	IndexURL     string                  `json:"index_url"`
	Format       string                  `json:"format"`
	LinkPattern  string                  `json:"link_pattern,omitempty"`
	ItemsPath    string                  `json:"items_path,omitempty"`
	Filter       map[string]any          `json:"filter,omitempty"`
	URLField     string                  `json:"url_field,omitempty"`
	VersionField string                  `json:"version_field,omitempty"`
	SizeField    string                  `json:"size_field,omitempty"`
	KeyField     string                  `json:"key_field,omitempty"`
	Select       string                  `json:"select,omitempty"`
	Include      []string                `json:"include,omitempty"`
	VersionFrom  string                  `json:"version_from,omitempty"`
	Checksum     *fileset.ChecksumConfig `json:"checksum,omitempty"`
	Unpack       string                  `json:"unpack,omitempty"`
}

func decode(req core.Request) (*Config, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, err
	}
	if c.IndexURL == "" {
		return nil, fmt.Errorf("%s: config needs index_url", Name)
	}
	if c.Select == "" {
		c.Select = "newest"
	}
	if c.VersionFrom == "" {
		c.VersionFrom = "match"
	}
	switch c.Format {
	case "html":
		if c.LinkPattern == "" {
			return nil, fmt.Errorf("%s: html index needs link_pattern", Name)
		}
	case "json":
		if c.ItemsPath == "" || c.URLField == "" {
			return nil, fmt.Errorf("%s: json index needs items_path and url_field", Name)
		}
	default:
		return nil, fmt.Errorf("%s: unknown format %q", Name, c.Format)
	}
	return &c, nil
}

// Candidate is one file found in an index.
type Candidate struct {
	URL     string
	Version string
	Key     string
	Bytes   int64
}

// Adapter is the http-index adapter.
type Adapter struct{}

func (Adapter) Name() string { return Name }

// Check lists the index, picks the newest file or every included file, and works out the version.
func (Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	body, _, err := download.Get(ctx, env.HTTP, c.IndexURL, nil, maxIndexBytes)
	if err != nil {
		return nil, fmt.Errorf("index %s: %w", c.IndexURL, err)
	}
	var cands []Candidate
	if c.Format == "html" {
		cands, err = htmlCandidates(body, c)
	} else {
		cands, err = jsonCandidates(body, c)
	}
	if err != nil {
		return nil, err
	}
	if len(cands) == 0 {
		return nil, fmt.Errorf("%s: %w in %s", Name, fileset.ErrNoFiles, c.IndexURL)
	}
	cands, err = choose(cands, c, env)
	if err != nil {
		return nil, err
	}

	v := &core.Version{}
	names := map[string]int{}
	for _, cd := range cands {
		names[fileset.FileNameFromURL(cd.URL)]++
	}
	for _, cd := range cands {
		name := fileset.FileNameFromURL(cd.URL)
		if name == "" {
			name = cd.Key
		}
		if names[name] > 1 && cd.Key != "" && cd.Key != name {
			name = safeName(cd.Key) + "-" + name
		}
		v.Files = append(v.Files, core.RemoteFile{Name: name, URL: cd.URL, Bytes: cd.Bytes})
	}
	seen := map[string]bool{}
	for _, f := range v.Files {
		if seen[f.Name] {
			return nil, fmt.Errorf("%s: two files are both named %s; set key_field", Name, f.Name)
		}
		seen[f.Name] = true
	}

	switch c.VersionFrom {
	case "match":
		v.ID = matchVersion(cands)
	case "last_modified", "etag":
		if err := probeVersion(ctx, env, v, c.VersionFrom); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%s: unknown version_from %q", Name, c.VersionFrom)
	}
	if err := fileset.ApplyChecksums(ctx, env, v.Files, c.Checksum, body); err != nil {
		return nil, err
	}
	return v, nil
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' {
			return '_'
		}
		return r
	}, s)
}

func choose(cands []Candidate, c *Config, env *core.Env) ([]Candidate, error) {
	switch c.Select {
	case "newest":
		sort.SliceStable(cands, func(i, j int) bool {
			a, b := cands[i], cands[j]
			if x := fileset.CompareVersions(a.Version, b.Version); x != 0 {
				return x > 0
			}
			return fileset.CompareVersions(fileset.FileNameFromURL(a.URL), fileset.FileNameFromURL(b.URL)) > 0
		})
		return cands[:1], nil
	case "all":
		if len(c.Include) == 0 {
			return cands, nil
		}
		want := map[string]bool{}
		for _, k := range c.Include {
			want[k] = true
		}
		var out []Candidate
		found := map[string]bool{}
		for _, cd := range cands {
			if want[cd.Key] && !found[cd.Key] {
				found[cd.Key] = true
				out = append(out, cd)
			}
		}
		var missing []string
		for _, k := range c.Include {
			if !found[k] {
				missing = append(missing, k)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("%s: %w: none of %v are in the index", Name, fileset.ErrNoFiles, c.Include)
		}
		if len(missing) > 0 && env != nil && env.Log != nil {
			env.Log.Warn("http-index: included files are missing from the index", "missing", missing)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s: unknown select %q", Name, c.Select)
}

func matchVersion(cands []Candidate) string {
	if len(cands) == 1 {
		if cands[0].Version != "" {
			return cands[0].Version
		}
		return fileset.FileNameFromURL(cands[0].URL)
	}
	same := cands[0].Version
	var parts []string
	for _, cd := range cands {
		if cd.Version != same {
			same = ""
		}
		parts = append(parts, cd.Key+"="+cd.Version+"="+cd.URL)
	}
	if same != "" {
		return same
	}
	return fileset.HashID(parts)
}

func probeVersion(ctx context.Context, env *core.Env, v *core.Version, from string) error {
	var newest time.Time
	var newestRaw string
	var etags []string
	for i := range v.Files {
		f := &v.Files[i]
		info, err := download.Probe(ctx, env.HTTP, f.URL)
		if err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		if f.Bytes < 0 {
			f.Bytes = info.Bytes
		}
		switch from {
		case "last_modified":
			t, err := http.ParseTime(info.LastModified)
			if err != nil {
				return fmt.Errorf("%s: %s has no Last-Modified header", Name, f.URL)
			}
			if t.After(newest) {
				newest, newestRaw = t, info.LastModified
			}
		case "etag":
			tag := download.CleanETag(info.ETag)
			if tag == "" {
				return fmt.Errorf("%s: %s has no ETag header", Name, f.URL)
			}
			etags = append(etags, f.Name+"="+tag)
		}
	}
	if from == "last_modified" {
		v.ID = download.VersionFromValidators("", newestRaw)
		t := newest.UTC()
		v.PublishedAt = &t
	} else {
		v.ID = fileset.HashID(etags)
	}
	return nil
}

func htmlCandidates(body []byte, c *Config) ([]Candidate, error) {
	re, err := regexp.Compile(c.LinkPattern)
	if err != nil {
		return nil, fmt.Errorf("%s: link_pattern: %w", Name, err)
	}
	base, err := url.Parse(c.IndexURL)
	if err != nil {
		return nil, err
	}
	vi := re.SubexpIndex("version")
	var out []Candidate
	seen := map[string]bool{}
	add := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || strings.HasPrefix(ref, "#") || strings.HasPrefix(ref, "javascript:") || strings.HasPrefix(ref, "mailto:") {
			return
		}
		u, err := base.Parse(ref)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return
		}
		u.Fragment = ""
		abs := u.String()
		if seen[abs] {
			return
		}
		m := re.FindStringSubmatch(abs)
		if m == nil {
			return
		}
		seen[abs] = true
		cd := Candidate{URL: abs, Key: fileset.FileNameFromURL(abs), Bytes: -1}
		if vi >= 0 {
			cd.Version = m[vi]
		}
		out = append(out, cd)
	}
	z := html.NewTokenizer(bytes.NewReader(body))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		name, hasAttr := z.TagName()
		if string(name) == "base" {
			for hasAttr {
				var k, val []byte
				k, val, hasAttr = z.TagAttr()
				if string(k) == "href" {
					if b, err := base.Parse(string(val)); err == nil {
						base = b
					}
				}
			}
			continue
		}
		for hasAttr {
			var k, val []byte
			k, val, hasAttr = z.TagAttr()
			if string(k) == "href" || string(k) == "src" {
				add(string(val))
			}
		}
	}
	if len(out) == 0 {
		// Pages that build their links in scripts: try every quoted string.
		for _, m := range quoted.FindAllSubmatch(body, -1) {
			ref := string(m[1]) + string(m[2])
			if !strings.ContainsAny(ref, " \t<>") {
				add(strings.ReplaceAll(ref, `\/`, "/"))
			}
		}
	}
	return out, nil
}

var quoted = regexp.MustCompile(`"([^"\n]{1,1000})"|'([^'\n]{1,1000})'`)

func jsonCandidates(body []byte, c *Config) ([]Candidate, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: %s: index is not JSON: %v", core.ErrFormat, Name, err)
	}
	items, err := parsePath(c.ItemsPath)
	if err != nil {
		return nil, err
	}
	field := func(path string) (jsonPath, error) {
		if path == "" {
			return nil, nil
		}
		return parseField(path)
	}
	urlP, err := field(c.URLField)
	if err != nil {
		return nil, err
	}
	verP, err := field(c.VersionField)
	if err != nil {
		return nil, err
	}
	sizeP, err := field(c.SizeField)
	if err != nil {
		return nil, err
	}
	keyP, err := field(c.KeyField)
	if err != nil {
		return nil, err
	}
	type filt struct {
		path jsonPath
		want string
	}
	var filters []filt
	for k, want := range c.Filter {
		p, err := parseField(k)
		if err != nil {
			return nil, err
		}
		w, _ := scalarString(want)
		filters = append(filters, filt{p, w})
	}
	base, _ := url.Parse(c.IndexURL)
	first := func(p jsonPath, n any) (any, bool) {
		if p == nil {
			return nil, false
		}
		vals := p.eval(n)
		if len(vals) == 0 {
			return nil, false
		}
		return vals[0], true
	}
	var out []Candidate
	for _, n := range items.eval(doc) {
		ok := true
		for _, f := range filters {
			v, found := first(f.path, n)
			s, _ := scalarString(v)
			if !found || s != f.want {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		uv, _ := first(urlP, n)
		us, _ := uv.(string)
		if us == "" {
			continue
		}
		if base != nil {
			if u, err := base.Parse(us); err == nil {
				us = u.String()
			}
		}
		cd := Candidate{URL: us, Bytes: -1}
		if v, ok := first(verP, n); ok {
			cd.Version, _ = scalarString(v)
		}
		if v, ok := first(sizeP, n); ok {
			if f, ok := number(v); ok && f >= 0 {
				cd.Bytes = int64(f)
			}
		}
		if v, ok := first(keyP, n); ok {
			cd.Key, _ = scalarString(v)
		}
		if cd.Key == "" {
			cd.Key = fileset.FileNameFromURL(us)
		}
		out = append(out, cd)
	}
	return out, nil
}

func (Adapter) Fetch(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	c, err := decode(req)
	if err != nil {
		return err
	}
	return fileset.Fetch(ctx, env, v, staging, c.Unpack, p)
}

func (Adapter) Verify(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string) error {
	c, err := decode(req)
	if err != nil {
		return err
	}
	return fileset.Verify(ctx, env, v, staging, c.Unpack)
}

func (Adapter) Build(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	c, err := decode(req)
	if err != nil {
		return err
	}
	return fileset.Build(ctx, env, v, staging, c.Unpack, p)
}

// FieldResolver is the index-field resolver: sizes from size_field, asking the server for any the index lacks.
type FieldResolver struct {
	// Check finds the version when Resolve is given none (default: the http-index adapter's Check).
	Check fileset.CheckFunc
}

func (FieldResolver) Name() string { return "index-field" }

func (r FieldResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	check := r.Check
	if check == nil {
		check = Adapter{}.Check
	}
	v, err := fileset.Resolve(ctx, env, req, v, check)
	if err != nil {
		return nil, err
	}
	return fileset.SizeOf(ctx, env, v, false)
}
