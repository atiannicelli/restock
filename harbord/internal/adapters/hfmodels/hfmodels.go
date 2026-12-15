// Package hfmodels implements the hf-models adapter and the hf-tree size resolver: model repositories on Hugging
// Face at one revision, saved as <dir>/<revision>/<path in the repository>. That is the layout Immich's machine
// learning reads its model cache in, so a stowed copy works with no internet.
package hfmodels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
)

// Name is the adapter name in the manifest.
const Name = "hf-models"

// DefaultEndpoint is Hugging Face.
const DefaultEndpoint = "https://huggingface.co"

// Config is $defs/config-hf-models.
type Config struct {
	Endpoint        string   `json:"endpoint,omitempty"`
	Revision        string   `json:"revision"`
	Models          []Model  `json:"models"`
	ExcludeSuffixes []string `json:"exclude_suffixes,omitempty"`
}

// Model is one repository and the folder it is saved under.
type Model struct {
	Repo string `json:"repo"`
	Dir  string `json:"dir"`
}

var (
	repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	revRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	shaRe  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func decode(req core.Request) (*Config, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, err
	}
	if c.Endpoint == "" {
		c.Endpoint = DefaultEndpoint
	}
	c.Endpoint = strings.TrimRight(c.Endpoint, "/")
	if !revRe.MatchString(c.Revision) || len(c.Models) == 0 {
		return nil, fmt.Errorf("%s: config needs a revision and models", Name)
	}
	for _, m := range c.Models {
		if !repoRe.MatchString(m.Repo) || m.Dir == "" {
			return nil, fmt.Errorf("%s: bad model %+v", Name, m)
		}
		if _, err := fileset.SafeJoin("/x", m.Dir); err != nil {
			return nil, fmt.Errorf("%s: bad dir %q", Name, m.Dir)
		}
	}
	return &c, nil
}

type treeEntry struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  *struct {
		OID  string `json:"oid"`
		Size int64  `json:"size"`
	} `json:"lfs"`
}

var nextRe = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

func (c *Config) excluded(p string) bool {
	for _, s := range c.ExcludeSuffixes {
		if strings.HasSuffix(p, s) {
			return true
		}
	}
	return false
}

// Adapter is the hf-models adapter.
type Adapter struct{}

func (Adapter) Name() string { return Name }

// Check resolves the revision of each repository to a commit and lists its files at that commit. Large files carry
// their sha256 (Hugging Face's LFS object id); small ones are checked by size and format only. The version is the
// revision plus a hash of the commits, so it changes when any repository's revision moves.
func (Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	var files []core.RemoteFile
	commits := map[string]string{}
	h := sha256.New()
	for _, m := range c.Models {
		body, _, err := download.Get(ctx, env.HTTP, fmt.Sprintf("%s/api/models/%s/revision/%s", c.Endpoint, m.Repo, url.PathEscape(c.Revision)), nil, 8<<20)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", Name, m.Repo, err)
		}
		var rev struct {
			SHA string `json:"sha"`
		}
		if err := json.Unmarshal(body, &rev); err != nil || !shaRe.MatchString(rev.SHA) {
			return nil, fmt.Errorf("%s: %w: %s revision %s has no commit", Name, core.ErrFormat, m.Repo, c.Revision)
		}
		commits[m.Repo] = rev.SHA
		fmt.Fprintf(h, "%s@%s\n", m.Repo, rev.SHA)
		next := fmt.Sprintf("%s/api/models/%s/tree/%s?recursive=true", c.Endpoint, m.Repo, rev.SHA)
		var n int
		for next != "" {
			body, hdr, err := download.Get(ctx, env.HTTP, next, nil, 32<<20)
			if err != nil {
				return nil, fmt.Errorf("%s: %s: %w", Name, m.Repo, err)
			}
			var tree []treeEntry
			if err := json.Unmarshal(body, &tree); err != nil {
				return nil, fmt.Errorf("%s: %w: %s tree: %v", Name, core.ErrFormat, m.Repo, err)
			}
			for _, e := range tree {
				if e.Type != "file" || c.excluded(e.Path) || path.IsAbs(e.Path) {
					continue
				}
				f := core.RemoteFile{
					Name:  m.Dir + "/" + c.Revision + "/" + e.Path,
					URL:   fmt.Sprintf("%s/%s/resolve/%s/%s", c.Endpoint, m.Repo, rev.SHA, escapePath(e.Path)),
					Bytes: e.Size,
				}
				if e.LFS != nil {
					f.Bytes = e.LFS.Size
					if len(e.LFS.OID) == 64 {
						f.Checksum = &core.Checksum{Algorithm: "sha256", Value: strings.ToLower(e.LFS.OID)}
					}
				}
				if _, err := fileset.SafeJoin("/x", f.Name); err != nil {
					return nil, fmt.Errorf("%s: %w: %s has an unsafe path %q", Name, core.ErrFormat, m.Repo, e.Path)
				}
				files = append(files, f)
				n++
			}
			next = ""
			if hdr != nil {
				if mm := nextRe.FindStringSubmatch(hdr.Get("Link")); mm != nil {
					next = mm[1]
				}
			}
		}
		if n == 0 {
			return nil, fmt.Errorf("%s: %w: %s has no files at %s", Name, core.ErrNotFound, m.Repo, c.Revision)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	sum := hex.EncodeToString(h.Sum(nil))
	return &core.Version{
		ID: c.Revision + "-" + sum[:12], Files: files, ContentHash: "sha256:" + sum,
		Meta: map[string]any{"revision": c.Revision, "commits": commits},
	}, nil
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func (Adapter) Fetch(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	if _, err := decode(req); err != nil {
		return err
	}
	return fileset.Fetch(ctx, env, v, staging, "none", p)
}

func (Adapter) Verify(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string) error {
	if _, err := decode(req); err != nil {
		return err
	}
	return fileset.Verify(ctx, env, v, staging, "none")
}

func (Adapter) Build(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	return fileset.Build(ctx, env, v, staging, "none", p)
}

// TreeResolver is the hf-tree resolver: the file sizes the Hugging Face API lists. It is exact.
type TreeResolver struct{}

func (TreeResolver) Name() string { return "hf-tree" }

func (TreeResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	v, err := fileset.Resolve(ctx, env, req, v, Adapter{}.Check)
	if err != nil {
		return nil, err
	}
	return fileset.SizeOf(ctx, env, v, false)
}
