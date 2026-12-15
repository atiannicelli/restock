package portalapi

import (
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

var storeIDPattern = regexp.MustCompile(`^stk_[0-9A-HJKMNP-TV-Z]{26}$`)

// Per-file facts adapters record in a store entry's Meta, keyed "<prefix><file name>".
const (
	MetaFileTitle    = "file.title:"
	MetaFileLicence  = "file.licence:"
	MetaFileLanguage = "file.language:"
)

type fileEntry struct {
	ID        string            `json:"id"`
	StoreID   string            `json:"store_id"`
	SupplyID  string            `json:"supply_id"`
	Title     string            `json:"title"`
	Filename  string            `json:"filename"`
	URL       string            `json:"url"`
	Bytes     int64             `json:"bytes"`
	MediaType string            `json:"media_type"`
	Category  string            `json:"category"`
	Tags      []string          `json:"tags,omitempty"`
	Language  *string           `json:"language"`
	Licence   *manifest.Licence `json:"licence"`
	UpdatedAt *time.Time        `json:"updated_at"`
}

type collection struct {
	StoreID   string `json:"store_id"`
	SupplyID  string `json:"supply_id"`
	Title     string `json:"title"`
	Category  string `json:"category"`
	FileCount int    `json:"file_count"`
	Bytes     int64  `json:"bytes"`
}

// FilePath maps a /files/{store_id}/{rel} request to the file on disk, for the gateway. It only serves files the
// store entry lists, so nothing else on the dock is reachable.
func (s *Server) FilePath(r *http.Request, storeID, rel string) (string, bool) {
	all, err := s.served(r.Context())
	if err != nil {
		return "", false
	}
	rel = path.Clean("/" + rel)[1:]
	for _, sv := range all {
		if sv.entry.ID != storeID || sv.item.Serve.Service != "files" || sv.entry.State == model.StoreOffline {
			continue
		}
		dir, ok := s.entryDir(sv.entry)
		if !ok {
			return "", false
		}
		for _, f := range sv.entry.Internal.Files {
			if f == rel {
				return filepath.Join(dir, filepath.FromSlash(f)), true
			}
		}
	}
	return "", false
}

func (s *Server) entryDir(e *model.StoreEntry) (string, bool) {
	if s.d.DockRoot == nil || e.Internal.Path == "" {
		return "", false
	}
	root, ok := s.d.DockRoot(e.DockID)
	if !ok {
		return "", false
	}
	return filepath.Join(root, filepath.FromSlash(e.Internal.Path)), true
}

func (s *Server) files(w http.ResponseWriter, r *http.Request) error {
	qs := r.URL.Query()
	storeID, category := qs.Get("store_id"), qs.Get("category")
	text := strings.ToLower(strings.TrimSpace(qs.Get("q")))
	var errs []problem.FieldError
	if storeID != "" && !storeIDPattern.MatchString(storeID) {
		errs = append(errs, problem.FieldError{Pointer: "/store_id", Message: "not a store id"})
	}
	if category != "" && !validCategory(category) {
		errs = append(errs, problem.FieldError{Pointer: "/category", Message: "unknown category"})
	}
	if len([]rune(qs.Get("q"))) > 200 {
		errs = append(errs, problem.FieldError{Pointer: "/q", Message: "q is limited to 200 characters"})
	}
	if len(errs) > 0 {
		return problem.InvalidParams("invalid file list parameters", errs...)
	}
	limit, err := api.IntParam(r, "limit", 20, 1, 100)
	if err != nil {
		return err
	}
	offset, err := api.IntParam(r, "offset", 0, 0, 10000)
	if err != nil {
		return err
	}

	all, err := s.served(r.Context())
	if err != nil {
		return err
	}
	var entries []served
	online := 0
	for _, sv := range all {
		if sv.item.Serve.Service != "files" {
			continue
		}
		entries = append(entries, sv)
		if sv.entry.State != model.StoreOffline {
			online++
		}
	}
	if len(entries) == 0 {
		return SectionUnavailable("files", "not_stowed")
	}
	if online == 0 {
		return SectionUnavailable("files", "dock_offline")
	}

	collections := []collection{}
	matches := []fileEntry{}
	for _, sv := range entries {
		e, it := sv.entry, sv.item
		if e.State == model.StoreOffline || (storeID != "" && e.ID != storeID) ||
			(category != "" && it.Category != category) {
			continue
		}
		dir, ok := s.entryDir(e)
		if !ok {
			continue
		}
		col := collection{StoreID: e.ID, SupplyID: e.SupplyID, Title: e.Title, Category: it.Category}
		var list []fileEntry
		for _, name := range e.Internal.Files {
			if isSourceFile(it, name) {
				continue
			}
			fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name)))
			if err != nil || fi.IsDir() {
				continue
			}
			f := s.fileEntry(e, it, name, fi.Size())
			col.FileCount++
			col.Bytes += f.Bytes
			if text != "" && !strings.Contains(strings.ToLower(f.Title), text) &&
				!strings.Contains(strings.ToLower(f.Filename), text) {
				continue
			}
			list = append(list, f)
		}
		sort.SliceStable(list, func(a, b int) bool { return strings.ToLower(list[a].Title) < strings.ToLower(list[b].Title) })
		matches = append(matches, list...)
		collections = append(collections, col)
	}
	total := len(matches)
	page := []fileEntry{}
	if offset < total {
		end := min(offset+limit, total)
		page = matches[offset:end]
	}
	var next *int
	if offset+len(page) < total {
		n := offset + len(page)
		next = &n
	}
	return jsonOK(w, r, map[string]any{
		"collections": collections,
		"files":       page,
		"total":       total,
		"offset":      offset,
		"next_offset": next,
	})
}

func (s *Server) fileEntry(e *model.StoreEntry, it *manifest.Supply, name string, size int64) fileEntry {
	meta := e.Internal.Meta
	base := path.Base(name)
	f := fileEntry{
		ID:        e.ID + "/" + name,
		StoreID:   e.ID,
		SupplyID:  e.SupplyID,
		Title:     meta[MetaFileTitle+name],
		Filename:  base,
		URL:       "/files/" + e.ID + "/" + escapePath(name),
		Bytes:     size,
		MediaType: mediaType(base),
		Category:  it.Category,
		Tags:      it.Tags,
		UpdatedAt: utcPtr(e.LastResuppliedAt),
	}
	if f.Title == "" {
		f.Title = titleFromFilename(base)
	}
	if lang := meta[MetaFileLanguage+name]; lang != "" {
		f.Language = &lang
	} else if len(it.Languages) == 1 {
		f.Language = &it.Languages[0]
	}
	lic := it.Licence
	if spdx := meta[MetaFileLicence+name]; spdx != "" {
		lic = manifest.Licence{SPDX: spdx, Name: spdx, URL: it.Licence.URL}
	}
	lic.Varies, lic.Review, lic.Notes = false, false, ""
	if lic.SPDX != "" {
		f.Licence = &lic
	}
	return f
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func mediaType(name string) string {
	t := mime.TypeByExtension(strings.ToLower(path.Ext(name)))
	if t == "" {
		return "application/octet-stream"
	}
	t, _, _ = strings.Cut(t, ";")
	return strings.TrimSpace(t)
}

// titleFromFilename turns "college-physics-2e.pdf" into "College physics 2e".
func titleFromFilename(name string) string {
	stem := strings.TrimSuffix(name, path.Ext(name))
	stem = strings.Join(strings.FieldsFunc(stem, func(r rune) bool { return r == '-' || r == '_' || r == '.' }), " ")
	if stem == "" {
		return name
	}
	r := []rune(stem)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func validCategory(c string) bool {
	for _, ci := range manifest.Categories {
		if ci.ID == c {
			return true
		}
	}
	return false
}
