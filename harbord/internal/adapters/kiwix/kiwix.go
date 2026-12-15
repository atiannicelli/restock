// Package kiwix implements the kiwix-opds adapter and the kiwix-length size resolver.
package kiwix

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Name is the adapter name in the manifest.
const Name = "kiwix-opds"

// DefaultManifest is the Kiwix OPDS v2 entries feed.
const DefaultManifest = "https://opds.library.kiwix.org/catalog/v2/entries"

const (
	acquisitionRel = "http://opds-spec.org/acquisition/open-access"
	zimType        = "application/x-zim"
	maxFeed        = 32 << 20
	maxMeta4       = 1 << 20
)

// Book is one entry of the config's books list.
type Book struct {
	Name    string `json:"name"`
	Flavour string `json:"flavour"`
}

// Config is $defs/config-kiwix-opds.
type Config struct {
	ManifestURL string `json:"manifest_url,omitempty"`
	Books       []Book `json:"books"`
}

func decode(req core.Request) (*Config, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, err
	}
	if len(c.Books) == 0 {
		return nil, fmt.Errorf("%s: config needs books", Name)
	}
	for _, b := range c.Books {
		if b.Name == "" || strings.ContainsAny(b.Name, "/?&# ") {
			return nil, fmt.Errorf("%s: bad book name %q", Name, b.Name)
		}
	}
	if c.ManifestURL == "" {
		c.ManifestURL = DefaultManifest
	}
	return &c, nil
}

// Entry is an OPDS manifest entry.
type Entry struct {
	ID      string  `xml:"id"`
	Title   string  `xml:"title"`
	Updated string  `xml:"updated"`
	Issued  string  `xml:"http://purl.org/dc/terms/ issued"`
	Name    string  `xml:"name"`
	Flavour string  `xml:"flavour"`
	Links   []Link  `xml:"link"`
	Author  *Person `xml:"author"`
}

// Person is an Atom person construct.
type Person struct {
	Name string `xml:"name"`
}

// Link is an Atom link.
type Link struct {
	Rel    string `xml:"rel,attr"`
	Type   string `xml:"type,attr"`
	Href   string `xml:"href,attr"`
	Length int64  `xml:"length,attr"`
}

type feed struct {
	XMLName xml.Name `xml:"http://www.w3.org/2005/Atom feed"`
	Entries []Entry  `xml:"entry"`
}

// Acquisition returns the entry's ZIM download link.
func (e *Entry) Acquisition() *Link {
	for i := range e.Links {
		l := &e.Links[i]
		if l.Rel == acquisitionRel && (l.Type == zimType || strings.HasSuffix(l.Href, ".zim") || strings.HasSuffix(l.Href, ".zim.meta4")) {
			return l
		}
	}
	return nil
}

// Date returns when the entry was published (dc:issued, else updated).
func (e *Entry) Date() time.Time {
	for _, s := range []string{e.Issued, e.Updated} {
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(s)); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// Entries returns the manifest entries for a book name.
func Entries(ctx context.Context, env *core.Env, manifestURL, name string) ([]Entry, *url.URL, error) {
	u, err := url.Parse(manifestURL)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: bad manifest_url: %w", Name, err)
	}
	q := u.Query()
	q.Set("name", name)
	q.Set("count", "-1")
	u.RawQuery = q.Encode()
	h := http.Header{}
	h.Set("Accept", "application/atom+xml")
	body, _, err := download.Get(ctx, env.HTTP, u.String(), h, maxFeed)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: manifest: %w", Name, err)
	}
	var f feed
	if err := xml.Unmarshal(body, &f); err != nil {
		return nil, nil, fmt.Errorf("%s: %w: manifest is not an OPDS feed: %v", Name, core.ErrFormat, err)
	}
	return f.Entries, u, nil
}

// Newest returns the newest entry for the book, or nil.
func Newest(entries []Entry, b Book) *Entry {
	var best *Entry
	for i := range entries {
		e := &entries[i]
		if strings.TrimSpace(e.Name) != b.Name || strings.TrimSpace(e.Flavour) != b.Flavour || e.Acquisition() == nil {
			continue
		}
		if best == nil {
			best = e
			continue
		}
		d, bd := e.Date(), best.Date()
		if d.After(bd) || (d.Equal(bd) && fileset.CompareVersions(path.Base(e.Acquisition().Href), path.Base(best.Acquisition().Href)) > 0) {
			best = e
		}
	}
	return best
}

// Adapter is the kiwix-opds adapter.
type Adapter struct{}

func (Adapter) Name() string { return Name }

// Check finds the newest ZIM for every book, with exact size, sha256 and mirrors from its Metalink.
func (Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	v := &core.Version{Meta: map[string]any{}}
	var stems []string
	books := make([]any, 0, len(c.Books))
	var newest time.Time
	for _, b := range c.Books {
		entries, base, err := Entries(ctx, env, c.ManifestURL, b.Name)
		if err != nil {
			return nil, err
		}
		e := Newest(entries, b)
		if e == nil {
			return nil, fmt.Errorf("%s: %w: no book %q with flavour %q in %s", Name, core.ErrNotFound, b.Name, b.Flavour, c.ManifestURL)
		}
		f, err := remoteFile(ctx, env, base, e)
		if err != nil {
			return nil, err
		}
		for _, o := range v.Files {
			if o.Name == f.Name {
				return nil, fmt.Errorf("%s: two books resolve to %s", Name, f.Name)
			}
		}
		v.Files = append(v.Files, f)
		stems = append(stems, strings.TrimSuffix(f.Name, ".zim"))
		if d := e.Date(); d.After(newest) {
			newest = d
		}
		books = append(books, map[string]any{
			"name": b.Name, "flavour": b.Flavour, "file": f.Name, "uuid": strings.TrimPrefix(e.ID, "urn:uuid:"),
			"date": e.Date().Format(time.RFC3339), "length": e.Acquisition().Length,
		})
	}
	v.ID = strings.Join(stems, "+")
	if len(stems) > 1 && len(v.ID) > 120 {
		v.ID = newest.Format("2006-01") + "-" + fileset.HashID(stems)
	}
	v.Meta["books"] = books
	if !newest.IsZero() {
		v.PublishedAt = &newest
	}
	return v, nil
}

// remoteFile turns an entry's acquisition link into a file, reading the Metalink when the link points at one.
func remoteFile(ctx context.Context, env *core.Env, base *url.URL, e *Entry) (core.RemoteFile, error) {
	l := e.Acquisition()
	ref, err := url.Parse(strings.TrimSpace(l.Href))
	if err != nil {
		return core.RemoteFile{}, fmt.Errorf("%s: bad acquisition link %q: %w", Name, l.Href, err)
	}
	href := base.ResolveReference(ref).String()
	plain := strings.TrimSuffix(href, ".meta4")
	f := core.RemoteFile{Name: fileset.FileNameFromURL(plain), URL: plain, Bytes: -1}
	if !strings.HasSuffix(f.Name, ".zim") {
		return f, fmt.Errorf("%s: %w: acquisition link %s is not a ZIM file", Name, core.ErrFormat, href)
	}
	meta4 := href
	if meta4 == plain {
		meta4 = plain + ".meta4"
	}
	body, _, err := download.Get(ctx, env.HTTP, meta4, nil, maxMeta4)
	var ml *fileset.Metalink
	if err == nil {
		ml, err = fileset.ParseMeta4(body)
	}
	if err != nil {
		if !errors.Is(err, core.ErrNotFound) && !errors.Is(err, core.ErrFormat) {
			return f, fmt.Errorf("%s: metalink: %w", Name, err)
		}
		env.Log.Warn("kiwix metalink unavailable, downloading without a checksum", "url", meta4, "err", err)
		return f, nil
	}
	mf := ml.Find(f.Name)
	if mf == nil {
		return f, fmt.Errorf("%s: %w: metalink %s does not describe %s", Name, core.ErrChecksum, meta4, f.Name)
	}
	mf.Apply(&f)
	return f, nil
}

func (Adapter) Fetch(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	return fileset.Fetch(ctx, env, v, staging, "", p)
}

func (Adapter) Verify(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string) error {
	return fileset.Verify(ctx, env, v, staging, "")
}

func (Adapter) Build(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	return fileset.Build(ctx, env, v, staging, "", p)
}

// LengthResolver is the kiwix-length resolver: the books' sizes from their Metalinks, else the OPDS link lengths.
type LengthResolver struct {
	// Check finds the version when Resolve is given none (default: the kiwix-opds adapter's Check).
	Check fileset.CheckFunc
}

func (LengthResolver) Name() string { return "kiwix-length" }

func (r LengthResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	check := r.Check
	if check == nil {
		check = Adapter{}.Check
	}
	v, err := fileset.Resolve(ctx, env, req, v, check)
	if err != nil {
		return nil, err
	}
	lengths := map[string]int64{}
	if books, ok := v.Meta["books"].([]any); ok {
		for _, b := range books {
			if m, ok := b.(map[string]any); ok {
				name, _ := m["file"].(string)
				if n := toInt(m["length"]); name != "" && n > 0 {
					lengths[name] = n
				}
			}
		}
	}
	size := &core.Size{Accuracy: "exact"}
	for _, f := range v.Files {
		b := f.Bytes
		if b < 0 {
			if b = lengths[f.Name]; b <= 0 {
				return nil, fmt.Errorf("%s: no size for %s", Name, f.Name)
			}
			// OPDS lengths are rounded up to whole KiB.
			size.Accuracy = "estimate"
		}
		size.DownloadBytes += b
		size.Files = append(size.Files, model.SizeFile{Name: f.Name, Bytes: b, URL: f.URL})
	}
	return size, nil
}

func toInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	}
	return 0
}
