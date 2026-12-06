package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/atiannicelli/restock/restockd/internal/documents"
	"github.com/atiannicelli/restock/restockd/internal/ollamaapi"
)

// LibraryHit is one search_library result.
type LibraryHit struct {
	// BookID is the date-free kiwix-serve book name, for example "wikipedia_en_medicine_maxi".
	BookID    string
	BookTitle string
	// Path is the article path inside the book, as read_article takes it.
	Path    string
	Title   string
	Snippet string
	// URL is the kiwix-serve page under /library/content/; "" builds it from BookID and Path.
	// Citations link to it through the portal reader route.
	URL string
}

// Article is a library page stripped to text.
type Article struct {
	BookID    string
	BookTitle string
	Path      string
	Title     string
	Text      string
	// URL is the kiwix-serve page under /library/content/; "" builds it from BookID and Path.
	URL string
}

// LibrarySearcher backs search_library and read_article (kiwix-serve).
type LibrarySearcher interface {
	// Available reports whether any book is stocked and kiwix-serve is up.
	Available(ctx context.Context) bool
	// Search runs a full-text search across every book, or only book when it isn't "".
	Search(ctx context.Context, query, book string, limit int) ([]LibraryHit, error)
	// Article fetches one page as plain text.
	Article(ctx context.Context, book, path string) (Article, error)
}

// Location is a WGS 84 point.
type Location struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// PlaceQuery is a search_places call.
type PlaceQuery struct {
	Query string
	// Near is a place name, an address or "lat,lon" to search around; NearPoint is set when it parsed as "lat,lon".
	Near      string
	NearPoint *Location
	// Group is an EmergencyGroup, for example "hospital".
	Group   string
	RadiusM float64
	Limit   int
}

// Place is one search_places result.
type Place struct {
	// ID is the Overture GERS id.
	ID string
	// Kind is "place" or "address".
	Kind      string
	Name      string
	Category  string
	Address   string
	Phone     string
	Location  Location
	DistanceM *float64
	// URL overrides the citation link when it's a portal route ("/#/..."). Otherwise places link to
	// /#/maps?place={id} and addresses to a pin at Location.
	URL string
}

// PlaceSearcher backs search_places (the offline places index).
type PlaceSearcher interface {
	Available(ctx context.Context) bool
	Search(ctx context.Context, q PlaceQuery) ([]Place, error)
}

// DocSearcher backs search_my_docs. *documents.Service implements it.
type DocSearcher interface {
	// HasDocuments reports whether there are library documents or documents in the session to search.
	HasDocuments(ctx context.Context, sessionID string) bool
	Search(ctx context.Context, sessionID, query string, limit int) ([]documents.Hit, error)
}

// Tool names.
const (
	ToolSearchLibrary = "search_library"
	ToolReadArticle   = "read_article"
	ToolSearchPlaces  = "search_places"
	ToolSearchMyDocs  = "search_my_docs"
)

type toolDef struct {
	name        string
	summary     string
	description string
	params      string
}

var emergencyGroups = []string{"hospital", "urgent_care", "pharmacy", "doctor", "shelter", "police", "fire_station",
	"water", "food", "grocery", "fuel", "hardware", "lodging", "community_centre"}

var toolDefs = []toolDef{
	{
		name:    ToolSearchLibrary,
		summary: "Full-text search across the offline library (Wikipedia, medical and survival guides and other books).",
		description: "Search the offline library (Wikipedia, medical references, how-to and survival guides) and " +
			"return matching articles with snippets. Use read_article to read one in full.",
		params: `{"type":"object","properties":{` +
			`"query":{"type":"string","description":"What to search for, in a few keywords"},` +
			`"book":{"type":"string","description":"Optional book id from an earlier result, to search only that book"},` +
			`"limit":{"type":"integer","minimum":1,"maximum":10,"description":"Number of results (default 5)"}},` +
			`"required":["query"]}`,
	},
	{
		name:    ToolReadArticle,
		summary: "Reads a library article found by search_library.",
		description: "Read the text of a library article returned by search_library, using its book and path. " +
			"Long articles are trimmed.",
		params: `{"type":"object","properties":{` +
			`"book":{"type":"string","description":"The book id from search_library"},` +
			`"path":{"type":"string","description":"The article path from search_library"}},` +
			`"required":["book","path"]}`,
	},
	{
		name:    ToolSearchPlaces,
		summary: "Searches the offline map for places and addresses, or the nearest hospitals, pharmacies, shelters and more.",
		description: "Search the offline map for places and addresses by name, or find the nearest places of a " +
			"kind (group) near a town, an address or a lat,lon point.",
		params: `{"type":"object","properties":{` +
			`"query":{"type":"string","description":"A place name, address or kind of place"},` +
			`"near":{"type":"string","description":"A town, address or \"lat,lon\" to search around"},` +
			`"group":{"type":"string","enum":["` + strings.Join(emergencyGroups, `","`) + `"],"description":"A kind of essential place"},` +
			`"radius_m":{"type":"number","minimum":100,"maximum":200000,"description":"Search radius in metres"},` +
			`"limit":{"type":"integer","minimum":1,"maximum":20,"description":"Number of results (default 5)"}}}`,
	},
	{
		name:        ToolSearchMyDocs,
		summary:     "Searches documents uploaded to this chat and the shared library documents.",
		description: "Search the user's uploaded documents and the shared library documents, and return the most relevant passages.",
		params: `{"type":"object","properties":{` +
			`"query":{"type":"string","description":"What to look for"},` +
			`"limit":{"type":"integer","minimum":1,"maximum":8,"description":"Number of passages (default 5)"}},` +
			`"required":["query"]}`,
	},
}

func validTool(name string) bool {
	for _, t := range toolDefs {
		if t.name == name {
			return true
		}
	}
	return false
}

// toolAvailability says which tools have content behind them, for the session when sessionID isn't "".
func (s *Service) toolAvailability(ctx context.Context, sessionID string) map[string]bool {
	lib := s.opts.Library != nil && s.opts.Library.Available(ctx)
	return map[string]bool{
		ToolSearchLibrary: lib,
		ToolReadArticle:   lib,
		ToolSearchPlaces:  s.opts.Places != nil && s.opts.Places.Available(ctx),
		ToolSearchMyDocs:  s.opts.Docs != nil && s.opts.Docs.HasDocuments(ctx, sessionID),
	}
}

// chatTools returns the Ollama tool definitions for the requested tools that are available; requested nil means
// every available tool.
func (s *Service) chatTools(ctx context.Context, sessionID string, requested []string, all bool) []ollamaapi.Tool {
	avail := s.toolAvailability(ctx, sessionID)
	want := map[string]bool{}
	for _, n := range requested {
		want[n] = true
	}
	var out []ollamaapi.Tool
	for _, t := range toolDefs {
		if !avail[t.name] || (!all && !want[t.name]) {
			continue
		}
		out = append(out, ollamaapi.Tool{Type: "function", Function: ollamaapi.ToolFunction{
			Name: t.name, Description: t.description, Parameters: json.RawMessage(t.params)}})
	}
	return out
}

// Citation is a numbered source an answer can cite as [n].
type Citation struct {
	N           int       `json:"n"`
	Kind        string    `json:"kind"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Snippet     *string   `json:"snippet,omitempty"`
	SourceTitle *string   `json:"source_title,omitempty"`
	BookID      *string   `json:"book_id,omitempty"`
	PlaceID     *string   `json:"place_id,omitempty"`
	DocumentID  *string   `json:"document_id,omitempty"`
	Page        *int      `json:"page,omitempty"`
	Location    *Location `json:"location,omitempty"`
}

// ToolCall is one tool call the model made.
type ToolCall struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Arguments   map[string]any `json:"arguments"`
	Round       int            `json:"round"`
	State       string         `json:"state"`
	Summary     *string        `json:"summary,omitempty"`
	ResultCount *int           `json:"result_count,omitempty"`
	DurationMs  *int64         `json:"duration_ms,omitempty"`
	Error       *string        `json:"error,omitempty"`
}

var (
	reBookID     = regexp.MustCompile(`^[a-z0-9_.-]+$`)
	errNoChatter = errors.New("no Ollama client configured")
)

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func libraryURL(book, path string) string {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return "/library/content/" + url.PathEscape(book) + "/" + strings.Join(segs, "/")
}

// addressZoom is the map zoom for address citations.
const addressZoom = 18

// readerURL links a kiwix-serve page to the portal's library reader.
func readerURL(content, title string) string {
	if strings.HasPrefix(content, "/#/") {
		return content
	}
	u := "/#/library/read?url=" + queryEscape(content)
	if title != "" {
		u += "&title=" + queryEscape(title)
	}
	return u
}

func placeURL(p Place, label string) string {
	if strings.HasPrefix(p.URL, "/#/") {
		return p.URL
	}
	if p.Kind != "address" {
		return "/#/maps?place=" + queryEscape(p.ID)
	}
	u := "/#/maps?lat=" + strconv.FormatFloat(p.Location.Lat, 'f', -1, 64) +
		"&lon=" + strconv.FormatFloat(p.Location.Lon, 'f', -1, 64) + "&zoom=" + strconv.Itoa(addressZoom)
	if label != "" {
		u += "&label=" + queryEscape(label)
	}
	return u
}

// readerTarget returns the kiwix-serve page a reader route opens, or u when it isn't one.
func readerTarget(u string) string {
	if q, ok := strings.CutPrefix(u, "/#/library/read?"); ok {
		if v, err := url.ParseQuery(q); err == nil && v.Get("url") != "" {
			return v.Get("url")
		}
	}
	return u
}

// queryEscape encodes a portal route value, with spaces as %20 so any query parser reads it back.
func queryEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func trimText(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	cut := string(r[:n])
	if i := strings.LastIndexAny(cut, " \n"); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimSpace(cut) + "…"
}

// toolResult is what a tool returns: the sources it found, each with extra text for the model.
type toolResult struct {
	summary string
	count   int
	sources []Citation
	extra   []string
}

func (r *toolResult) add(c Citation, extra string) {
	r.sources = append(r.sources, c)
	r.extra = append(r.extra, extra)
}

func argString(args map[string]any, key string) string {
	switch v := args[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func argInt(args map[string]any, key string, def, min, max int) int {
	n := def
	switch v := args[key].(type) {
	case float64:
		n = int(v)
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			n = i
		}
	}
	if n < min {
		n = min
	}
	if n > max {
		n = max
	}
	return n
}

func argFloat(args map[string]any, key string) float64 {
	switch v := args[key].(type) {
	case float64:
		return v
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f
	}
	return 0
}

func parseLatLon(s string) *Location {
	parts := strings.Split(s, ",")
	if len(parts) != 2 {
		return nil
	}
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	lon, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err1 != nil || err2 != nil || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return nil
	}
	return &Location{Lat: lat, Lon: lon}
}

// articleFromURL accepts a /library/content/{book}/{path} URL, or a reader route to one, in place of book and path.
func articleFromURL(u string) (book, path string, ok bool) {
	u = readerTarget(u)
	if p, err := url.Parse(u); err == nil {
		u = p.Path
	}
	rest, found := strings.CutPrefix(u, "/library/content/")
	if !found {
		return "", "", false
	}
	book, path, ok = strings.Cut(rest, "/")
	return book, path, ok && book != "" && path != ""
}

// runTool executes one tool call. maxChars bounds read_article's text.
func (s *Service) runTool(ctx context.Context, sessionID, name string, args map[string]any, maxChars int) (toolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, s.opts.ToolTimeout)
	defer cancel()
	switch name {
	case ToolSearchLibrary:
		return s.searchLibrary(ctx, args)
	case ToolReadArticle:
		return s.readArticle(ctx, args, maxChars)
	case ToolSearchPlaces:
		return s.searchPlaces(ctx, args)
	case ToolSearchMyDocs:
		return s.searchMyDocs(ctx, sessionID, args)
	}
	return toolResult{}, fmt.Errorf("unknown tool %q", name)
}

func (s *Service) searchLibrary(ctx context.Context, args map[string]any) (toolResult, error) {
	q := argString(args, "query")
	if q == "" {
		return toolResult{}, errors.New("query is required")
	}
	hits, err := s.opts.Library.Search(ctx, q, argString(args, "book"), argInt(args, "limit", 5, 1, 10))
	if err != nil {
		return toolResult{}, err
	}
	res := toolResult{count: len(hits), summary: plural(len(hits), "article", "articles")}
	for _, h := range hits {
		u := h.URL
		if u == "" {
			u = libraryURL(h.BookID, h.Path)
		}
		c := Citation{Kind: "library", Title: h.Title, URL: readerURL(u, h.Title), Snippet: strPtr(trimText(h.Snippet, 300)),
			SourceTitle: strPtr(h.BookTitle)}
		if reBookID.MatchString(h.BookID) {
			c.BookID = strPtr(h.BookID)
		}
		extra := ""
		if h.BookID != "" && h.Path != "" {
			extra = "book: " + h.BookID + "  path: " + h.Path
		}
		if c.Snippet != nil {
			extra = strings.TrimSpace(extra + "\n" + *c.Snippet)
		}
		res.add(c, extra)
	}
	return res, nil
}

func (s *Service) readArticle(ctx context.Context, args map[string]any, maxChars int) (toolResult, error) {
	book, path := argString(args, "book"), argString(args, "path")
	if b, p, ok := articleFromURL(argString(args, "url")); ok && (book == "" || path == "") {
		book, path = b, p
	} else if b, p, ok := articleFromURL(path); ok {
		book, path = b, p
	}
	if book == "" || path == "" {
		return toolResult{}, errors.New("book and path are required; take them from a search_library result")
	}
	a, err := s.opts.Library.Article(ctx, book, path)
	if err != nil {
		return toolResult{}, err
	}
	if a.BookID == "" {
		a.BookID = book
	}
	if a.Path == "" {
		a.Path = path
	}
	u := a.URL
	if u == "" {
		u = libraryURL(a.BookID, a.Path)
	}
	text := trimText(a.Text, maxChars)
	if text == "" {
		text = "(The article has no text.)"
	}
	c := Citation{Kind: "library", Title: a.Title, URL: readerURL(u, a.Title), Snippet: strPtr(trimText(a.Text, 200)),
		SourceTitle: strPtr(a.BookTitle)}
	if reBookID.MatchString(a.BookID) {
		c.BookID = strPtr(a.BookID)
	}
	res := toolResult{count: 1, summary: trimText(a.Title, 80)}
	res.add(c, text)
	return res, nil
}

func (s *Service) searchPlaces(ctx context.Context, args map[string]any) (toolResult, error) {
	q := PlaceQuery{Query: argString(args, "query"), Near: argString(args, "near"), Group: argString(args, "group"),
		RadiusM: argFloat(args, "radius_m"), Limit: argInt(args, "limit", 5, 1, 20)}
	if q.Query == "" && q.Group == "" {
		return toolResult{}, errors.New("give a query or a group")
	}
	if q.Group != "" && !contains(emergencyGroups, q.Group) {
		return toolResult{}, fmt.Errorf("unknown group %q", q.Group)
	}
	q.NearPoint = parseLatLon(q.Near)
	places, err := s.opts.Places.Search(ctx, q)
	if err != nil {
		return toolResult{}, err
	}
	res := toolResult{count: len(places), summary: plural(len(places), "place", "places")}
	for _, p := range places {
		kind := p.Kind
		if kind != "address" {
			kind = "place"
		}
		title := p.Name
		if title == "" {
			title = p.Address
		}
		loc := p.Location
		label := p.Address
		if label == "" {
			label = title
		}
		c := Citation{Kind: kind, Title: title, URL: placeURL(p, label), SourceTitle: strPtr(p.Category), Location: &loc}
		var snip []string
		if p.Address != "" && p.Address != title {
			snip = append(snip, p.Address)
		}
		if p.Phone != "" {
			snip = append(snip, "Phone "+p.Phone)
		}
		if p.DistanceM != nil {
			snip = append(snip, formatDistance(*p.DistanceM))
		}
		c.Snippet = strPtr(strings.Join(snip, " · "))
		if n := len(p.ID); n >= 16 && n <= 64 {
			c.PlaceID = strPtr(p.ID)
		}
		extra := fmt.Sprintf("at %.5f,%.5f", loc.Lat, loc.Lon)
		if c.Snippet != nil {
			extra = *c.Snippet + "; " + extra
		}
		res.add(c, extra)
	}
	return res, nil
}

func (s *Service) searchMyDocs(ctx context.Context, sessionID string, args map[string]any) (toolResult, error) {
	q := argString(args, "query")
	if q == "" {
		return toolResult{}, errors.New("query is required")
	}
	hits, err := s.opts.Docs.Search(ctx, sessionID, q, argInt(args, "limit", 5, 1, 8))
	if err != nil {
		return toolResult{}, err
	}
	res := toolResult{count: len(hits), summary: plural(len(hits), "passage", "passages")}
	for _, h := range hits {
		c := Citation{Kind: "document", Title: h.Title, URL: h.URL, Snippet: strPtr(trimText(h.Snippet, 300)),
			SourceTitle: strPtr(h.Filename), DocumentID: strPtr(h.DocumentID)}
		if h.Page > 0 {
			p := h.Page
			c.Page = &p
		}
		res.add(c, trimText(h.Text, 1500))
	}
	return res, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func formatDistance(m float64) string {
	if m < 1000 {
		return fmt.Sprintf("%.0f m away", m)
	}
	return fmt.Sprintf("%.1f km away", m/1000)
}

// citations numbers the sources an answer has seen, keeping one number per source.
type citations struct {
	list []Citation
	keys map[string]int
}

func citationKey(c Citation) string {
	switch {
	case c.Kind == "library":
		u := readerTarget(c.URL)
		if i := strings.IndexAny(u, "?#"); i >= 0 {
			u = u[:i]
		}
		return "library:" + u
	case c.PlaceID != nil:
		return c.Kind + ":" + *c.PlaceID
	}
	return c.Kind + ":" + c.URL
}

// add numbers c, returning its number and whether it's new.
func (cs *citations) add(c Citation) (Citation, bool) {
	if cs.keys == nil {
		cs.keys = map[string]int{}
	}
	k := citationKey(c)
	if i, ok := cs.keys[k]; ok {
		return cs.list[i], false
	}
	c.N = len(cs.list) + 1
	cs.keys[k] = len(cs.list)
	cs.list = append(cs.list, c)
	return c, true
}

var reCite = regexp.MustCompile(`\[(\d{1,3})\]`)

// used returns the citations the answer refers to as [n], or all of them when it refers to none.
func (cs *citations) used(answer string) []Citation {
	refs := map[int]bool{}
	for _, m := range reCite.FindAllStringSubmatch(answer, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			refs[n] = true
		}
	}
	out := []Citation{}
	for _, c := range cs.list {
		if len(refs) == 0 || refs[c.N] {
			out = append(out, c)
		}
	}
	return out
}

// toolText formats a tool's result for the model, labelling each source with its citation number.
func toolText(res toolResult, numbered []Citation) string {
	if len(numbered) == 0 {
		return "No results."
	}
	var b strings.Builder
	for i, c := range numbered {
		fmt.Fprintf(&b, "[%d] %s", c.N, c.Title)
		if c.SourceTitle != nil {
			fmt.Fprintf(&b, " (%s)", *c.SourceTitle)
		}
		if c.Page != nil {
			fmt.Fprintf(&b, ", page %d", *c.Page)
		}
		if i < len(res.extra) && res.extra[i] != "" {
			b.WriteString("\n" + res.extra[i])
		}
		b.WriteString("\n\n")
	}
	return strings.TrimSpace(b.String())
}

func durationMs(d time.Duration) *int64 {
	ms := d.Milliseconds()
	return &ms
}
