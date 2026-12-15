package search

import (
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Handlers serves the portal's Places operations from an Index.
type Handlers struct {
	Index *Index
	// Reason, when set, gives the section_unavailable reason while no index is open (for example not_stocked or
	// volume_offline). An empty answer means no_search_index.
	Reason func() string
}

// Mount registers the Places operations under prefix (for example "/api/v1").
func (h *Handlers) Mount(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/places/search", h.searchPlaces)
	mux.HandleFunc("GET "+prefix+"/places/nearest", h.nearest)
	mux.HandleFunc("GET "+prefix+"/places/categories", h.categories)
	mux.HandleFunc("GET "+prefix+"/places/{place_id}", h.place)
	mux.HandleFunc("GET "+prefix+"/addresses/search", h.searchAddresses)
	mux.HandleFunc("GET "+prefix+"/reverse", h.reverse)
	mux.HandleFunc("GET "+prefix+"/divisions/search", h.searchDivisions)
}

// Unavailable is the section_unavailable problem for the maps section.
func Unavailable(reason, detail string) *problem.Error {
	return problem.New(http.StatusServiceUnavailable, "section_unavailable", detail).With("section", "maps").With("reason", reason)
}

func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNoIndex):
		reason := ""
		if h.Reason != nil {
			reason = h.Reason()
		}
		if reason == "" {
			reason = "no_search_index"
		}
		err = Unavailable(reason, "No offline search index is stocked.")
	case errors.Is(err, ErrNoAddresses):
		err = Unavailable("no_address_index", "The stocked search index has no street addresses.")
	case errors.Is(err, ErrNotFound):
		err = problem.NotFound("No place with this id.")
	}
	api.Error(w, r, err)
}

func (h *Handlers) searchPlaces(w http.ResponseWriter, r *http.Request) {
	p := params{r: r}
	q := PlaceQuery{
		Q:        p.text("q", false),
		Near:     p.point(false),
		BBox:     p.bbox(),
		Category: strings.TrimSpace(r.URL.Query().Get("category")),
		Group:    p.enum("group", ValidGroup),
		Limit:    p.int("limit", 20, 1, 100),
		Offset:   p.int("offset", 0, 0, maxOffset),
	}
	if len(p.errs) == 0 && q.Q == "" && q.Category == "" && q.Group == "" {
		p.add("q", "q, category or group is required")
	}
	if err := p.err(); err != nil {
		h.fail(w, r, err)
		return
	}
	res, err := h.Index.SearchPlaces(r.Context(), q)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	api.OK(w, res)
}

func (h *Handlers) nearest(w http.ResponseWriter, r *http.Request) {
	p := params{r: r}
	pt := p.point(true)
	q := NearestQuery{
		Group:   p.enum("group", ValidGroup),
		RadiusM: p.int("radius_m", defaultRadiusM, 100, 200000),
		Limit:   p.int("limit", 10, 1, 50),
	}
	if q.Group == "" && !p.has("group") {
		p.add("group", "is required")
	}
	if err := p.err(); err != nil {
		h.fail(w, r, err)
		return
	}
	q.Lat, q.Lon = pt.Lat, pt.Lon
	res, err := h.Index.Nearest(r.Context(), q)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	api.OK(w, res)
}

func (h *Handlers) categories(w http.ResponseWriter, r *http.Request) {
	res, err := h.Index.Categories(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	api.OK(w, res)
}

func (h *Handlers) place(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("place_id")
	if n := utf8.RuneCountInString(id); n < 16 || n > 64 {
		if !h.Index.Available() {
			h.fail(w, r, ErrNoIndex)
			return
		}
		h.fail(w, r, ErrNotFound)
		return
	}
	res, err := h.Index.Place(r.Context(), id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	api.OK(w, res)
}

func (h *Handlers) searchAddresses(w http.ResponseWriter, r *http.Request) {
	p := params{r: r}
	q := AddressQuery{
		Q:      p.text("q", true),
		Near:   p.point(false),
		BBox:   p.bbox(),
		Limit:  p.int("limit", 20, 1, 100),
		Offset: p.int("offset", 0, 0, maxOffset),
	}
	if err := p.err(); err != nil {
		h.fail(w, r, err)
		return
	}
	res, err := h.Index.SearchAddresses(r.Context(), q)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	api.OK(w, res)
}

func (h *Handlers) reverse(w http.ResponseWriter, r *http.Request) {
	p := params{r: r}
	pt := p.point(true)
	radius := p.int("radius_m", 200, 10, 2000)
	if err := p.err(); err != nil {
		h.fail(w, r, err)
		return
	}
	res, err := h.Index.Reverse(r.Context(), pt.Lat, pt.Lon, radius)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	api.OK(w, res)
}

func (h *Handlers) searchDivisions(w http.ResponseWriter, r *http.Request) {
	p := params{r: r}
	q := DivisionQuery{
		Q:       p.text("q", true),
		Subtype: p.enum("subtype", ValidSubtype),
		Near:    p.point(false),
		Limit:   p.int("limit", 20, 1, 100),
		Offset:  p.int("offset", 0, 0, maxOffset),
	}
	if err := p.err(); err != nil {
		h.fail(w, r, err)
		return
	}
	res, err := h.Index.SearchDivisions(r.Context(), q)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	api.OK(w, res)
}

// params reads query parameters and collects every invalid one.
type params struct {
	r    *http.Request
	errs []problem.FieldError
}

func (p *params) add(name, msg string) {
	p.errs = append(p.errs, problem.FieldError{Pointer: name, Message: msg})
}

func (p *params) err() error {
	if len(p.errs) == 0 {
		return nil
	}
	msgs := make([]string, len(p.errs))
	for i, e := range p.errs {
		msgs[i] = e.Pointer + " " + e.Message
	}
	return problem.InvalidParams(strings.Join(msgs, "; "), p.errs...)
}

func (p *params) has(name string) bool { return p.r.URL.Query().Has(name) }

func (p *params) text(name string, required bool) string {
	q := p.r.URL.Query()
	if !q.Has(name) {
		if required {
			p.add(name, "is required")
		}
		return ""
	}
	v := q.Get(name)
	switch n := utf8.RuneCountInString(v); {
	case n == 0:
		p.add(name, "must not be empty")
	case n > 200:
		p.add(name, "must be at most 200 characters")
	case strings.TrimSpace(v) == "":
		p.add(name, "must not be blank")
	}
	return strings.TrimSpace(v)
}

func (p *params) enum(name string, valid func(string) bool) string {
	if !p.has(name) {
		return ""
	}
	v := p.r.URL.Query().Get(name)
	if !valid(v) {
		p.add(name, "is not an allowed value")
		return ""
	}
	return v
}

func (p *params) int(name string, def, lo, hi int) int {
	if !p.has(name) {
		return def
	}
	n, err := strconv.Atoi(p.r.URL.Query().Get(name))
	if err != nil || n < lo || n > hi {
		p.add(name, "must be an integer from "+strconv.Itoa(lo)+" to "+strconv.Itoa(hi))
		return def
	}
	return n
}

func (p *params) float(name string, lo, hi float64) (float64, bool) {
	if !p.has(name) {
		return 0, false
	}
	v, err := strconv.ParseFloat(p.r.URL.Query().Get(name), 64)
	if err != nil || math.IsNaN(v) || v < lo || v > hi {
		p.add(name, "must be a number from "+strconv.FormatFloat(lo, 'f', -1, 64)+" to "+strconv.FormatFloat(hi, 'f', -1, 64))
		return 0, false
	}
	return v, true
}

// point reads lat and lon, which must be given together.
func (p *params) point(required bool) *Point {
	hasLat, hasLon := p.has("lat"), p.has("lon")
	lat, okLat := p.float("lat", -90, 90)
	lon, okLon := p.float("lon", -180, 180)
	switch {
	case !hasLat && !hasLon:
		if required {
			p.add("lat", "is required")
			p.add("lon", "is required")
			return &Point{}
		}
		return nil
	case !hasLat:
		p.add("lat", "is required with lon")
	case !hasLon:
		p.add("lon", "is required when lat is given")
	}
	if !okLat || !okLon {
		if required {
			return &Point{}
		}
		return nil
	}
	return &Point{Lat: lat, Lon: lon}
}

var bboxPattern = regexp.MustCompile(`^-?\d+(\.\d+)?,-?\d+(\.\d+)?,-?\d+(\.\d+)?,-?\d+(\.\d+)?$`)

func (p *params) bbox() *[4]float64 {
	if !p.has("bbox") {
		return nil
	}
	s := p.r.URL.Query().Get("bbox")
	if !bboxPattern.MatchString(s) {
		p.add("bbox", "must be west,south,east,north")
		return nil
	}
	var b [4]float64
	for i, f := range strings.Split(s, ",") {
		b[i], _ = strconv.ParseFloat(f, 64)
	}
	if b[0] < -180 || b[0] > 180 || b[2] < -180 || b[2] > 180 || b[1] < -90 || b[1] > 90 || b[3] < -90 || b[3] > 90 || b[1] > b[3] {
		p.add("bbox", "must be west,south,east,north in WGS 84 degrees with south <= north")
		return nil
	}
	return &b
}
