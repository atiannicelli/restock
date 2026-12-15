package readiness

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

func (r *Runner) services(ctx context.Context) []Check {
	if r.c.Services == nil {
		return nil
	}
	var out []Check
	for _, s := range r.c.Services(ctx) {
		if s.Phase != "mvp" {
			continue
		}
		c := Check{ID: "services." + s.ID, Group: "services", Title: s.Title + " is running", Subject: &model.Subject{ServiceID: s.ID}}
		needed := s.Kind == "builtin" || s.Serving > 0
		switch {
		case !needed || s.State == "unavailable":
			c = c.with(Skipped, "Nothing stocked uses it.", "", "")
		case s.State == "running" && (s.LastProbeOK == nil || *s.LastProbeOK):
			c = c.with(Pass, "", "", "")
		case s.State == "starting":
			c = c.with(Warn, "Still starting.", "Run the check again in a minute.", "")
		default:
			msg := "It is " + s.State + "."
			if s.State == "running" {
				msg = "It is running but doesn't answer its health check."
			}
			if s.LastError != nil && *s.LastError != "" {
				msg += " " + *s.LastError
			}
			c = c.with(Fail, msg, "Restart it from Services, and check its log.", "")
		}
		out = append(out, c)
	}
	return out
}

func serving(e model.StockEntry) bool {
	switch e.State {
	case model.StockReady, model.StockUpdating, model.StockOffline:
		return true
	}
	return false
}

func (r *Runner) content(ctx context.Context) []Check {
	if r.c.Stock == nil {
		return nil
	}
	entries, err := r.c.Stock(ctx)
	if err != nil {
		return []Check{{ID: "content.stock", Group: "content", Title: "Stock list", Result: Fail, Message: ptr(err.Error())}}
	}
	var out []Check
	for _, e := range entries {
		if !serving(e) {
			continue
		}
		c := Check{ID: "content." + e.ID + ".files", Group: "content", Title: entryTitle(e) + " is on disk",
			Subject: &model.Subject{StockID: e.ID, ItemID: e.ItemID, VolumeID: e.VolumeID}}
		out = append(out, r.files(e, c))
	}
	return out
}

func (r *Runner) files(e model.StockEntry, c Check) Check {
	if e.State == model.StockOffline {
		return c.with(Fail, "Its drive isn't mounted.", "Connect the drive that holds it.", "")
	}
	if e.Internal.Path == "" || len(e.Internal.Files) == 0 {
		return c.with(Skipped, "No files are recorded for it.", "", "")
	}
	root, ok := "", false
	if r.c.VolumeRoot != nil {
		root, ok = r.c.VolumeRoot(e.VolumeID)
	}
	if !ok {
		return c.with(Fail, "Its drive isn't mounted.", "Connect the drive that holds it.", "")
	}
	dir := filepath.Join(root, filepath.FromSlash(e.Internal.Path))
	var total int64
	var missing []string
	for _, f := range e.Internal.Files {
		fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil || !fi.Mode().IsRegular() {
			missing = append(missing, f)
			continue
		}
		total += fi.Size()
	}
	if len(missing) > 0 {
		return c.with(Fail, fmt.Sprintf("%d of %d files are missing, for example %s.", len(missing), len(e.Internal.Files), missing[0]),
			"Verify it from the stock list; a failed verify restocks it.", "")
	}
	if e.Bytes != nil && total < *e.Bytes*99/100 {
		return c.with(Fail, fmt.Sprintf("Its files hold %d bytes, less than the %d recorded.", total, *e.Bytes),
			"Verify it from the stock list; a failed verify restocks it.", "")
	}
	return c.with(Pass, "", "", "")
}

func entryTitle(e model.StockEntry) string {
	if e.Label != nil && *e.Label != "" {
		return *e.Label
	}
	return e.Title
}

func (r *Runner) get(ctx context.Context, p string) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(r.c.Gateway(), "/")+p, nil)
	if err != nil {
		return nil, nil, err
	}
	resp, err := r.c.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp, b, err
}

func (r *Runner) endpoints(ctx context.Context) []Check {
	if r.c.Gateway == nil {
		return nil
	}
	var out []Check
	csp := Check{ID: "portal.csp", Group: "portal", Title: "The portal blocks remote content"}
	resp, _, err := r.get(ctx, "/")
	switch {
	case err != nil:
		csp = csp.with(Fail, "The gateway didn't answer: "+err.Error(), "Restart Snug Harbor.", "")
	case resp.Header.Get("Content-Security-Policy") == "":
		csp = csp.with(Fail, "The portal is served without a Content-Security-Policy.", "", "")
	case remoteCSP(resp.Header.Get("Content-Security-Policy")):
		csp = csp.with(Fail, "The Content-Security-Policy allows remote hosts: "+resp.Header.Get("Content-Security-Policy"), "", "")
	default:
		csp = csp.with(Pass, "", "", "")
	}
	out = append(out, csp)
	if r.c.Endpoints == nil {
		return out
	}
	for _, ep := range r.c.Endpoints(ctx) {
		c := Check{ID: ep.ID, Group: ep.Group, Title: ep.Title, Subject: ep.Subject}
		resp, _, err := r.get(ctx, ep.Path)
		switch {
		case err != nil:
			c = c.with(Fail, ep.Path+": "+err.Error(), "", "")
		case resp.StatusCode/100 != 2:
			c = c.with(Fail, fmt.Sprintf("%s answered %d.", ep.Path, resp.StatusCode), "Check the service's log.", "")
		default:
			c = c.with(Pass, "", "", "")
		}
		out = append(out, c)
	}
	return out
}

func remoteCSP(policy string) bool {
	for _, d := range strings.Split(policy, ";") {
		f := strings.Fields(d)
		for _, v := range f[min(1, len(f)):] {
			v = strings.ToLower(v)
			switch {
			case strings.Contains(v, "127.0.0.1"), strings.Contains(v, "localhost"):
			case strings.Contains(v, "*"), strings.Contains(v, "//"),
				v == "http:", v == "https:", v == "ws:", v == "wss:":
				return true
			}
		}
	}
	return false
}

var remoteLoads = map[string]*regexp.Regexp{
	".html": regexp.MustCompile(`(?is)<(?:script|img|iframe|link|source|video|audio|embed|object)\b[^>]*?\b(?:src|href|data)\s*=\s*["']?((?:https?:)?//[^"'\s>]+)`),
	".css":  regexp.MustCompile(`(?i)(?:url\(\s*["']?|@import\s+["'])((?:https?:)?//[^"')\s]+)`),
	".js":   regexp.MustCompile(`(?:\bimport\s*\(\s*|\bfrom\s*|\bfetch\(\s*|importScripts\(\s*)["'\x60]((?:https?:)?//[^"'\x60\s]+)`),
}

func (r *Runner) portalAssets() []Check {
	c := Check{ID: "portal.no_remote", Group: "portal", Title: "The portal loads nothing from the internet"}
	if r.c.Portal == nil {
		return []Check{c.with(Skipped, "The portal isn't embedded.", "", "")}
	}
	var found []string
	err := fs.WalkDir(r.c.Portal, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		re := remoteLoads[strings.ToLower(path.Ext(p))]
		if re == nil {
			return nil
		}
		b, err := fs.ReadFile(r.c.Portal, p)
		if err != nil {
			return err
		}
		for _, m := range re.FindAllSubmatch(b, 3) {
			found = append(found, p+": "+string(m[1]))
		}
		return nil
	})
	switch {
	case err != nil:
		return []Check{c.with(Fail, "Couldn't read the portal: "+err.Error(), "", "")}
	case len(found) > 0:
		if len(found) > 5 {
			found = found[:5]
		}
		return []Check{c.with(Fail, "Remote references: "+strings.Join(found, "; "), "Rebuild the portal without remote assets.", "")}
	}
	return []Check{c.with(Pass, "", "", "")}
}
