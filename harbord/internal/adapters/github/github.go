// Package github implements the github-release adapter and the github-asset size resolver.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
)

// Name is the adapter name in the manifest.
const Name = "github-release"

// DefaultAPI is the GitHub REST API root.
const DefaultAPI = "https://api.github.com"

const (
	perPage  = 30
	maxPages = 3
)

// Config is $defs/config-github-release.
type Config struct {
	Repo               string                  `json:"repo"`
	Assets             []string                `json:"assets"`
	IncludePrereleases bool                    `json:"include_prereleases,omitempty"`
	TagPattern         string                  `json:"tag_pattern,omitempty"`
	Checksum           *fileset.ChecksumConfig `json:"checksum,omitempty"`
	Unpack             string                  `json:"unpack,omitempty"`
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func decode(req core.Request) (*Config, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, err
	}
	if !repoRe.MatchString(c.Repo) {
		return nil, fmt.Errorf("%s: bad repo %q", Name, c.Repo)
	}
	if len(c.Assets) == 0 {
		return nil, fmt.Errorf("%s: config needs assets", Name)
	}
	return &c, nil
}

// Release is the part of a GitHub release the adapter reads.
type Release struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	Assets      []Asset   `json:"assets"`
}

// Asset is a release asset.
type Asset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"`
	State              string `json:"state"`
}

// Adapter is the github-release adapter.
type Adapter struct {
	// API is the REST API root (DefaultAPI when empty).
	API string
}

func (Adapter) Name() string { return Name }

func (a Adapter) api() string {
	if a.API != "" {
		return strings.TrimRight(a.API, "/")
	}
	return DefaultAPI
}

// Releases lists a repository's releases, newest first (up to 90).
func (a Adapter) Releases(ctx context.Context, env *core.Env, repo string) ([]Release, error) {
	h := http.Header{}
	h.Set("Accept", "application/vnd.github+json")
	h.Set("X-GitHub-Api-Version", "2022-11-28")
	var all []Release
	for page := 1; page <= maxPages; page++ {
		u := fmt.Sprintf("%s/repos/%s/releases?per_page=%d&page=%d", a.api(), repo, perPage, page)
		body, _, err := download.Get(ctx, env.HTTP, u, h, 16<<20)
		if err != nil {
			var se *download.StatusError
			if errors.As(err, &se) && se.RateLimited {
				return nil, fmt.Errorf("%s: %s: GitHub API rate limit exceeded, retry in %s: %w", Name, repo,
					se.RetryAfter.Round(time.Second), err)
			}
			return nil, fmt.Errorf("%s: %s: %w", Name, repo, err)
		}
		var rs []Release
		if err := json.Unmarshal(body, &rs); err != nil {
			return nil, fmt.Errorf("%s: %s: bad releases JSON: %v", Name, repo, err)
		}
		all = append(all, rs...)
		if len(rs) < perPage {
			break
		}
	}
	return all, nil
}

// Check finds the newest release (skipping drafts, prereleases unless enabled, and tags that don't match) that has
// an asset for every pattern.
func (a Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	pats := make([]*regexp.Regexp, len(c.Assets))
	for i, s := range c.Assets {
		if pats[i], err = regexp.Compile(s); err != nil {
			return nil, fmt.Errorf("%s: asset pattern %q: %w", Name, s, err)
		}
	}
	var tagRe *regexp.Regexp
	if c.TagPattern != "" {
		if tagRe, err = regexp.Compile(c.TagPattern); err != nil {
			return nil, fmt.Errorf("%s: tag_pattern: %w", Name, err)
		}
	}
	releases, err := a.Releases(ctx, env, c.Repo)
	if err != nil {
		return nil, err
	}
	for _, r := range releases {
		if r.Draft || (r.Prerelease && !c.IncludePrereleases) || (tagRe != nil && !tagRe.MatchString(r.TagName)) {
			continue
		}
		files, ok := pick(r, pats)
		if !ok {
			if env.Log != nil {
				env.Log.Debug("github release lacks a wanted asset", "repo", c.Repo, "tag", r.TagName)
			}
			continue
		}
		v := &core.Version{ID: r.TagName, Files: files, Meta: map[string]any{"repo": c.Repo, "tag": r.TagName}}
		if !r.PublishedAt.IsZero() {
			t := r.PublishedAt.UTC()
			v.PublishedAt = &t
		}
		if err := fileset.ApplyChecksums(ctx, env, v.Files, c.Checksum, nil); err != nil {
			return nil, err
		}
		return v, nil
	}
	return nil, fmt.Errorf("%s: %w: no release of %s has assets matching %v", Name, fileset.ErrNoFiles, c.Repo, c.Assets)
}

func pick(r Release, pats []*regexp.Regexp) ([]core.RemoteFile, bool) {
	var files []core.RemoteFile
	for _, p := range pats {
		found := false
		for _, as := range r.Assets {
			if (as.State != "" && as.State != "uploaded") || !p.MatchString(as.Name) {
				continue
			}
			found = true
			dup := false
			for _, f := range files {
				dup = dup || f.Name == as.Name
			}
			if dup {
				continue
			}
			f := core.RemoteFile{Name: as.Name, URL: as.BrowserDownloadURL, Bytes: as.Size}
			if f.Bytes <= 0 {
				f.Bytes = -1
			}
			if alg, hexv, ok := strings.Cut(as.Digest, ":"); ok && hexv != "" {
				alg = download.NormalizeAlgorithm(alg)
				if len(hexv) == fileset.HexLen(alg) {
					f.Checksum = &core.Checksum{Algorithm: alg, Value: strings.ToLower(hexv)}
				}
			}
			if u, err := url.Parse(f.URL); err != nil || u.Scheme == "" {
				return nil, false
			}
			files = append(files, f)
		}
		if !found {
			return nil, false
		}
	}
	return files, len(files) > 0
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

// AssetResolver is the github-asset resolver: the sum of the release assets' sizes.
type AssetResolver struct {
	// Check finds the version when Resolve is given none (default: the github-release adapter's Check).
	Check fileset.CheckFunc
}

func (AssetResolver) Name() string { return "github-asset" }

func (r AssetResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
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
