package search_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
	"github.com/atiannicelli/snug-harbor/harbord/internal/search/builder"
	fx "github.com/atiannicelli/snug-harbor/harbord/internal/search/builder/buildertest"
)

type problemBody struct {
	Code    string `json:"code"`
	Status  int    `json:"status"`
	Section string `json:"section"`
	Reason  string `json:"reason"`
	Errors  []struct {
		Pointer string `json:"pointer"`
	} `json:"errors"`
}

func serve(t *testing.T, h *search.Handlers) func(path string) (int, []byte) {
	t.Helper()
	mux := http.NewServeMux()
	h.Mount(mux, "/api/v1")
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	contract := apitest.Portal(t)
	return func(path string) (int, []byte) {
		t.Helper()
		resp, err := http.Get(srv.URL + "/api/v1" + path)
		if err != nil {
			t.Fatal(err)
		}
		body := contract.Check(t, "/api/v1", resp)
		return resp.StatusCode, body
	}
}

func TestHandlers(t *testing.T) {
	get := serve(t, &search.Handlers{Index: open(t, fx.Region, nil)})
	near := "&lat=42.3537&lon=-71.0626"
	ok := map[string]func(body []byte) bool{
		"/places/search?q=hospital":                                    nil,
		"/places/search?q=Joe%27s+caf%C3%A9" + near:                    nil,
		"/places/search?q=zzzzqqq":                                     nil,
		"/places/search?category=pharmacy&bbox=-71.1,42.33,-71.0,42.4": nil,
		"/places/search?group=hospital&limit=1" + near: func(b []byte) bool {
			var r search.PlaceResults
			return json.Unmarshal(b, &r) == nil && r.NextOffset != nil && *r.NextOffset == 1 && r.Results[0].DistanceM != nil
		},
		"/places/nearest?group=hospital&radius_m=5000&limit=5" + near: func(b []byte) bool {
			var r search.NearestResults
			return json.Unmarshal(b, &r) == nil && r.InCoverage && len(r.Results) == 2 && r.Results[0].ID == fx.PlaceTufts
		},
		"/places/nearest?group=water" + near:                                     nil,
		"/places/nearest?group=hospital&lat=40.7&lon=-74":                        nil,
		"/places/categories":                                                     nil,
		"/places/" + fx.PlaceMGH:                                                 nil,
		"/places/" + fx.PlaceCVS:                                                 nil,
		"/places/" + fx.PlaceShell:                                               nil,
		"/addresses/search?q=1+beacon" + near:                                    nil,
		"/addresses/search?q=fruit&bbox=-71.1,42.33,-71.0,42.4&limit=1&offset=0": nil,
		"/reverse?lat=42.3580&lon=-71.0603": func(b []byte) bool {
			var r search.ReverseResult
			return json.Unmarshal(b, &r) == nil && r.Address != nil && r.Address.ID == fx.AddressBeacon1 && len(r.Divisions) == 4
		},
		"/reverse?lat=42.35&lon=-71.03&radius_m=50":          nil,
		"/reverse?lat=0&lon=0":                               nil,
		"/divisions/search?q=boston&subtype=locality" + near: nil,
		"/divisions/search?q=b&limit=1":                      nil,
	}
	for path, check := range ok {
		code, body := get(path)
		if code != http.StatusOK {
			t.Errorf("%s: %d %s", path, code, body)
		} else if check != nil && !check(body) {
			t.Errorf("%s: %s", path, body)
		}
	}

	long := url.QueryEscape(strings.Repeat("a", 201))
	invalid := map[string][]string{
		"/places/search":                                           {"q"},
		"/places/search?q=":                                        {"q"},
		"/places/search?q=+++":                                     {"q"},
		"/places/search?q=" + long:                                 {"q"},
		"/places/search?q=x&group=spaceport&limit=0":               {"group", "limit"},
		"/places/search?q=x&lat=42":                                {"lon"},
		"/places/search?q=x&lat=95&lon=-71":                        {"lat"},
		"/places/search?q=x&bbox=1,2,3":                            {"bbox"},
		"/places/search?q=x&bbox=-71,43,-70,42":                    {"bbox"},
		"/places/search?q=x&offset=-1":                             {"offset"},
		"/places/nearest?lat=42":                                   {"lon", "group"},
		"/places/nearest?lat=42&lon=-71&group=hospital&radius_m=5": {"radius_m"},
		"/places/nearest?lat=42&lon=-71&group=hospital&limit=51":   {"limit"},
		"/addresses/search":                                        {"q"},
		"/addresses/search?q=x&limit=101":                          {"limit"},
		"/reverse?lat=91&lon=0":                                    {"lat"},
		"/reverse":                                                 {"lat", "lon"},
		"/reverse?lat=42&lon=-71&radius_m=5000":                    {"radius_m"},
		"/divisions/search?q=b&subtype=galaxy":                     {"subtype"},
		"/divisions/search?subtype=locality":                       {"q"},
	}
	for path, want := range invalid {
		code, body := get(path)
		var p problemBody
		if err := json.Unmarshal(body, &p); err != nil || code != http.StatusUnprocessableEntity || p.Code != "invalid_params" {
			t.Errorf("%s: %d %s", path, code, body)
			continue
		}
		var got []string
		for _, e := range p.Errors {
			got = append(got, e.Pointer)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: invalid %v, want %v", path, got, want)
		}
	}

	for _, path := range []string{"/places/" + fx.PlaceClosed, "/places/short", "/places/" + strings.Repeat("x", 65)} {
		code, body := get(path)
		var p problemBody
		if json.Unmarshal(body, &p) != nil || code != http.StatusNotFound || p.Code != "not_found" {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
}

func TestHandlersUnavailable(t *testing.T) {
	reason := ""
	get := serve(t, &search.Handlers{Index: search.NewIndex(quiet), Reason: func() string { return reason }})
	paths := []string{"/places/search?q=x", "/places/nearest?lat=42&lon=-71&group=hospital", "/places/categories",
		"/places/" + fx.PlaceMGH, "/places/short", "/addresses/search?q=x", "/reverse?lat=42&lon=-71", "/divisions/search?q=x"}
	for _, r := range []string{"", "volume_offline"} {
		reason = r
		want := r
		if want == "" {
			want = "no_search_index"
		}
		for _, path := range paths {
			code, body := get(path)
			var p problemBody
			if json.Unmarshal(body, &p) != nil || code != http.StatusServiceUnavailable || p.Code != "section_unavailable" ||
				p.Section != "maps" || p.Reason != want {
				t.Errorf("%s: %d %s", path, code, body)
			}
		}
	}
	// Invalid parameters are reported before the missing index.
	if code, _ := get("/places/search"); code != http.StatusUnprocessableEntity {
		t.Errorf("no index, no q: %d", code)
	}

	get = serve(t, &search.Handlers{Index: open(t, fx.Region, func(o *builder.Options) {
		o.Types = []string{"places/place", "divisions/division"}
	})})
	code, body := get("/addresses/search?q=beacon")
	var p problemBody
	if json.Unmarshal(body, &p) != nil || code != http.StatusServiceUnavailable || p.Reason != "no_address_index" {
		t.Errorf("no addresses: %d %s", code, body)
	}
	code, body = get("/reverse?lat=42.3580&lon=-71.0603")
	var r search.ReverseResult
	if json.Unmarshal(body, &r) != nil || code != http.StatusOK || r.Address != nil || len(r.Divisions) != 4 {
		t.Errorf("reverse without addresses: %d %s", code, body)
	}
}
