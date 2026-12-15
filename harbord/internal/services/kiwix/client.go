package kiwix

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/sync/errgroup"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// Book is the portal's Book schema.
type Book struct {
	ID             string   `json:"id"`
	UUID           string   `json:"uuid"`
	StockID        string   `json:"stock_id"`
	ItemID         string   `json:"item_id"`
	Title          string   `json:"title"`
	Description    string   `json:"description"`
	Language       string   `json:"language"`
	Category       string   `json:"category"`
	Tags           []string `json:"tags,omitempty"`
	ArticleCount   int64    `json:"article_count"`
	MediaCount     *int64   `json:"media_count"`
	Bytes          int64    `json:"bytes"`
	Date           string   `json:"date"`
	URL            string   `json:"url"`
	IconURL        *string  `json:"icon_url"`
	FullTextSearch bool     `json:"full_text_search"`
	Publisher      *string  `json:"publisher"`
	Licence        string   `json:"licence,omitempty"`
	Attribution    *string  `json:"attribution"`
	State          string   `json:"state"`
}

// LangCount is one entry of the language picker.
type LangCount struct {
	Lang  string `json:"lang"`
	Count int    `json:"count"`
}

// SearchQuery is a full-text search. Limit defaults to 20.
type SearchQuery struct {
	Q     string
	Books []string
	Lang  string
	// AcceptLanguage is the request's Accept-Language header, used when Lang and Books are empty.
	AcceptLanguage string
	Limit, Offset  int
}

// SearchResults is the portal's LibrarySearchResults schema.
type SearchResults struct {
	Q              string   `json:"q"`
	Lang           string   `json:"lang"`
	Books          []string `json:"books"`
	OtherLanguages []string `json:"other_languages,omitempty"`
	Total          int      `json:"total"`
	Offset         int      `json:"offset"`
	Results        []Hit    `json:"results"`
	NextOffset     *int     `json:"next_offset"`
}

// Hit is the portal's LibraryHit schema.
type Hit struct {
	BookID      string  `json:"book_id"`
	BookTitle   string  `json:"book_title"`
	Title       string  `json:"title"`
	URL         string  `json:"url"`
	Snippet     string  `json:"snippet"`
	SnippetHTML *string `json:"snippet_html,omitempty"`
	WordCount   *int    `json:"word_count,omitempty"`
}

// SuggestQuery asks for title suggestions. Limit defaults to 10.
type SuggestQuery struct {
	Q, Book, Lang, AcceptLanguage string
	Limit                         int
}

// Suggestion is the portal's LibrarySuggestion schema.
type Suggestion struct {
	Kind      string `json:"kind"`
	BookID    string `json:"book_id"`
	BookTitle string `json:"book_title"`
	Title     string `json:"title"`
	URL       string `json:"url"`
}

func unavailable(reason, detail string) *problem.Error {
	return problem.New(http.StatusServiceUnavailable, "section_unavailable", detail).
		With("section", "library").With("reason", reason)
}

type view struct {
	b     *book
	lang  string
	state string
}

// visible returns the served books with their current state, or the section_unavailable error when the library
// can't serve.
func (s *Service) visible(ctx context.Context) ([]view, error) {
	s.mu.Lock()
	books, rt, entries := s.books, s.runtime, len(s.entries)
	s.mu.Unlock()
	if entries == 0 {
		return nil, unavailable("not_stocked", "No books are stocked")
	}
	if rt == nil {
		return nil, unavailable("not_stocked", "The kiwix-tools runtime is not stocked")
	}
	states := map[string]string{}
	if s.stock != nil {
		if es, err := s.stock(ctx); err == nil {
			for _, e := range es {
				states[e.ID] = e.State
			}
		}
	}
	var out []view
	for _, b := range books {
		st := "ready"
		switch states[b.stockID] {
		case model.StockUpdating:
			st = "updating"
		case model.StockOffline:
			continue
		}
		if _, err := os.Stat(b.file); err != nil {
			continue
		}
		out = append(out, view{b: b, lang: bookLanguage(b), state: st})
	}
	if len(out) == 0 {
		return nil, unavailable("volume_offline", "The volumes holding the books are offline")
	}
	switch s.proc.State() {
	case supervisor.Failed, supervisor.Stopped, supervisor.Unavailable:
		return nil, unavailable("service_down", "kiwix-serve is not running")
	}
	return out, nil
}

// ready returns the visible books once kiwix-serve answers.
func (s *Service) ready(ctx context.Context) ([]view, error) {
	vs, err := s.visible(ctx)
	if err != nil {
		return nil, err
	}
	if s.proc.State() != supervisor.Running && s.proc.State() != supervisor.Unhealthy {
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := s.proc.WaitRunning(wctx); err != nil {
			return nil, unavailable("service_down", "kiwix-serve is not running")
		}
	}
	return vs, nil
}

// SectionState reports whether the library can serve, for the portal's section list. reason is an
// UnavailableReason.
func (s *Service) SectionState(ctx context.Context, _ []model.StockEntry) (bool, string) {
	if _, err := s.visible(ctx); err != nil {
		var pe *problem.Error
		if errors.As(err, &pe) {
			r, _ := pe.Extra["reason"].(string)
			return false, r
		}
		return false, "service_down"
	}
	return true, ""
}

func (v view) book() Book {
	b, i := v.b, v.b.info
	out := Book{
		ID: b.id, UUID: i.UUID, StockID: b.stockID, ItemID: b.itemID, Title: i.Title, Description: i.Description,
		Language: v.lang, Category: "reference", Tags: publicTags(i.Tags), ArticleCount: i.ArticleCount,
		Bytes: i.Bytes, Date: bookDate(b), URL: RootPath + "/content/" + b.id + "/", FullTextSearch: i.FullText,
		State: v.state,
	}
	if i.Counter {
		out.MediaCount = &i.MediaCount
	}
	if out.Title == "" {
		out.Title = b.id
	}
	if len(i.Favicon) > 0 {
		u := RootPath + "/catalog/v2/illustration/" + i.UUID + "?size=48"
		out.IconURL = &u
	}
	pub := i.Publisher
	if it := b.item; it != nil {
		out.Category = it.Category
		if out.Description == "" {
			out.Description = it.Summary
		}
		if pub == "" {
			pub = it.Publisher
		}
		out.Licence = it.Licence.SPDX
		if it.Attribution != "" {
			out.Attribution = &it.Attribution
		}
	}
	if pub != "" {
		out.Publisher = &pub
	}
	return out
}

// Books lists the served books, sorted by title, filtered by language, category and a text match on title or
// description, with the language counts of every served book.
func (s *Service) Books(ctx context.Context, lang, category, q string) ([]Book, []LangCount, error) {
	vs, err := s.visible(ctx)
	if err != nil {
		return nil, nil, err
	}
	counts := map[string]int{}
	books := []Book{}
	q = strings.ToLower(strings.TrimSpace(q))
	for _, v := range vs {
		counts[v.lang]++
		bk := v.book()
		if lang != "" && primaryLang(v.lang) != primaryLang(lang) {
			continue
		}
		if category != "" && bk.Category != category {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(bk.Title), q) && !strings.Contains(strings.ToLower(bk.Description), q) {
			continue
		}
		books = append(books, bk)
	}
	langs := []LangCount{}
	for l, n := range counts {
		langs = append(langs, LangCount{Lang: l, Count: n})
	}
	slices.SortFunc(langs, func(a, b LangCount) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Lang, b.Lang)
	})
	return books, langs, nil
}

// Book returns one served book.
func (s *Service) Book(ctx context.Context, id string) (Book, error) {
	vs, err := s.visible(ctx)
	if err != nil {
		s.mu.Lock()
		b := s.byID[id]
		s.mu.Unlock()
		var pe *problem.Error
		if b != nil && errors.As(err, &pe) && pe.Extra["reason"] == "volume_offline" {
			return view{b: b, lang: bookLanguage(b), state: "offline"}.book(), nil
		}
		return Book{}, err
	}
	for _, v := range vs {
		if v.b.id == id {
			return v.book(), nil
		}
	}
	s.mu.Lock()
	b := s.byID[id]
	s.mu.Unlock()
	if b != nil {
		return view{b: b, lang: bookLanguage(b), state: "offline"}.book(), nil
	}
	return Book{}, problem.NotFound("No book " + id)
}

// pickLang chooses the language to search: lang, else the first Accept-Language language with books, then
// English, then the language with the most books.
func pickLang(vs []view, lang, accept string) string {
	if lang != "" {
		return lang
	}
	counts := map[string]int{}
	tags := map[string]string{}
	for _, v := range vs {
		p := primaryLang(v.lang)
		counts[p]++
		if _, ok := tags[p]; !ok {
			tags[p] = v.lang
		}
	}
	for _, l := range acceptLanguages(accept) {
		if t, ok := tags[primaryLang(l)]; ok {
			return t
		}
	}
	if t, ok := tags["en"]; ok {
		return t
	}
	best := ""
	for p, n := range counts {
		if best == "" || n > counts[best] || (n == counts[best] && p < best) {
			best = p
		}
	}
	return tags[best]
}

// acceptLanguages returns the languages of an Accept-Language header, most preferred first.
func acceptLanguages(h string) []string {
	type lq struct {
		l string
		q float64
	}
	var ls []lq
	for part := range strings.SplitSeq(h, ",") {
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		tag = strings.ToLower(strings.TrimSpace(tag))
		if tag == "" || tag == "*" {
			continue
		}
		q := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				q = f
			}
		}
		if q > 0 {
			ls = append(ls, lq{tag, q})
		}
	}
	slices.SortStableFunc(ls, func(a, b lq) int {
		switch {
		case a.q > b.q:
			return -1
		case a.q < b.q:
			return 1
		}
		return 0
	})
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.l
	}
	return out
}

var bookIDPattern = regexp.MustCompile(`^[a-z0-9_.-]+$`)

// Search runs a full-text search through kiwix-serve. Invalid queries return invalid_params.
func (s *Service) Search(ctx context.Context, q SearchQuery) (*SearchResults, error) {
	q.Q = strings.TrimSpace(q.Q)
	if q.Limit == 0 {
		q.Limit = 20
	}
	var errs []problem.FieldError
	if n := len([]rune(q.Q)); n < 1 || n > 200 {
		errs = append(errs, problem.FieldError{Pointer: "/q", Message: "q must be 1 to 200 characters"})
	}
	if len(q.Books) > 50 {
		errs = append(errs, problem.FieldError{Pointer: "/books", Message: "at most 50 books"})
	}
	if q.Lang != "" && !langTag.MatchString(q.Lang) {
		errs = append(errs, problem.FieldError{Pointer: "/lang", Message: "lang must be a BCP 47 tag"})
	}
	if q.Limit < 1 || q.Limit > 100 {
		errs = append(errs, problem.FieldError{Pointer: "/limit", Message: "must be 1..100"})
	}
	if q.Offset < 0 || q.Offset > 10000 {
		errs = append(errs, problem.FieldError{Pointer: "/offset", Message: "must be 0..10000"})
	}
	if len(errs) > 0 {
		return nil, problem.InvalidParams("Invalid search", errs...)
	}
	vs, err := s.ready(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]view{}
	for _, v := range vs {
		byID[v.b.id] = v
	}
	res := &SearchResults{Q: q.Q, Offset: q.Offset, Books: []string{}, Results: []Hit{}}
	var targets []view
	if len(q.Books) > 0 {
		for _, id := range q.Books {
			v, ok := byID[id]
			if !ok {
				return nil, problem.InvalidParams("Unknown book", problem.FieldError{Pointer: "/books", Message: "no book " + id})
			}
			if len(targets) > 0 && primaryLang(v.lang) != primaryLang(targets[0].lang) {
				return nil, problem.InvalidParams("Books must share a language", problem.FieldError{Pointer: "/books", Message: "books must share a language"})
			}
			if !slices.ContainsFunc(targets, func(t view) bool { return t.b.id == id }) {
				targets = append(targets, v)
			}
		}
		res.Lang = targets[0].lang
		if q.Lang != "" && primaryLang(q.Lang) != primaryLang(res.Lang) {
			return nil, problem.InvalidParams("Books are not in lang", problem.FieldError{Pointer: "/lang", Message: "the books are in " + res.Lang})
		}
	} else {
		var ft []view
		for _, v := range vs {
			if v.b.info.FullText {
				ft = append(ft, v)
			}
		}
		res.Lang = pickLang(ft, q.Lang, q.AcceptLanguage)
		if res.Lang == "" {
			res.Lang = pickLang(vs, q.Lang, q.AcceptLanguage)
		}
		for _, v := range vs {
			if primaryLang(v.lang) == primaryLang(res.Lang) {
				targets = append(targets, v)
			}
		}
	}
	others := map[string]bool{}
	for _, v := range vs {
		if v.b.info.FullText && primaryLang(v.lang) != primaryLang(res.Lang) {
			others[v.lang] = true
		}
	}
	for l := range others {
		res.OtherLanguages = append(res.OtherLanguages, l)
	}
	slices.Sort(res.OtherLanguages)

	vals := url.Values{"pattern": {q.Q}, "format": {"xml"}, "start": {strconv.Itoa(q.Offset)}, "pageLength": {strconv.Itoa(q.Limit)}}
	for _, t := range targets {
		if t.b.info.FullText {
			vals.Add("books.name", t.b.id)
			res.Books = append(res.Books, t.b.id)
		}
	}
	if len(res.Books) == 0 {
		return res, nil
	}
	feed, err := s.searchFeed(ctx, vals)
	if err != nil {
		return nil, err
	}
	res.Total = feed.Channel.Total
	for _, it := range feed.Channel.Items {
		id, rest, ok := s.splitContentLink(it.Link)
		if !ok {
			continue
		}
		h := Hit{BookID: id, Title: strings.TrimSpace(it.Title), URL: RootPath + "/content/" + id + "/" + rest}
		if v, ok := byID[id]; ok {
			h.BookTitle = v.b.info.Title
		}
		if h.BookTitle == "" {
			h.BookTitle = strings.TrimSpace(it.Book.Title)
		}
		plain, marked := snippet(it.Description.Inner)
		h.Snippet = plain
		if marked != "" {
			h.SnippetHTML = &marked
		}
		if wc, err := strconv.Atoi(strings.NewReplacer(",", "", ".", "", " ", "", "\u00a0", "").Replace(it.WordCount)); err == nil {
			h.WordCount = &wc
		}
		if h.Title == "" {
			h.Title = rest
		}
		res.Results = append(res.Results, h)
	}
	if next := q.Offset + len(feed.Channel.Items); len(feed.Channel.Items) > 0 && next < res.Total && next <= 10000 {
		res.NextOffset = &next
	}
	return res, nil
}

type searchFeed struct {
	Channel struct {
		Total int `xml:"http://a9.com/-/spec/opensearch/1.1/ totalResults"`
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			Description struct {
				Inner string `xml:",innerxml"`
			} `xml:"description"`
			Book struct {
				Title string `xml:"title"`
			} `xml:"book"`
			WordCount string `xml:"wordCount"`
		} `xml:"item"`
	} `xml:"channel"`
}

func (s *Service) searchFeed(ctx context.Context, vals url.Values) (*searchFeed, error) {
	body, err := s.get(ctx, RootPath+"/search?"+vals.Encode(), 4<<20)
	if err != nil {
		return nil, err
	}
	var feed searchFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, unavailable("service_down", "kiwix-serve returned an unreadable search result")
	}
	return &feed, nil
}

// get fetches a kiwix-serve path. Failures are section_unavailable (service_down), except 404 which is not_found.
func (s *Service) get(ctx context.Context, path string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s.log.Warn("kiwix-serve request failed", "path", path, "err", err)
		return nil, unavailable("service_down", "kiwix-serve is not answering")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, max))
	if err != nil {
		return nil, unavailable("service_down", "kiwix-serve is not answering")
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, problem.NotFound("Not found in the library")
	case resp.StatusCode != http.StatusOK:
		s.log.Warn("kiwix-serve error", "path", path, "status", resp.StatusCode, "body", strings.TrimSpace(string(body[:min(len(body), 300)])))
		return nil, unavailable("service_down", "kiwix-serve answered "+resp.Status)
	}
	return body, nil
}

// splitContentLink turns kiwix-serve's /library/content/<name>/<path> into a book id and the escaped path. The name
// may carry the file's date.
func (s *Service) splitContentLink(link string) (string, string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(link), RootPath+"/content/")
	if !ok {
		return "", "", false
	}
	name, path, _ := strings.Cut(rest, "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byID[name]; !ok {
		if alias := dateSuffix.ReplaceAllString(name, ""); alias != name {
			if _, ok := s.byID[alias]; ok {
				name = alias
			}
		}
	}
	if !bookIDPattern.MatchString(name) {
		return "", "", false
	}
	return name, path, true
}

// snippet turns kiwix's snippet markup into plain text and into HTML that keeps only <b>.
func snippet(inner string) (string, string) {
	var plain, marked strings.Builder
	z := html.NewTokenizer(strings.NewReader(inner))
	open := 0
	bold := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			for ; open > 0; open-- {
				marked.WriteString("</b>")
			}
			p := strings.Join(strings.Fields(plain.String()), " ")
			m := strings.TrimSpace(marked.String())
			if !bold {
				m = ""
			}
			return p, m
		case html.TextToken:
			t := string(z.Text())
			plain.WriteString(t)
			marked.WriteString(html.EscapeString(t))
		case html.StartTagToken:
			if name, _ := z.TagName(); string(name) == "b" {
				marked.WriteString("<b>")
				open++
				bold = true
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "b" && open > 0 {
				marked.WriteString("</b>")
				open--
			}
		}
	}
}

type kiwixSuggestion struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	Path  string `json:"path"`
}

// Suggest returns title suggestions from one book or from every book in a language, plus a full_text suggestion
// when a book has a full-text index.
func (s *Service) Suggest(ctx context.Context, q SuggestQuery) ([]Suggestion, error) {
	q.Q = strings.TrimSpace(q.Q)
	if q.Limit == 0 {
		q.Limit = 10
	}
	var errs []problem.FieldError
	if n := len([]rune(q.Q)); n < 1 || n > 200 {
		errs = append(errs, problem.FieldError{Pointer: "/q", Message: "q must be 1 to 200 characters"})
	}
	if q.Lang != "" && !langTag.MatchString(q.Lang) {
		errs = append(errs, problem.FieldError{Pointer: "/lang", Message: "lang must be a BCP 47 tag"})
	}
	if q.Limit < 1 || q.Limit > 20 {
		errs = append(errs, problem.FieldError{Pointer: "/limit", Message: "must be 1..20"})
	}
	if len(errs) > 0 {
		return nil, problem.InvalidParams("Invalid suggestion request", errs...)
	}
	vs, err := s.ready(ctx)
	if err != nil {
		return nil, err
	}
	var targets []view
	lang := ""
	if q.Book != "" {
		i := slices.IndexFunc(vs, func(v view) bool { return v.b.id == q.Book })
		if i < 0 {
			return nil, problem.NotFound("No book " + q.Book)
		}
		targets = []view{vs[i]}
	} else {
		lang = pickLang(vs, q.Lang, q.AcceptLanguage)
		for _, v := range vs {
			if primaryLang(v.lang) == primaryLang(lang) {
				targets = append(targets, v)
			}
		}
	}
	out := []Suggestion{}
	if len(targets) == 0 {
		return out, nil
	}
	var ft *view
	for i := range targets {
		if targets[i].b.info.FullText {
			ft = &targets[i]
			break
		}
	}
	articles := q.Limit
	if ft != nil && articles > 1 {
		articles--
	}
	lists := make([][]kiwixSuggestion, len(targets))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	failed := make([]error, len(targets))
	for i, t := range targets {
		g.Go(func() error {
			vals := url.Values{"content": {t.b.id}, "term": {q.Q}, "count": {strconv.Itoa(articles)}}
			body, err := s.get(gctx, RootPath+"/suggest?"+vals.Encode(), 1<<20)
			if err == nil {
				err = json.Unmarshal(body, &lists[i])
			}
			failed[i] = err
			return nil
		})
	}
	_ = g.Wait()
	ok := 0
	for _, err := range failed {
		if err == nil {
			ok++
		} else if ctx.Err() == nil {
			s.log.Warn("kiwix suggest failed", "err", err)
		}
	}
	if ok == 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, unavailable("service_down", "kiwix-serve is not answering")
	}
	seen := map[string]bool{}
	for rank := 0; len(out) < articles; rank++ {
		more := false
		for i, l := range lists {
			if rank >= len(l) {
				continue
			}
			more = true
			k := l[rank]
			if k.Kind != "path" || k.Path == "" || len(out) >= articles {
				continue
			}
			u := RootPath + "/content/" + targets[i].b.id + "/" + escapePath(k.Path)
			if seen[u] {
				continue
			}
			seen[u] = true
			title := k.Value
			if title == "" {
				title = k.Path
			}
			out = append(out, Suggestion{Kind: "article", BookID: targets[i].b.id, BookTitle: targets[i].b.info.Title, Title: title, URL: u})
		}
		if !more {
			break
		}
	}
	if ft != nil && len(out) < q.Limit {
		route := "/#/library/search?q=" + url.QueryEscape(q.Q)
		if q.Book != "" {
			route += "&books=" + url.QueryEscape(ft.b.id)
		} else {
			route += "&lang=" + url.QueryEscape(lang)
		}
		out = append(out, Suggestion{Kind: "full_text", BookID: ft.b.id, BookTitle: ft.b.info.Title, Title: q.Q, URL: route})
	}
	return out, nil
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// ParseContentURL splits a library page URL (/library/content/<book>/<path>, as in search hits and suggestions)
// into its book id and unescaped path.
func ParseContentURL(u string) (bookID, path string, ok bool) {
	if pu, err := url.Parse(u); err == nil {
		u = pu.EscapedPath()
	}
	rest, ok := strings.CutPrefix(u, RootPath+"/content/")
	if !ok {
		return "", "", false
	}
	bookID, path, _ = strings.Cut(rest, "/")
	if p, err := url.PathUnescape(path); err == nil {
		path = p
	}
	return bookID, path, bookID != "" && path != ""
}

// ErrNotText is returned by ArticleText for pages that aren't HTML or plain text.
var ErrNotText = errors.New("kiwix: not a text page")

// ArticleText returns a page's title and its text without markup, for Ask's read_article tool. path is unescaped,
// relative to the book (as returned by ParseContentURL).
func (s *Service) ArticleText(ctx context.Context, bookID, path string) (title, text string, err error) {
	s.mu.Lock()
	_, ok := s.byID[bookID]
	s.mu.Unlock()
	if !ok {
		return "", "", fmt.Errorf("kiwix: book %s: %w", bookID, core.ErrNotFound)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+RootPath+"/raw/"+bookID+"/content/"+escapePath(strings.TrimPrefix(path, "/")), nil)
	if err != nil {
		return "", "", err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("kiwix: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return "", "", fmt.Errorf("kiwix: %s/%s: %w", bookID, path, core.ErrNotFound)
	case resp.StatusCode != http.StatusOK:
		return "", "", fmt.Errorf("kiwix: %s/%s: %s", bookID, path, resp.Status)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	body := io.LimitReader(resp.Body, 8<<20)
	switch {
	case strings.HasPrefix(ct, "text/html"), strings.HasPrefix(ct, "application/xhtml"):
		title, text = htmlText(body)
		return title, text, nil
	case strings.HasPrefix(ct, "text/"):
		b, err := io.ReadAll(body)
		return "", string(b), err
	}
	return "", "", fmt.Errorf("%w (%s)", ErrNotText, ct)
}

var (
	skipTags  = map[string]bool{"script": true, "style": true, "noscript": true, "template": true, "svg": true, "head": true, "button": true, "select": true, "iframe": true, "object": true}
	blockTags = map[string]bool{
		"p": true, "div": true, "br": true, "li": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true,
		"h6": true, "tr": true, "table": true, "section": true, "article": true, "pre": true, "blockquote": true,
		"dd": true, "dt": true, "ul": true, "ol": true, "dl": true, "hr": true, "figcaption": true, "header": true,
		"footer": true, "main": true, "caption": true, "details": true, "summary": true, "figure": true,
	}
	manyNewlines = regexp.MustCompile(`\n{3,}`)
)

// htmlText extracts a page's title and readable text.
func htmlText(r io.Reader) (string, string) {
	z := html.NewTokenizer(r)
	var title, h1, buf strings.Builder
	skip, inTitle, inH1 := 0, false, false
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			t := strings.Join(strings.Fields(title.String()), " ")
			if t == "" {
				t = strings.Join(strings.Fields(h1.String()), " ")
			}
			return t, cleanText(buf.String())
		case html.TextToken:
			txt := string(z.Text())
			if inTitle {
				title.WriteString(txt)
			}
			if skip > 0 {
				continue
			}
			if inH1 {
				h1.WriteString(txt)
			}
			buf.WriteString(txt)
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := string(name)
			switch {
			case tag == "title":
				inTitle = tt == html.StartTagToken
			case skipTags[tag] && tt == html.StartTagToken:
				skip++
			case tag == "h1":
				inH1 = true
			}
			if blockTags[tag] && skip == 0 {
				buf.WriteByte('\n')
			}
			if (tag == "td" || tag == "th") && skip == 0 {
				buf.WriteByte('\t')
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			switch {
			case tag == "title":
				inTitle = false
			case skipTags[tag] && skip > 0:
				skip--
			case tag == "h1":
				inH1 = false
			}
			if blockTags[tag] && skip == 0 {
				buf.WriteByte('\n')
			}
		}
	}
}

func cleanText(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.Join(strings.Fields(l), " ")
	}
	return strings.TrimSpace(manyNewlines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}
