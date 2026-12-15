package kiwix

import (
	"net/http"
	"slices"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Categories are the manifest categories a book filter accepts.
var Categories = []string{
	"reference", "medical", "survival", "food-agriculture", "repair-diy", "education", "books", "computing",
	"communications", "language", "maps", "ai", "media", "apps", "runtime",
}

// Handlers serve the portal's /library operations.
type Handlers struct{ s *Service }

// NewHandlers returns the portal handlers for s.
func NewHandlers(s *Service) *Handlers { return &Handlers{s: s} }

// Mount registers GET /library/books, /library/books/{book_id}, /library/search and /library/suggest under prefix
// (for example "/api/v1").
func (h *Handlers) Mount(mux *http.ServeMux, prefix string) {
	handle := func(path string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc("GET "+prefix+path, func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r); err != nil {
				api.Error(w, r, err)
			}
		})
	}
	handle("/library/books", h.books)
	handle("/library/books/{book_id}", h.book)
	handle("/library/search", h.search)
	handle("/library/suggest", h.suggest)
}

func (h *Handlers) books(w http.ResponseWriter, r *http.Request) error {
	qs := r.URL.Query()
	lang, category, q := qs.Get("lang"), qs.Get("category"), qs.Get("q")
	var errs []problem.FieldError
	if lang != "" && !langTag.MatchString(lang) {
		errs = append(errs, problem.FieldError{Pointer: "/lang", Message: "lang must be a BCP 47 tag"})
	}
	if category != "" && !slices.Contains(Categories, category) {
		errs = append(errs, problem.FieldError{Pointer: "/category", Message: "unknown category"})
	}
	if len([]rune(q)) > 200 {
		errs = append(errs, problem.FieldError{Pointer: "/q", Message: "at most 200 characters"})
	}
	if len(errs) > 0 {
		return problem.InvalidParams("Invalid parameters", errs...)
	}
	books, langs, err := h.s.Books(r.Context(), lang, category, q)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"books": books, "languages": langs})
	return nil
}

func (h *Handlers) book(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("book_id")
	if !bookIDPattern.MatchString(id) {
		return problem.NotFound("No book " + id)
	}
	b, err := h.s.Book(r.Context(), id)
	if err != nil {
		return err
	}
	api.OK(w, b)
	return nil
}

func (h *Handlers) search(w http.ResponseWriter, r *http.Request) error {
	limit, err := api.IntParam(r, "limit", 20, 1, 100)
	if err != nil {
		return err
	}
	offset, err := api.IntParam(r, "offset", 0, 0, 10000)
	if err != nil {
		return err
	}
	qs := r.URL.Query()
	var books []string
	for _, v := range qs["books"] {
		for id := range strings.SplitSeq(v, ",") {
			if id = strings.TrimSpace(id); id != "" {
				books = append(books, id)
			}
		}
	}
	res, err := h.s.Search(r.Context(), SearchQuery{
		Q: qs.Get("q"), Books: books, Lang: qs.Get("lang"), AcceptLanguage: r.Header.Get("Accept-Language"),
		Limit: limit, Offset: offset,
	})
	if err != nil {
		return err
	}
	api.OK(w, res)
	return nil
}

func (h *Handlers) suggest(w http.ResponseWriter, r *http.Request) error {
	limit, err := api.IntParam(r, "limit", 10, 1, 20)
	if err != nil {
		return err
	}
	qs := r.URL.Query()
	out, err := h.s.Suggest(r.Context(), SuggestQuery{
		Q: qs.Get("q"), Book: qs.Get("book"), Lang: qs.Get("lang"), AcceptLanguage: r.Header.Get("Accept-Language"),
		Limit: limit,
	})
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"suggestions": out})
	return nil
}
