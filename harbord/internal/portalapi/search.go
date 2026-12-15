package portalapi

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Query is one unified-search request, as each group sees it.
type Query struct {
	Q        string
	Lat, Lon *float64
	// Lang is the BCP 47 tag from the request, or "".
	Lang  string
	Limit int
}

// Group is one group's answer. Results must be a slice of the group's result schema (LibraryHit, PlaceSummary,
// Address, Division or DocumentHit).
type Group struct {
	Available bool
	// Reason is an UnavailableReason when Available is false.
	Reason  string
	Total   int
	Lang    string
	Results any
}

// Searcher runs one group of the unified search.
type Searcher func(ctx context.Context, q Query) (Group, error)

// SearchGroups are the unified-search groups in their default order.
var SearchGroups = []string{"library", "places", "addresses", "divisions", "documents"}

// SearchTimeout bounds each group of a unified search.
var SearchTimeout = 5 * time.Second

var langPattern = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

func (s *Server) search(w http.ResponseWriter, r *http.Request) error {
	qs := r.URL.Query()
	q := strings.TrimSpace(qs.Get("q"))
	var errs []problem.FieldError
	if q == "" || len([]rune(q)) > 200 {
		errs = append(errs, problem.FieldError{Pointer: "/q", Message: "q must be 1 to 200 characters"})
	}
	groups := SearchGroups
	if g := qs.Get("groups"); g != "" {
		groups = nil
		seen := map[string]bool{}
		for _, id := range strings.Split(g, ",") {
			id = strings.TrimSpace(id)
			if !contains(SearchGroups, id) {
				errs = append(errs, problem.FieldError{Pointer: "/groups", Message: "unknown group " + id})
				continue
			}
			if !seen[id] {
				seen[id] = true
				groups = append(groups, id)
			}
		}
	}
	lang := qs.Get("lang")
	if lang != "" && !langPattern.MatchString(lang) {
		errs = append(errs, problem.FieldError{Pointer: "/lang", Message: "lang must be a BCP 47 tag"})
	}
	limit, err := api.IntParam(r, "limit", 5, 1, 20)
	if err != nil {
		return err
	}
	lat, hasLat, err := api.FloatParam(r, "lat", -90, 90)
	if err != nil {
		return err
	}
	lon, hasLon, err := api.FloatParam(r, "lon", -180, 180)
	if err != nil {
		return err
	}
	if hasLat != hasLon {
		errs = append(errs, problem.FieldError{Pointer: "/lat", Message: "lat and lon go together"})
	}
	if len(errs) > 0 {
		return problem.InvalidParams("invalid search parameters", errs...)
	}
	query := Query{Q: q, Lang: lang, Limit: limit}
	if hasLat && hasLon {
		query.Lat, query.Lon = &lat, &lon
	}

	results := make([]map[string]any, len(groups))
	var wg sync.WaitGroup
	for i, id := range groups {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = s.runGroup(r.Context(), id, query)
		}()
	}
	wg.Wait()
	return jsonOK(w, r, map[string]any{"q": q, "groups": results})
}

func (s *Server) runGroup(ctx context.Context, id string, q Query) map[string]any {
	out := map[string]any{"group": id, "available": false, "reason": "not_stocked", "total": 0, "more_url": nil,
		"results": []any{}}
	fn := s.d.Searchers[id]
	if fn == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, SearchTimeout)
	defer cancel()
	g, err := fn(ctx, q)
	if err != nil {
		s.d.Log.Warn("unified search group failed", "component", "search", "group", id, "err", err)
		out["reason"] = "service_down"
		var pe *problem.Error
		if pe = problem.From(err); pe.Code == "section_unavailable" {
			if r, ok := pe.Extra["reason"].(string); ok {
				out["reason"] = r
			}
		}
		return out
	}
	if !g.Available {
		if g.Reason != "" {
			out["reason"] = g.Reason
		}
		return out
	}
	out["available"] = true
	out["reason"] = nil
	out["total"] = g.Total
	if g.Results != nil {
		out["results"] = g.Results
	}
	if id == "library" && g.Lang != "" {
		out["lang"] = g.Lang
	}
	out["more_url"] = moreURL(id, q)
	return out
}

// moreURL is the portal hash route that shows every result of a group.
func moreURL(group string, q Query) any {
	v := url.Values{"q": {q.Q}}
	switch group {
	case "library":
		if q.Lang != "" {
			v.Set("lang", q.Lang)
		}
		return "/#/library?" + v.Encode()
	case "places", "addresses", "divisions":
		return "/#/maps?" + v.Encode()
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
