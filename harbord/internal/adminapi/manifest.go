package adminapi

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifestsvc"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

// AvailablePhases are the manifest phases this harbord can stow. Items from other phases are listed as coming later,
// unless harbord already ships their serving backend (manifest.ShippedServices).
var AvailablePhases = map[string]bool{"mvp": true}

func available(it *manifest.Supply) bool {
	return AvailablePhases[it.Phase] || manifest.ServiceShipped(it)
}

func (s *Server) manifestInfo(w http.ResponseWriter, r *http.Request) error {
	api.OK(w, s.d.Manifest.Info())
	return nil
}

func (s *Server) manifestSync(w http.ResponseWriter, r *http.Request) error {
	api.OK(w, s.d.Manifest.Sync(r.Context()))
	return nil
}

type categoryInfo struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	ItemCount   int    `json:"item_count"`
}

func (s *Server) categories(w http.ResponseWriter, r *http.Request) error {
	counts := map[string]int{}
	for _, it := range s.d.Manifest.Store.Snapshot().Supplies() {
		if !it.Hidden {
			counts[it.Category]++
		}
	}
	out := make([]categoryInfo, 0, len(manifest.Categories))
	for _, c := range manifest.Categories {
		out = append(out, categoryInfo{ID: c.ID, Title: c.Title, Description: c.Description, ItemCount: counts[c.ID]})
	}
	api.OK(w, map[string]any{"categories": out})
	return nil
}

type modelFit struct {
	Variant  string `json:"variant"`
	RAMBytes int64  `json:"ram_bytes"`
	Fit      string `json:"fit"`
}

type itemStatus struct {
	Available         bool       `json:"available"`
	UnavailableReason *string    `json:"unavailable_reason"`
	StoreIDs          []string   `json:"store_ids"`
	Retired           bool       `json:"retired"`
	ModelFit          []modelFit `json:"model_fit,omitempty"`
}

type variantSummary struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Tier        string `json:"tier"`
	ApproxBytes int64  `json:"approx_bytes"`
	RAMBytes    int64  `json:"ram_bytes,omitempty"`
}

type licenceSummary struct {
	SPDX   string `json:"spdx"`
	Name   string `json:"name"`
	Review bool   `json:"review"`
}

type itemSummary struct {
	ID             string           `json:"id"`
	Title          string           `json:"title"`
	Summary        string           `json:"summary"`
	Category       string           `json:"category"`
	Phase          string           `json:"phase"`
	Hidden         bool             `json:"hidden"`
	Tags           []string         `json:"tags,omitempty"`
	Languages      []string         `json:"languages,omitempty"`
	Publisher      string           `json:"publisher,omitempty"`
	DefaultVariant string           `json:"default_variant"`
	Variants       []variantSummary `json:"variants"`
	Licence        licenceSummary   `json:"licence"`
	HasParams      bool             `json:"has_params"`
	Requires       []string         `json:"requires,omitempty"`
	Custom         bool             `json:"custom"`
	Status         itemStatus       `json:"status"`
}

type itemDetail struct {
	Item   *manifest.Supply `json:"item"`
	Custom bool             `json:"custom"`
	Status itemStatus       `json:"status"`
}

func (s *Server) storeIDs(supplyID string) []string {
	if s.d.StoreIDs != nil {
		if ids := s.d.StoreIDs(supplyID); ids != nil {
			return ids
		}
	}
	return []string{}
}

func reason(r string) *string { return &r }

func (s *Server) status(it *manifest.Supply, retired bool) itemStatus {
	st := itemStatus{Available: true, StoreIDs: s.storeIDs(it.ID), Retired: retired}
	switch {
	case retired:
		st.Available, st.UnavailableReason = false, reason("retired")
	case !available(it):
		st.Available, st.UnavailableReason = false, reason("later_phase")
	case len(it.Credentials) > 0 && string(it.Credentials) != "null":
		st.Available, st.UnavailableReason = false, reason("credentials_required")
	}
	if it.Model != nil {
		budget := sysinfo.Budget()
		for _, v := range it.Variants {
			if v.RAMBytes > 0 {
				st.ModelFit = append(st.ModelFit, modelFit{Variant: v.ID, RAMBytes: v.RAMBytes, Fit: sysinfo.Fit(v.RAMBytes, budget)})
			}
		}
	}
	return st
}

func (s *Server) summary(it *manifest.Supply) itemSummary {
	out := itemSummary{
		ID: it.ID, Title: it.Title, Summary: it.Summary, Category: it.Category, Phase: it.Phase, Hidden: it.Hidden,
		Tags: it.Tags, Languages: it.Languages, Publisher: it.Publisher, DefaultVariant: it.DefaultVariant,
		Licence:   licenceSummary{SPDX: it.Licence.SPDX, Name: it.Licence.Name, Review: it.Licence.Review},
		HasParams: len(it.Params) > 0, Requires: it.Requires, Custom: it.IsCustom(), Status: s.status(it, false),
	}
	for _, v := range it.Variants {
		out.Variants = append(out.Variants, variantSummary{ID: v.ID, Title: v.Title, Tier: v.Tier, ApproxBytes: v.ApproxBytes, RAMBytes: v.RAMBytes})
	}
	return out
}

func (s *Server) listItems(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	category, phase := q.Get("category"), q.Get("phase")
	if phase != "" && phase != "mvp" && phase != "2" && phase != "3" {
		return problem.InvalidParams("phase must be mvp, 2 or 3.")
	}
	stowed, hasStowed := false, q.Has("stowed")
	if hasStowed {
		var err error
		if stowed, err = api.BoolParam(r, "stowed", false); err != nil {
			return err
		}
	}
	hidden, err := api.BoolParam(r, "include_hidden", false)
	if err != nil {
		return err
	}
	terms := strings.Fields(strings.ToLower(q.Get("q")))
	out := []itemSummary{}
	for _, it := range s.d.Manifest.Store.Snapshot().Supplies() {
		it := it
		if (it.Hidden && !hidden) || (category != "" && it.Category != category) || (phase != "" && it.Phase != phase) {
			continue
		}
		if !matches(&it, terms) {
			continue
		}
		sum := s.summary(&it)
		if hasStowed && (len(sum.Status.StoreIDs) > 0) != stowed {
			continue
		}
		out = append(out, sum)
	}
	order := map[string]int{}
	for i, c := range manifest.Categories {
		order[c.ID] = i
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return order[out[i].Category] < order[out[j].Category]
		}
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	api.OK(w, map[string]any{"items": out})
	return nil
}

func matches(it *manifest.Supply, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	hay := strings.ToLower(strings.Join([]string{it.ID, it.Title, it.Summary, it.Description, it.Publisher, strings.Join(it.Tags, " ")}, " "))
	for _, t := range terms {
		if !strings.Contains(hay, t) {
			return false
		}
	}
	return true
}

func (s *Server) item(id string) (*manifest.Supply, bool, error) {
	if it, ok := s.d.Manifest.Store.Snapshot().Supply(id); ok {
		return it, false, nil
	}
	if s.d.RetiredItem != nil {
		if it, ok := s.d.RetiredItem(id); ok {
			return it, true, nil
		}
	}
	return nil, false, problem.NotFound("No such supply.")
}

func (s *Server) getItem(w http.ResponseWriter, r *http.Request) error {
	it, retired, err := s.item(r.PathValue("supply_id"))
	if err != nil {
		return err
	}
	api.OK(w, itemDetail{Item: it, Custom: it.IsCustom(), Status: s.status(it, retired)})
	return nil
}

func (s *Server) resolveItem(w http.ResponseWriter, r *http.Request) error {
	it, _, err := s.item(r.PathValue("supply_id"))
	if err != nil {
		return err
	}
	var body struct {
		Variant string         `json:"variant"`
		Params  map[string]any `json:"params"`
	}
	if err := api.Decode(r, &body, true); err != nil {
		return err
	}
	if _, err := it.Variant(body.Variant); err != nil {
		return problem.InvalidParams("Unknown variant.", problem.FieldError{Pointer: "/variant", Message: err.Error()})
	}
	if s.d.Resolve == nil {
		return problem.NotImplemented()
	}
	res, err := s.d.Resolve(r.Context(), it, body.Variant, body.Params)
	if err != nil {
		return err
	}
	api.OK(w, res)
	return nil
}

type loadoutView struct {
	ID          string                  `json:"id"`
	Title       string                  `json:"title"`
	Summary     string                  `json:"summary"`
	Description string                  `json:"description,omitempty"`
	Phase       string                  `json:"phase"`
	DriveBytes  int64                   `json:"drive_bytes"`
	TargetBytes int64                   `json:"target_bytes"`
	ApproxBytes int64                   `json:"approx_bytes"`
	NeedsParams []string                `json:"needs_params,omitempty"`
	Items       []manifest.LoadoutEntry `json:"items"`
}

func loadoutOf(snap interface {
	Supply(string) (*manifest.Supply, bool)
}, k *manifest.Loadout) loadoutView {
	v := loadoutView{ID: k.ID, Title: k.Title, Summary: k.Summary, Description: k.Description, Phase: k.Phase,
		DriveBytes: k.DriveBytes, TargetBytes: k.TargetBytes, Items: k.Supplies}
	need := map[string]bool{}
	for _, e := range k.Supplies {
		if it, ok := snap.Supply(e.Supply); ok {
			if vr, err := it.Variant(e.Variant); err == nil {
				v.ApproxBytes += vr.ApproxBytes + it.SourceCode.StowedBytes()
			}
		}
		for name, val := range e.Params {
			if s, ok := val.(string); ok && s == "ask" && !need[name] {
				need[name] = true
				v.NeedsParams = append(v.NeedsParams, name)
			}
		}
	}
	sort.Strings(v.NeedsParams)
	if v.Items == nil {
		v.Items = []manifest.LoadoutEntry{}
	}
	return v
}

func (s *Server) listLoadouts(w http.ResponseWriter, r *http.Request) error {
	snap := s.d.Manifest.Store.Snapshot()
	out := []loadoutView{}
	for i := range snap.Loadouts() {
		out = append(out, loadoutOf(snap, &snap.Loadouts()[i]))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].DriveBytes != out[j].DriveBytes {
			return out[i].DriveBytes < out[j].DriveBytes
		}
		return out[i].ApproxBytes < out[j].ApproxBytes
	})
	api.OK(w, map[string]any{"loadouts": out})
	return nil
}

func (s *Server) getLoadout(w http.ResponseWriter, r *http.Request) error {
	snap := s.d.Manifest.Store.Snapshot()
	k, ok := snap.Loadout(r.PathValue("loadout_id"))
	if !ok {
		return problem.NotFound("No such loadout.")
	}
	api.OK(w, loadoutOf(snap, k))
	return nil
}

func (s *Server) listCustom(w http.ResponseWriter, r *http.Request) error {
	items, err := s.d.Manifest.Custom(r.Context())
	if err != nil {
		return err
	}
	out := make([]itemDetail, 0, len(items))
	for i := range items {
		out = append(out, itemDetail{Item: &items[i], Custom: true, Status: s.status(&items[i], false)})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Item.Title) < strings.ToLower(out[j].Item.Title) })
	api.OK(w, map[string]any{"items": out})
	return nil
}

func (s *Server) createCustom(w http.ResponseWriter, r *http.Request) error {
	var in manifestsvc.CustomInput
	if err := api.Decode(r, &in, false); err != nil {
		return err
	}
	it, err := s.d.Manifest.CreateCustom(r.Context(), in)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusCreated, itemDetail{Item: it, Custom: true, Status: s.status(it, false)})
	return nil
}

func (s *Server) updateCustom(w http.ResponseWriter, r *http.Request) error {
	var in manifestsvc.CustomInput
	if err := api.Decode(r, &in, false); err != nil {
		return err
	}
	it, err := s.d.Manifest.UpdateCustom(r.Context(), r.PathValue("supply_id"), in)
	if err != nil {
		return err
	}
	api.OK(w, itemDetail{Item: it, Custom: true, Status: s.status(it, false)})
	return nil
}

func (s *Server) deleteCustom(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("supply_id")
	if err := s.d.Manifest.DeleteCustom(r.Context(), id, len(s.storeIDs(id)) > 0); err != nil {
		return err
	}
	api.NoContent(w)
	return nil
}

var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

func (s *Server) regions(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	country, subtype := q.Get("country"), q.Get("subtype")
	if country != "" && !countryRe.MatchString(country) {
		return problem.InvalidParams("country must be an ISO 3166-1 alpha-2 code.")
	}
	if subtype != "" && subtype != "country" && subtype != "region" {
		return problem.InvalidParams("subtype must be country or region.")
	}
	limit, err := api.IntParam(r, "limit", 50, 1, 500)
	if err != nil {
		return err
	}
	needle := strings.ToLower(strings.TrimSpace(q.Get("q")))
	type hit struct {
		e    manifest.RegionEntry
		rank int
	}
	var hits []hit
	for _, e := range s.d.Manifest.Store.Snapshot().Regions {
		if (country != "" && e.Country != country) || (subtype != "" && e.Subtype != subtype) {
			continue
		}
		rank := 0
		if needle != "" {
			var ok bool
			if rank, ok = regionRank(e, needle); !ok {
				continue
			}
		}
		hits = append(hits, hit{e, rank})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.e.Subtype != b.e.Subtype {
			return a.e.Subtype == "country"
		}
		return a.e.Name < b.e.Name
	})
	out := make([]manifest.RegionEntry, 0, min(limit, len(hits)))
	for i := 0; i < len(hits) && i < limit; i++ {
		e := hits[i].e
		e.Geometry = nil
		out = append(out, e)
	}
	api.OK(w, map[string]any{"regions": out})
	return nil
}

// regionRank matches a lower-case query against a region's English or local name: an exact name (or id) ranks 0, a
// name prefix 1 and a word prefix inside the name 2.
func regionRank(e manifest.RegionEntry, needle string) (int, bool) {
	best, ok := 0, false
	for _, n := range []string{e.Name, e.LocalName} {
		n = strings.ToLower(n)
		switch {
		case n == "":
		case n == needle:
			return 0, true
		case strings.HasPrefix(n, needle):
			best, ok = 1, true
		case !ok:
			// The query may span words, so match it from the start of every word.
			prev := ' '
			for i, r := range n {
				word := unicode.IsLetter(r) || unicode.IsNumber(r)
				if word && !unicode.IsLetter(prev) && !unicode.IsNumber(prev) && strings.HasPrefix(n[i:], needle) {
					best, ok = 2, true
					break
				}
				prev = r
			}
		}
	}
	if strings.ToLower(e.ID) == needle {
		return 0, true
	}
	return best, ok
}
