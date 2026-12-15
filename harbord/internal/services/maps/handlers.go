package maps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Handlers serve the portal's /maps operations.
type Handlers struct {
	s      *Service
	prefix string
}

// NewHandlers returns the portal handlers for s.
func NewHandlers(s *Service) *Handlers { return &Handlers{s: s} }

var styleIDPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Mount registers GET /maps and GET /maps/styles/{style_id}.json under prefix (for example "/api/v1").
func (h *Handlers) Mount(mux *http.ServeMux, prefix string) {
	h.prefix = prefix
	handle := func(path string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc("GET "+prefix+path, func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r); err != nil {
				api.Error(w, r, err)
			}
		})
	}
	handle("/maps", h.info)
	// ServeMux wildcards are whole segments, so the .json suffix is checked here.
	handle("/maps/styles/{file}", h.style)
}

func (h *Handlers) info(w http.ResponseWriter, r *http.Request) error {
	api.OK(w, h.s.Info(r.Context(), h.prefix))
	return nil
}

func (h *Handlers) style(w http.ResponseWriter, r *http.Request) error {
	id, ok := strings.CutSuffix(r.PathValue("file"), ".json")
	if !ok || !styleIDPattern.MatchString(id) {
		return problem.NotFound("There is no such style")
	}
	st, known, err := h.s.Style(r.Context(), id, origin(r))
	if err != nil {
		return err
	}
	if !known {
		return problem.NotFound("There is no style " + id)
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:12]) + `"`
	hdr := w.Header()
	hdr.Set("ETag", etag)
	hdr.Set("Cache-Control", "no-cache")
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	hdr.Set("Content-Type", "application/json")
	_, _ = w.Write(append(b, '\n'))
	return nil
}

// origin is the scheme and host the client reached the gateway at. The portal rewrites it to its own origin.
func origin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if host == "" || strings.ContainsAny(host, "/\\ \"") {
		host = "localhost"
	}
	return scheme + "://" + host
}
