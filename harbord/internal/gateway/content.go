package gateway

import (
	"fmt"
	"html"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
)

var themeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// contentTypes are the types the gateway sets itself; mime.TypeByExtension covers the rest.
var contentTypes = map[string]string{
	".pmtiles": "application/vnd.pmtiles",
	".pbf":     "application/x-protobuf",
	".mvt":     "application/vnd.mapbox-vector-tile",
	".json":    "application/json",
	".geojson": "application/geo+json",
}

func contentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t, ok := contentTypes[ext]; ok {
		return t
	}
	return mime.TypeByExtension(ext)
}

func fileETag(fi fs.FileInfo) string {
	return `"` + strconv.FormatInt(fi.Size(), 16) + "-" + strconv.FormatInt(fi.ModTime().UnixNano(), 16) + `"`
}

// serveFile serves an open file with Range, If-Range, ETag and Last-Modified support.
func serveFile(w http.ResponseWriter, r *http.Request, f *os.File, fi fs.FileInfo, cacheControl string) {
	h := w.Header()
	if ct := contentType(fi.Name()); ct != "" {
		h.Set("Content-Type", ct)
	}
	h.Set("ETag", fileETag(fi))
	h.Set("Cache-Control", cacheControl)
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}

// mapData serves /maps/data/{store_id}/{theme}.pmtiles.
func (g *Gateway) mapData(w http.ResponseWriter, r *http.Request) {
	storeID := r.PathValue("store_id")
	theme, ok := strings.CutSuffix(r.PathValue("file"), ".pmtiles")
	if !ok || !ids.Valid(ids.Stores, storeID) || !themeRe.MatchString(theme) || g.o.MapFile == nil {
		notFound(w, r)
		return
	}
	p, ok := g.o.MapFile(storeID, theme)
	if !ok {
		notFound(w, r)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		g.log.Warn("gateway: open map file", "path", p, "err", err)
		notFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		notFound(w, r)
		return
	}
	// Tiles are requested by byte range; revalidating keeps pmtiles.js from mixing ranges of two versions of a file
	// after a resupply.
	serveFile(w, r, f, fi, "no-cache")
}

// mapAssets serves fonts and sprites from MapAssetsDir.
func (g *Gateway) mapAssets(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/maps/assets/")
	if g.o.MapAssetsDir == nil || rel == "" || hidden(rel) {
		notFound(w, r)
		return
	}
	dir := g.o.MapAssetsDir()
	if dir == "" {
		notFound(w, r)
		return
	}
	f, err := os.OpenInRoot(dir, rel)
	if err != nil {
		notFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		notFound(w, r)
		return
	}
	serveFile(w, r, f, fi, "public, max-age=86400")
}

// files serves /files/{store_id}/... read-only: files, and HTML listings of directories without dot files. Paths
// can't leave the store entry's directory, through ".." or symbolic links.
func (g *Gateway) files(w http.ResponseWriter, r *http.Request) {
	storeID := r.PathValue("store_id")
	if !ids.Valid(ids.Stores, storeID) || g.o.FilesDir == nil {
		notFound(w, r)
		return
	}
	dir, ok := g.o.FilesDir(storeID)
	if !ok {
		notFound(w, r)
		return
	}
	serveTree(w, r, dir, strings.TrimPrefix(r.URL.Path, "/files/"+storeID+"/"))
}

// sourceFiles serves /files/{store_id}/source/..., the source code stowed with a copyleft item of any kind. Items
// without source code fall through to files.
func (g *Gateway) sourceFiles(w http.ResponseWriter, r *http.Request) {
	storeID := r.PathValue("store_id")
	if !ids.Valid(ids.Stores, storeID) || g.o.SourceDir == nil {
		g.files(w, r)
		return
	}
	dir, ok := g.o.SourceDir(storeID)
	if !ok {
		g.files(w, r)
		return
	}
	serveTree(w, r, dir, strings.TrimPrefix(r.URL.Path, "/files/"+storeID+"/source/"))
}

func serveTree(w http.ResponseWriter, r *http.Request, dir, rel string) {
	wantDir := rel == "" || strings.HasSuffix(rel, "/")
	name := strings.TrimSuffix(rel, "/")
	if name != "" && hidden(name) {
		notFound(w, r)
		return
	}
	if name == "" {
		name = "."
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		notFound(w, r)
		return
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		notFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		notFound(w, r)
		return
	}
	switch {
	case fi.IsDir() && !wantDir:
		u := *r.URL
		u.Path += "/"
		http.Redirect(w, r, u.RequestURI(), http.StatusMovedPermanently)
	case fi.IsDir():
		listDir(w, r, root, name, f)
	case wantDir || !fi.Mode().IsRegular():
		notFound(w, r)
	default:
		switch strings.ToLower(path.Ext(fi.Name())) {
		case ".html", ".htm", ".xhtml", ".svg", ".xml", ".xsl":
			w.Header().Set("Content-Security-Policy", sandboxCSP)
		}
		serveFile(w, r, f, fi, "no-cache")
	}
}

type listEntry struct {
	name string
	dir  bool
	size int64
}

func listDir(w http.ResponseWriter, r *http.Request, root *os.Root, name string, f *os.File) {
	des, err := f.ReadDir(-1)
	if err != nil {
		notFound(w, r)
		return
	}
	var entries []listEntry
	for _, de := range des {
		if strings.HasPrefix(de.Name(), ".") {
			continue
		}
		// Stat through the root, so links that point outside it are left out.
		fi, err := root.Stat(path.Join(name, de.Name()))
		if err != nil || (!fi.IsDir() && !fi.Mode().IsRegular()) {
			continue
		}
		entries = append(entries, listEntry{name: de.Name(), dir: fi.IsDir(), size: fi.Size()})
	}
	slices.SortFunc(entries, func(a, b listEntry) int {
		if a.dir != b.dir {
			if a.dir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	})
	title := html.EscapeString(r.URL.Path)
	var b strings.Builder
	fmt.Fprintf(&b, "<!doctype html>\n<html><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width\">"+
		"<title>%s</title><style>body{font:16px -apple-system,system-ui,sans-serif;margin:2em;max-width:50em}"+
		"li{margin:.3em 0}span{color:#666;margin-left:.5em}</style></head><body><h1>%s</h1><ul>\n", title, title)
	if name != "." {
		b.WriteString("<li><a href=\"../\">../</a></li>\n")
	}
	for _, e := range entries {
		href := url.PathEscape(e.name)
		label := html.EscapeString(e.name)
		if e.dir {
			fmt.Fprintf(&b, "<li><a href=\"%s/\">%s/</a></li>\n", href, label)
		} else {
			fmt.Fprintf(&b, "<li><a href=\"%s\">%s</a><span>%s</span></li>\n", href, label, humanSize(e.size))
		}
	}
	b.WriteString("</ul></body></html>\n")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Security-Policy", sandboxCSP)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(b.String()))
}

func humanSize(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}
