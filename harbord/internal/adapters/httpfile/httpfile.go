// Package httpfile implements the http-file adapter (one file at a fixed URL) and the pinned, http-head and
// http-range size resolvers.
package httpfile

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Name is the adapter name in the manifest.
const Name = "http-file"

// Config is $defs/config-http-file.
type Config struct {
	URL      string                  `json:"url"`
	Filename string                  `json:"filename,omitempty"`
	Bytes    int64                   `json:"bytes,omitempty"`
	Version  string                  `json:"version,omitempty"`
	Checksum *fileset.ChecksumConfig `json:"checksum,omitempty"`
	Unpack   string                  `json:"unpack,omitempty"`
}

func decode(req core.Request) (*Config, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, err
	}
	if c.URL == "" {
		return nil, fmt.Errorf("%s: config needs url", Name)
	}
	return &c, nil
}

// Adapter is the http-file adapter.
type Adapter struct{}

func (Adapter) Name() string { return Name }

// Check returns the pinned version, or the file's ETag or Last-Modified.
func (Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	name := c.Filename
	if name == "" {
		name = fileset.FileNameFromURL(c.URL)
	}
	if name == "" {
		name = "download"
	}
	f := core.RemoteFile{Name: name, URL: c.URL, Bytes: -1}
	if c.Bytes > 0 {
		f.Bytes = c.Bytes
	}
	v := &core.Version{ID: c.Version, Meta: map[string]any{}}
	if c.Version == "" {
		info, err := download.Probe(ctx, env.HTTP, c.URL)
		if err != nil {
			return nil, err
		}
		v.ID = download.VersionFromValidators(info.ETag, info.LastModified)
		if info.ETag != "" {
			v.Meta["etag"] = info.ETag
		}
		if info.LastModified != "" {
			v.Meta["last_modified"] = info.LastModified
			if t, err := http.ParseTime(info.LastModified); err == nil {
				t = t.UTC()
				v.PublishedAt = &t
			}
		}
		if f.Bytes < 0 && info.Bytes >= 0 {
			f.Bytes = info.Bytes
		}
		if v.ID == "" {
			if info.Bytes < 0 {
				return nil, fmt.Errorf("%s: %s has no ETag, Last-Modified or size to version it by; pin a version", Name, c.URL)
			}
			v.ID = fmt.Sprintf("size-%d", info.Bytes)
			env.Log.Warn("http-file has no ETag or Last-Modified; versioning by size", "url", c.URL)
		}
	}
	v.Files = []core.RemoteFile{f}
	if err := fileset.ApplyChecksums(ctx, env, v.Files, c.Checksum, nil); err != nil {
		return nil, err
	}
	if len(v.Meta) == 0 {
		v.Meta = nil
	}
	return v, nil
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

// PinnedResolver is the pinned resolver: the config's bytes.
type PinnedResolver struct{}

func (PinnedResolver) Name() string { return "pinned" }

func (PinnedResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	var c Config
	if err := fileset.Decode(req, "pinned", &c); err != nil {
		return nil, err
	}
	if c.Bytes <= 0 {
		if v != nil {
			return fileset.SizeOf(ctx, env, v, false)
		}
		return nil, errors.New("pinned: config has no bytes")
	}
	name := c.Filename
	if name == "" {
		name = fileset.FileNameFromURL(c.URL)
	}
	sz := &core.Size{DownloadBytes: c.Bytes, Accuracy: "exact"}
	sz.Files = append(sz.Files, model.SizeFile{Name: name, Bytes: c.Bytes, URL: c.URL})
	return sz, nil
}

// HeadResolver is the http-head resolver (rangeOnly=false) or the http-range resolver (rangeOnly=true): the sum of
// the version's file sizes, asking the server for the ones the version doesn't know.
type HeadResolver struct {
	RangeOnly bool
	// Check finds the version when Resolve is given none (default: the http-file adapter's Check).
	Check fileset.CheckFunc
}

func (r HeadResolver) Name() string {
	if r.RangeOnly {
		return "http-range"
	}
	return "http-head"
}

func (r HeadResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	check := r.Check
	if check == nil {
		check = Adapter{}.Check
	}
	v, err := fileset.Resolve(ctx, env, req, v, check)
	if err != nil {
		return nil, err
	}
	return fileset.SizeOf(ctx, env, v, r.RangeOnly)
}
