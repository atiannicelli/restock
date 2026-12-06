package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

// spa serves the embedded portal: hashed /assets/* files are cached for a year, index.html is revalidated, and
// unknown paths without a file extension get index.html so client-side routes load.
type spa struct {
	fsys  fs.FS
	mu    sync.Mutex
	files map[string]*staticFile
}

type staticFile struct {
	data  []byte
	etag  string
	ctype string
}

func newSPA(fsys fs.FS) *spa { return &spa{fsys: fsys, files: map[string]*staticFile{}} }

func (s *spa) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" || name == "index.html" {
		s.index(w, r)
		return
	}
	if hidden(name) {
		notFound(w, r)
		return
	}
	if f := s.load(name); f != nil {
		if strings.HasPrefix(name, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		serveStatic(w, r, name, f)
		return
	}
	if name == "assets" || strings.HasPrefix(name, "assets/") || path.Ext(name) != "" {
		notFound(w, r)
		return
	}
	s.index(w, r)
}

func (s *spa) index(w http.ResponseWriter, r *http.Request) {
	f := s.load("index.html")
	if f == nil {
		http.Error(w, "The portal isn't built into this restockd.", http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	serveStatic(w, r, "index.html", f)
}

func (s *spa) load(name string) *staticFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.files[name]; ok {
		return f
	}
	data, err := fs.ReadFile(s.fsys, name)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(data)
	ctype := mime.TypeByExtension(path.Ext(name))
	if ctype == "" {
		ctype = http.DetectContentType(data)
	}
	f := &staticFile{data: data, etag: `"` + hex.EncodeToString(sum[:12]) + `"`, ctype: ctype}
	s.files[name] = f
	return f
}

func serveStatic(w http.ResponseWriter, r *http.Request, name string, f *staticFile) {
	w.Header().Set("ETag", f.etag)
	w.Header().Set("Content-Type", f.ctype)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(f.data))
}

// hidden reports whether a slash-separated path has a segment that is empty, a dot file, "." or "..".
func hidden(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}
