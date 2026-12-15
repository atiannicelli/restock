package portalapi

import (
	"context"
	"net/http"
	"sort"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

type sectionDef struct {
	id, title, phase string
	// ships is set on a section of a later phase that is already built.
	ships bool
}

var sectionDefs = []sectionDef{
	{"library", "Library", "mvp", false},
	{"maps", "Maps", "mvp", false},
	{"ask", "Ask", "mvp", false},
	{"files", "Files", "mvp", false},
	{"learn", "Learn", "2", false},
	{"media", "Media", "2", true},
	{"photos", "Photos", "3", true},
	{"apps", "Apps", "2", false},
	{"tools", "Tools", "2", false},
	{"sources", "Sources", "mvp", false},
}

type section struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Available bool    `json:"available"`
	Reason    *string `json:"reason"`
	Path      string  `json:"path"`
	ItemCount int     `json:"item_count"`
	Phase     string  `json:"phase"`
}

// served pairs a serving stock entry with its catalog item.
type served struct {
	entry *model.StockEntry
	item  *catalog.Item
}

func (s *Server) item(id string) (*catalog.Item, bool) {
	if snap := s.d.Catalog(); snap != nil {
		if it, ok := snap.Item(id); ok {
			return it, true
		}
	}
	return nil, false
}

// served returns the serving stock entries (ready, updating or offline) with their catalog items.
func (s *Server) served(ctx context.Context) ([]served, error) {
	entries, err := s.d.Stock(ctx)
	if err != nil {
		return nil, err
	}
	var out []served
	for i := range entries {
		e := &entries[i]
		if !serving(e) {
			continue
		}
		it, ok := s.item(e.ItemID)
		if !ok {
			continue
		}
		out = append(out, served{e, it})
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].entry.Title < out[b].entry.Title })
	return out, nil
}

// Section reports whether a section can serve, and why not. Handlers of other packages can use it to return
// SectionUnavailable consistently with GET /sections.
func (s *Server) Section(ctx context.Context, id string) (available bool, reason string, err error) {
	all, err := s.served(ctx)
	if err != nil {
		return false, "", err
	}
	sec := s.section(ctx, id, all)
	if sec.Reason != nil {
		return sec.Available, *sec.Reason, nil
	}
	return sec.Available, "", nil
}

func (s *Server) section(ctx context.Context, id string, all []served) section {
	var def sectionDef
	for _, d := range sectionDefs {
		if d.id == id {
			def = d
		}
	}
	sec := section{ID: def.id, Title: def.title, Path: "/#/" + def.id, Phase: def.phase}
	if def.phase != "mvp" && !def.ships {
		sec.Reason = ptr("coming_later")
		return sec
	}
	var in []model.StockEntry
	online := 0
	for _, sv := range all {
		if id != "sources" && sv.item.Serve.Section != id {
			continue
		}
		in = append(in, *sv.entry)
		if sv.entry.State != model.StockOffline {
			online++
		}
	}
	sec.ItemCount = len(in)
	switch {
	case len(in) == 0:
		sec.Reason = ptr("not_stocked")
	case id == "sources":
		sec.Available = true
	case online == 0:
		sec.Reason = ptr("volume_offline")
	default:
		sec.Available = true
		if hook := s.d.Sections[id]; hook != nil {
			var onlineEntries []model.StockEntry
			for _, e := range in {
				if e.State != model.StockOffline {
					onlineEntries = append(onlineEntries, e)
				}
			}
			ok, reason := hook(ctx, onlineEntries)
			if !ok {
				if reason == "" {
					reason = "service_down"
				}
				sec.Available, sec.Reason = false, &reason
			}
		}
	}
	return sec
}

func (s *Server) sections(w http.ResponseWriter, r *http.Request) error {
	all, err := s.served(r.Context())
	if err != nil {
		return err
	}
	out := make([]section, 0, len(sectionDefs))
	for _, d := range sectionDefs {
		out = append(out, s.section(r.Context(), d.id, all))
	}
	return jsonOK(w, r, map[string]any{"sections": out})
}

func ptr[T any](v T) *T { return &v }
