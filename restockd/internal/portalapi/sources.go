package portalapi

import (
	"net/http"
	"sort"
	"time"

	"github.com/atiannicelli/restock/restockd/internal/catalog"
)

type source struct {
	StockID         string          `json:"stock_id"`
	ItemID          string          `json:"item_id"`
	Title           string          `json:"title"`
	Summary         *string         `json:"summary"`
	Category        string          `json:"category"`
	Section         *string         `json:"section"`
	Publisher       *string         `json:"publisher"`
	Homepage        *string         `json:"homepage"`
	Variant         string          `json:"variant"`
	VariantTitle    *string         `json:"variant_title"`
	Region          *string         `json:"region"`
	Version         *string         `json:"version"`
	Bytes           int64           `json:"bytes"`
	State           string          `json:"state"`
	Freshness       string          `json:"freshness"`
	LastCheckedAt   *time.Time      `json:"last_checked_at"`
	LastRestockedAt *time.Time      `json:"last_restocked_at"`
	Licence         catalog.Licence `json:"licence"`
	Attribution     string          `json:"attribution"`
	URL             *string         `json:"url"`
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func categoryRank(id string) int {
	for i, c := range catalog.Categories {
		if c.ID == id {
			return i
		}
	}
	return len(catalog.Categories)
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
			StockID:         e.ID,
			ItemID:          e.ItemID,
			Title:           e.Title,
			Summary:         nonEmpty(it.Summary),
			Category:        it.Category,
			Publisher:       nonEmpty(it.Publisher),
			Homepage:        nonEmpty(it.Homepage),
			Variant:         e.Variant,
			Version:         e.Version,
			State:           servingState(e),
			Freshness:       e.Freshness,
			LastCheckedAt:   utcPtr(e.LastCheckedAt),
			LastRestockedAt: utcPtr(e.LastRestockedAt),
			Licence:         it.Licence,
			Attribution:     it.Attribution,
			URL:             e.PortalPath,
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
