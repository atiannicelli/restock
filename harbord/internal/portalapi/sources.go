package portalapi

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

type source struct {
	StoreID          string           `json:"store_id"`
	SupplyID         string           `json:"supply_id"`
	Title            string           `json:"title"`
	Summary          *string          `json:"summary"`
	Category         string           `json:"category"`
	Section          *string          `json:"section"`
	Publisher        *string          `json:"publisher"`
	Homepage         *string          `json:"homepage"`
	Variant          string           `json:"variant"`
	VariantTitle     *string          `json:"variant_title"`
	Region           *string          `json:"region"`
	Version          *string          `json:"version"`
	Bytes            int64            `json:"bytes"`
	State            string           `json:"state"`
	Freshness        string           `json:"freshness"`
	LastCheckedAt    *time.Time       `json:"last_checked_at"`
	LastResuppliedAt *time.Time       `json:"last_resupplied_at"`
	Licence          manifest.Licence `json:"licence"`
	Attribution      string           `json:"attribution"`
	URL              *string          `json:"url"`
	SourceCode       *sourceCode      `json:"source_code,omitempty"`
}

type sourceCode struct {
	URL          string  `json:"url"`
	ArchiveURL   *string `json:"archive_url"`
	ArchiveBytes *int64  `json:"archive_bytes"`
}

func isSourceFile(it *manifest.Supply, name string) bool {
	return it.SourceCode != nil && strings.HasPrefix(name, manifest.SourceDir+"/")
}

// sourceCodeOf links a copyleft item's source code for the stowed version, and the local copy when one was stowed.
func (s *Server) sourceCodeOf(e *model.StoreEntry, it *manifest.Supply) *sourceCode {
	if it.SourceCode == nil || e.Version == nil {
		return nil
	}
	out := &sourceCode{URL: it.SourceCode.URLFor(*e.Version)}
	dir, ok := s.entryDir(e)
	if !ok || e.State == model.StoreOffline {
		return out
	}
	for _, name := range e.Internal.Files {
		if !isSourceFile(it, name) {
			continue
		}
		fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		u := "/files/" + e.ID + "/" + escapePath(name)
		n := fi.Size()
		out.ArchiveURL, out.ArchiveBytes = &u, &n
		break
	}
	return out
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func categoryRank(id string) int {
	for i, c := range manifest.Categories {
		if c.ID == id {
			return i
		}
	}
	return len(manifest.Categories)
}

func (s *Server) sources(w http.ResponseWriter, r *http.Request) error {
	all, err := s.served(r.Context())
	if err != nil {
		return err
	}
	out := []source{}
	for _, sv := range all {
		e, it := sv.entry, sv.item
		src := source{
			StoreID:          e.ID,
			SupplyID:         e.SupplyID,
			Title:            e.Title,
			Summary:          nonEmpty(it.Summary),
			Category:         it.Category,
			Publisher:        nonEmpty(it.Publisher),
			Homepage:         nonEmpty(it.Homepage),
			Variant:          e.Variant,
			Version:          e.Version,
			State:            servingState(e),
			Freshness:        e.Freshness,
			LastCheckedAt:    utcPtr(e.LastCheckedAt),
			LastResuppliedAt: utcPtr(e.LastResuppliedAt),
			Licence:          it.Licence,
			Attribution:      it.Attribution,
			URL:              e.PortalPath,
			SourceCode:       s.sourceCodeOf(e, it),
		}
		if src.Freshness == "" {
			src.Freshness = "unknown"
		}
		if sec := it.Serve.Section; sec != "" && sec != "none" {
			src.Section = &sec
		}
		if v, err := it.Variant(e.Variant); err == nil && v != nil {
			src.VariantTitle = nonEmpty(v.Title)
		}
		if reg, ok := e.Params.Region(); ok {
			src.Region = nonEmpty(reg.Name)
		}
		if e.Bytes != nil {
			src.Bytes = *e.Bytes
		}
		out = append(out, src)
	}
	sort.SliceStable(out, func(a, b int) bool {
		ra, rb := categoryRank(out[a].Category), categoryRank(out[b].Category)
		if ra != rb {
			return ra < rb
		}
		return out[a].Title < out[b].Title
	})
	return jsonOK(w, r, map[string]any{"sources": out})
}
