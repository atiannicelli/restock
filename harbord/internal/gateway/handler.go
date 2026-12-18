package gateway

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"log/slog"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

const (
	// appCSP covers the portal and the API.
	appCSP = "default-src 'self'; img-src 'self' data: blob:; worker-src 'self' blob:; object-src 'none'; " +
		"base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
	// contentCSP covers other proxied and stowed content. Book pages under /library/content/ get no policy from the
	// gateway: the portal's reader frames them and kiwix-serve sets its own.
	contentCSP = "frame-ancestors 'none'"
	// sameOriginFrameCSP covers apps whose own pages frame each other (such as Kolibri's viewer sandbox).
	sameOriginFrameCSP = "frame-ancestors 'self'"
	// sandboxCSP covers stowed HTML, SVG and XML files, so they can't run scripts on the portal's origin.
	sandboxCSP = "sandbox; default-src 'none'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; " +
		"media-src 'self'; frame-ancestors 'none'"
)

func (g *Gateway) handler() http.Handler {
	mux := http.NewServeMux()
	if g.o.Portal != nil {
		mux.Handle("/api/v1/", g.o.Portal)
	} else {
		mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
			problem.Write(w, r, problem.New(http.StatusServiceUnavailable, "internal", "The portal API isn't running yet."))
		})
	}
	mux.HandleFunc("/api/", notFound)
	mux.Handle("/library/", g.kiwixProxy())
	mux.Handle("/maps/data/{store_id}/{file}", readOnly(http.HandlerFunc(g.mapData)))
	mux.Handle("/maps/assets/", readOnly(http.HandlerFunc(g.mapAssets)))
	mux.HandleFunc("/maps/", notFound)
	mux.Handle("/files/{store_id}/", readOnly(http.HandlerFunc(g.files)))
	mux.Handle("/files/{store_id}/source/", readOnly(http.HandlerFunc(g.sourceFiles)))
	mux.Handle("/files/{$}", readOnly(http.RedirectHandler("/#/files", http.StatusFound)))
	mux.Handle("/files", readOnly(http.RedirectHandler("/#/files", http.StatusFound)))
	for prefix, h := range g.o.Extra {
		mux.Handle(prefix, h)
	}
	for prefix, a := range g.o.Apps {
		mux.Handle(prefix, g.appProxy(a))
	}
	mux.Handle("/", readOnly(newSPA(g.o.SPA)))
	return g.rules(mux)
}

func notFound(w http.ResponseWriter, r *http.Request) {
	problem.Write(w, r, problem.NotFound("No such page."))
}

// readOnly answers 405 to anything but GET and HEAD.
func readOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			methodNotAllowed(w, r, "GET, HEAD, OPTIONS")
			return
		}
		h.ServeHTTP(w, r)
	})
}

func methodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	problem.Write(w, r, problem.New(http.StatusMethodNotAllowed, "method_not_allowed",
		r.Method+" isn't allowed here."))
}

// mapCORS matches the map styles, tiles, fonts and sprites, which other web apps on the network may load: Immich's
// map, on its own port, uses Snug Harbor's style. They are read-only and need no credentials.
func mapCORS(p string) bool {
	return strings.HasPrefix(p, "/maps/data/") || strings.HasPrefix(p, "/maps/assets/") ||
		strings.HasPrefix(p, "/api/v1/maps/styles/")
}

func contentPath(p string) bool {
	return strings.HasPrefix(p, "/library/") || strings.HasPrefix(p, "/files/") || strings.HasPrefix(p, "/maps/")
}

func (g *Gateway) contentPath(p string) bool {
	if contentPath(p) {
		return true
	}
	for prefix := range g.o.Extra {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	_, app := g.app(p)
	return app
}

// rules applies the gateway's request rules before routing: the LAN gate, the host check, the LAN method rule, the
// same-origin rule, OPTIONS, security headers, the client cookie, body limits and the access log. App paths (see
// App) skip the same-origin rule and the client cookie, pass OPTIONS through and have their own body limit.
func (g *Gateway) rules(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ip := RemoteIP(r)
		lan := isLAN(ip)
		if lan && !g.lanOn.Load() {
			// The listener already refuses LAN connections while sharing is off; this catches a request that was in
			// flight when sharing was turned off.
			panic(http.ErrAbortHandler)
		}
		if lan {
			g.sawClient(ip.String())
		}
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		defer func() { g.logRequest(r, rec, lan, start) }()
		w = rec
		app, isApp := g.app(r.URL.Path)

		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		switch {
		case strings.HasPrefix(r.URL.Path, "/library/content/"):
		case isApp && app.SameOriginFrame:
			h.Set("Content-Security-Policy", sameOriginFrameCSP)
			h.Set("X-Frame-Options", "SAMEORIGIN")
		case g.contentPath(r.URL.Path):
			h.Set("Content-Security-Policy", contentCSP)
			h.Set("X-Frame-Options", "DENY")
		default:
			h.Set("Content-Security-Policy", appCSP)
			h.Set("X-Frame-Options", "DENY")
		}
		cors := mapCORS(r.URL.Path)
		if cors {
			h.Set("Access-Control-Allow-Origin", "*")
			h.Set("Access-Control-Expose-Headers", "Content-Range, Content-Length, Accept-Ranges, ETag")
		}
		if !isApp && ClientID(r) == "" {
			http.SetCookie(w, clientCookie(newClientID()))
		}

		if !g.knownHost(r.Host) {
			problem.Write(w, r, problem.New(http.StatusMisdirectedRequest, "bad_request",
				"This server only answers to harbor.local, its IP addresses and local names."))
			return
		}
		if !g.policy.Allowed(r.Method, r.URL.Path, r.RemoteAddr) {
			methodNotAllowed(w, r, g.policy.allow(r.URL.Path, r.RemoteAddr))
			return
		}
		switch {
		case isApp, r.Method == http.MethodGet, r.Method == http.MethodHead:
		case r.Method == http.MethodOptions:
			w.Header().Set("Allow", g.policy.allow(r.URL.Path, r.RemoteAddr))
			if cors {
				h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Range, If-None-Match, If-Modified-Since")
				h.Set("Access-Control-Max-Age", "86400")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		default:
			if !SameOrigin(r) {
				problem.Write(w, r, problem.New(http.StatusForbidden, "cross_origin",
					"State-changing requests must come from the portal's own origin."))
				return
			}
		}
		if r.ContentLength != 0 && r.Body != nil && r.Body != http.NoBody {
			limit := g.o.MaxBodyBytes
			switch {
			case isApp && app.MaxBody > 0:
				limit = app.MaxBody
			case isUpload(r):
				limit = g.o.MaxUploadBytes
			}
			if r.ContentLength > limit {
				problem.Write(w, r, problem.New(http.StatusRequestEntityTooLarge, "file_too_large",
					"The request body is too large."))
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// isUpload matches POST /api/v1/ask/sessions/{session_id}/documents.
func isUpload(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/ask/sessions/")
	if !ok {
		return false
	}
	id, tail, ok := strings.Cut(rest, "/")
	return ok && id != "" && tail == "documents"
}

func (g *Gateway) logRequest(r *http.Request, rec *recorder, lan bool, start time.Time) {
	level := slog.LevelDebug
	switch {
	case rec.status >= 500:
		level = slog.LevelWarn
	case strings.HasPrefix(r.URL.Path, "/api/") || (r.Method != http.MethodGet && r.Method != http.MethodHead):
		level = slog.LevelInfo
	}
	// The path is logged without its query string, which can hold search terms.
	g.log.Log(r.Context(), level, "request", "method", r.Method, "path", r.URL.Path, "status", rec.status,
		"bytes", rec.bytes, "ms", time.Since(start).Milliseconds(), "remote", RemoteIP(r).String(), "lan", lan)
}

// recorder captures the status and size for the access log. It keeps Flush (server-sent events), Hijack and
// ReadFrom (sendfile) available.
type recorder struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func (r *recorder) WriteHeader(code int) {
	if !r.wroteHeader && code >= 200 {
		r.status, r.wroteHeader = code, true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.wroteHeader = true
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) ReadFrom(src io.Reader) (int64, error) {
	r.wroteHeader = true
	var n int64
	var err error
	if rf, ok := r.ResponseWriter.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(src)
	} else {
		n, err = io.Copy(r.ResponseWriter, src)
	}
	r.bytes += n
	return n, err
}

func (r *recorder) Flush() {
	r.wroteHeader = true
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(r.ResponseWriter).Hijack()
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
