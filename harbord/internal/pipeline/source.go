package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/stowplan"
)

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// fetchSource downloads a copyleft item's source archive into the job's work directory when it is small enough to
// stow. A failure only costs the local copy, since the portal still links to the publisher, so it returns an error
// only when the job is cancelled.
func (p *Pipeline) fetchSource(h *handle, env *core.Env, it *manifest.Supply, v *core.Version) error {
	sc := it.SourceCode
	if !sc.Stowed() {
		return nil
	}
	u := sc.URLFor(v.ID)
	dest := filepath.Join(env.WorkDir, manifest.SourceDir, sourceFileName(it.ID, v.ID, u))
	if exists(dest) {
		return nil
	}
	if err := fetchCapped(h.ctx, env.HTTP, u, dest, sc.MaxBytes()); err != nil {
		if h.ctx.Err() != nil {
			return h.ctx.Err()
		}
		p.logf(h.doc.ID, "warn", "Couldn't stow the source code (%v); the portal links to it instead.", err)
		return nil
	}
	p.logf(h.doc.ID, "info", "Stowed the source code from %s.", u)
	return nil
}

// placeSource moves a stowed source archive from the work directory into the directory that will be sealed.
func placeSource(work, staging string) error {
	src := filepath.Join(work, manifest.SourceDir)
	if !exists(src) {
		return nil
	}
	dir := staging
	if fi, err := os.Stat(filepath.Join(staging, "out")); err == nil && fi.IsDir() {
		dir = filepath.Join(staging, "out")
	}
	return moveInto(src, filepath.Join(dir, manifest.SourceDir))
}

func sourceFileName(supplyID, version, rawURL string) string {
	ext := ""
	if u, err := url.Parse(rawURL); err == nil {
		p := strings.ToLower(u.Path)
		for _, e := range []string{".tar.gz", ".tar.xz", ".tar.bz2", ".tar.zst", ".tgz", ".zip"} {
			if strings.HasSuffix(p, e) {
				ext = e
				break
			}
		}
		if ext == "" {
			ext = unsafeName.ReplaceAllString(path.Ext(p), "")
		}
	}
	return unsafeName.ReplaceAllString(supplyID+"-"+version, "-") + "-source" + ext
}

// fetchCapped downloads rawURL to dest, giving up once it is larger than limit.
func fetchCapped(ctx context.Context, c *http.Client, rawURL, dest string, limit int64) error {
	if c == nil {
		return errors.New("no HTTP client")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned %s", rawURL, resp.Status)
	}
	tooBig := fmt.Errorf("the archive is larger than %s", stowplan.FormatBytes(limit))
	if resp.ContentLength > limit {
		return tooBig
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = tooBig
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}
