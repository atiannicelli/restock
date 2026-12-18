// Package portalapi serves the portal API's own operations (status, sections, unified search, files, sources and the
// Phase 2 placeholders) and is the mux the other packages mount their portal handlers on.
package portalapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/seaworthy"
)

// Prefix is where the gateway mounts the portal API.
const Prefix = "/api/v1"

// Lan is the sharing state the Home page shows.
type Lan struct {
	Sharing   bool
	EnabledBy *string
	EnabledAt *time.Time
	URLs      []string
}

// Connectivity is the internet state the Home page shows.
type Connectivity struct {
	State string
	Since time.Time
}

// Seaworthiness is the latest full or offline_drill seaworthiness run.
type Seaworthy struct {
	Result     *string
	Level      *string
	FinishedAt *time.Time
	// Issues are the checks that failed or warned, failures first and at most MaxIssues of them. IssueCount is how
	// many there are in all. They carry only the check's title and what it affects, never its message, which can
	// hold file paths and error text meant for the admin.
	Issues     []SeaworthyIssue
	IssueCount int
}

// MaxIssues is how many issues the portal's status lists.
const MaxIssues = 5

// SeaworthyIssue is one failing or warning check, as a visitor on the network sees it.
type SeaworthyIssue struct {
	Title  string `json:"title"`
	Result string `json:"result"`
	Impact string `json:"impact"`
}

// IssuesOf turns a run's problems into the portal's issues, at most MaxIssues of them. Only the title and the impact
// go out. A check's message and steps can name files and carry error text, and the portal is open to the whole
// network, so they stay in the Mac app.
func IssuesOf(problems []seaworthy.Check) []SeaworthyIssue {
	out := make([]SeaworthyIssue, 0, min(len(problems), MaxIssues))
	for _, c := range problems {
		if len(out) == MaxIssues {
			break
		}
		impact := ""
		if c.Impact != nil {
			impact = *c.Impact
		}
		out = append(out, SeaworthyIssue{Title: c.Title, Result: c.Result, Impact: impact})
	}
	return out
}

// SectionState reports whether a section can serve, overriding the stow-based default. It is only called when the
// section has stowed entries that are online.
type SectionState func(ctx context.Context, entries []model.StoreEntry) (available bool, reason string)

// Deps wires the portal API to the rest of the daemon. Every hook is optional.
type Deps struct {
	Config   *config.Config
	Log      *slog.Logger
	Manifest func() *manifest.Snapshot
	// Stow returns every store entry, including daemon-only fields.
	Stores func(ctx context.Context) ([]model.StoreEntry, error)
	// DockRoot returns the mounted root of a dock (the folder that holds SnugHarbor/).
	DockRoot     func(dockID string) (string, bool)
	Lan          func() Lan
	Connectivity func() Connectivity
	Seaworthy    func(ctx context.Context) Seaworthy
	// Sections overrides the availability of a section (library: kiwix-serve health, ask: model state).
	Sections map[string]SectionState
	// Searchers run one unified-search group each, keyed by SearchGroupId.
	Searchers map[string]Searcher
	Now       func() time.Time
}

// Server is the portal API.
type Server struct {
	d   Deps
	mux *http.ServeMux
}

// New returns a portal API server; other packages mount their handlers on Mux.
func New(d Deps) *Server {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Manifest == nil {
		d.Manifest = func() *manifest.Snapshot { return nil }
	}
	if d.Stores == nil {
		d.Stores = func(context.Context) ([]model.StoreEntry, error) { return nil, nil }
	}
	s := &Server{d: d, mux: http.NewServeMux()}
	s.routes()
	return s
}

// Mux is the router other packages mount their handlers on, with full /api/v1/... patterns.
func (s *Server) Mux() *http.ServeMux { return s.mux }

// Deps returns the server's dependencies so the daemon can set hooks after construction.
func (s *Server) Deps() *Deps { return &s.d }

// ServeHTTP serves requests under Prefix.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

// Handle registers fn for a "METHOD /path" pattern relative to Prefix.
func (s *Server) Handle(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
	method, path, _ := strings.Cut(pattern, " ")
	s.mux.HandleFunc(method+" "+Prefix+path, func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			api.Error(w, r, err)
		}
	})
}

func (s *Server) routes() {
	s.Handle("GET /status", s.status)
	s.Handle("GET /sections", s.sections)
	s.Handle("GET /search", s.search)
	s.Handle("GET /files", s.files)
	s.Handle("GET /sources", s.sources)
	for _, p := range []string{"/learn", "/apps", "/tools"} {
		s.Handle("GET "+p, func(http.ResponseWriter, *http.Request) error { return problem.NotImplemented() })
	}
	s.mux.HandleFunc(Prefix+"/", func(w http.ResponseWriter, r *http.Request) {
		api.Error(w, r, problem.NotFound("no such endpoint"))
	})
}

// SectionUnavailable is the 503 a section's endpoints return when it can't serve.
func SectionUnavailable(section, reason string) *problem.Error {
	return problem.New(http.StatusServiceUnavailable, "section_unavailable", section+" is unavailable: "+reason).
		With("section", section).With("reason", reason)
}

// serving reports whether an entry has a version to serve (or would, were its dock mounted).
func serving(e *model.StoreEntry) bool {
	switch e.State {
	case model.StoreReady, model.StoreUpdating, model.StoreOffline:
		return true
	}
	return false
}

func servingState(e *model.StoreEntry) string {
	switch e.State {
	case model.StoreUpdating:
		return "updating"
	case model.StoreOffline:
		return "offline"
	}
	return "ready"
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	entries, err := s.d.Stores(ctx)
	if err != nil {
		return err
	}
	now := s.d.Now().UTC().Truncate(time.Second)
	host, _ := os.Hostname()
	host = strings.TrimSuffix(host, ".local")

	lan := Lan{}
	if s.d.Lan != nil {
		lan = s.d.Lan()
	}
	urls := lan.URLs
	if len(urls) == 0 {
		urls = []string{s.loopbackURL()}
	}
	conn := Connectivity{State: "online", Since: now}
	if s.d.Connectivity != nil {
		conn = s.d.Connectivity()
	}
	rd := Seaworthy{}
	if s.d.Seaworthy != nil {
		rd = s.d.Seaworthy(ctx)
	}
	issues := rd.Issues
	if issues == nil {
		issues = []SeaworthyIssue{}
	}

	type storeSummary struct {
		Entries  int   `json:"entries"`
		Ready    int   `json:"ready"`
		Updating int   `json:"updating"`
		Offline  int   `json:"offline"`
		Fresh    int   `json:"fresh"`
		Due      int   `json:"due"`
		Overdue  int   `json:"overdue"`
		Bytes    int64 `json:"bytes"`
	}
	var st storeSummary
	var last, next *time.Time
	for i := range entries {
		e := &entries[i]
		if e.NextCheckAt != nil && !e.Schedule.Paused && e.Schedule.Kind != "manual" &&
			(next == nil || e.NextCheckAt.Before(*next)) {
			next = e.NextCheckAt
		}
		if !serving(e) {
			continue
		}
		st.Entries++
		switch servingState(e) {
		case "ready":
			st.Ready++
		case "updating":
			st.Updating++
		case "offline":
			st.Offline++
		}
		switch e.Freshness {
		case "fresh":
			st.Fresh++
		case "due":
			st.Due++
		case "overdue":
			st.Overdue++
		}
		if e.Bytes != nil {
			st.Bytes += *e.Bytes
		}
		if e.LastResuppliedAt != nil && (last == nil || e.LastResuppliedAt.After(*last)) {
			last = e.LastResuppliedAt
		}
	}
	var catVersion *string
	if snap := s.d.Manifest(); snap != nil && snap.Version() != "" {
		v := snap.Version()
		catVersion = &v
	}
	return jsonOK(w, r, map[string]any{
		"name":     "Snug Harbor",
		"hostname": host,
		"version":  config.Version,
		"time":     now,
		"timezone": localZone(),
		"urls":     urls,
		"connectivity": map[string]any{
			"state": conn.State,
			"since": conn.Since.UTC().Truncate(time.Second),
		},
		"sharing": map[string]any{
			"enabled":    lan.Sharing,
			"enabled_by": lan.EnabledBy,
			"enabled_at": utcPtr(lan.EnabledAt),
		},
		"seaworthy": map[string]any{
			"result":      rd.Result,
			"level":       rd.Level,
			"finished_at": utcPtr(rd.FinishedAt),
			"issues":      issues,
			"issue_count": rd.IssueCount,
		},
		"stores":           st,
		"last_resupply_at": utcPtr(last),
		"next_resupply_at": utcPtr(next),
		"manifest_version": catVersion,
	})
}

func (s *Server) loopbackURL() string {
	port := 80
	if s.d.Config != nil && s.d.Config.GatewayPort != 0 {
		port = s.d.Config.GatewayPort
	}
	if port == 80 {
		return "http://127.0.0.1/"
	}
	return "http://127.0.0.1:" + strconv.Itoa(port) + "/"
}

// localZone returns the Mac's IANA time zone name.
func localZone() string {
	if tz := os.Getenv("TZ"); tz != "" && !strings.HasPrefix(tz, ":") {
		return tz
	}
	if p, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(p, "zoneinfo/"); ok {
			return name
		}
	}
	if name := time.Local.String(); name != "Local" {
		return name
	}
	return "UTC"
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC().Truncate(time.Second)
	return &u
}

// jsonOK writes v with an ETag, answering 304 when the client already has it.
func jsonOK(w http.ResponseWriter, r *http.Request, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tag := etag(b)
	w.Header().Set("ETag", tag)
	if match := r.Header.Get("If-None-Match"); match != "" && etagMatch(match, tag) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(append(b, '\n'))
	return err
}
