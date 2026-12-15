package stowplan

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"sort"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

// Stale reasons (stow plan.stale event).
const (
	StaleStore     = "store_changed"
	StaleFreeSpace = "free_space_changed"
	StaleManifest  = "manifest_changed"
	StaleDock      = "dock_changed"
)

const gb = 1_000_000_000

// resolve sizes every add and change of a stow plan generation, then fills in its figures and marks it ready.
func (p *StowPlanner) resolve(id string, gen int) {
	ctx := p.background()
	d, err := p.load(ctx, id)
	if err != nil || d.Internal.Gen != gen {
		return
	}
	w, err := p.world(ctx)
	if err != nil {
		p.fail(id, gen, err)
		return
	}
	sizes := map[string]*sized{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, c := range d.Changes {
		it, params, ok := w.target(c)
		if !ok {
			continue
		}
		wg.Add(1)
		go func(cid, variant string) {
			defer wg.Done()
			s := p.size(ctx, it, variant, params, false)
			mu.Lock()
			sizes[cid] = s
			mu.Unlock()
		}(c.ChangeID, c.Variant)
	}
	wg.Wait()

	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	d, err = p.load(ctx, id)
	if err != nil || d.Internal.Gen != gen || d.Status != model.StowPlanResolving {
		return
	}
	if w, err = p.world(ctx); err != nil {
		p.log.Error("stow plan resolve", "stow_plan", id, "err", err)
		return
	}
	d.Internal.Sizes = sizes
	d.Status = model.StowPlanReady
	d.UpdatedAt = p.now()
	p.fill(w, d)
	if err := p.save(ctx, d); err != nil {
		p.log.Error("stow plan save", "stow_plan", id, "err", err)
		return
	}
	p.publish(events.StowPlanUpdated, d.StowPlan)
}

func (p *StowPlanner) fail(id string, gen int, cause error) {
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	ctx := p.background()
	d, err := p.load(ctx, id)
	if err != nil || d.Internal.Gen != gen {
		return
	}
	p.log.Error("stow plan resolve failed", "stow_plan", id, "err", cause)
	d.Status, d.UpdatedAt = model.StowPlanFailed, p.now()
	if p.save(ctx, d) == nil {
		p.publish(events.StowPlanUpdated, d.StowPlan)
	}
}

// target is the supply and params an add or change will fetch.
func (w *world) target(c model.PlannedChange) (*manifest.Supply, model.Params, bool) {
	switch c.Change.Op {
	case "add":
		it := w.item(c.SupplyID)
		return it, c.Change.Params, it != nil
	case "change":
		e := w.byID[c.Change.StoreID]
		it := w.item(c.SupplyID)
		if e == nil || it == nil {
			return nil, nil, false
		}
		if c.Change.Params != nil {
			return it, c.Change.Params, true
		}
		return it, e.Params, true
	}
	return nil, nil, false
}

// resolution fills one change's sizes from its resolved (or pending) size.
func (w *world) resolution(c *model.PlannedChange, s *sized, pending bool) model.Resolution {
	r := model.Resolution{State: "not_needed"}
	switch c.Change.Op {
	case "remove", "move":
		if e := w.byID[c.Change.StoreID]; e != nil {
			r.StoredBytes = w.entryStored(e)
			r.DeltaStoredBytes = r.StoredBytes
			if c.Change.Op == "remove" {
				r.DeltaStoredBytes = -r.StoredBytes
			}
		}
		return r
	}
	it, _, ok := w.target(*c)
	if !ok {
		return model.Resolution{State: "failed"}
	}
	if s == nil {
		s = fallback(it, c.Variant, nil)
		s.Fallback = false
		r.State = "pending"
		if !pending {
			r.State = "failed"
		}
	} else {
		r.State = "resolved"
		if s.Fail != "" {
			r.State = "failed"
			fb := fallback(it, c.Variant, nil)
			r.Error, r.Fallback = s.Err, true
			s = &sized{Download: fb.Download, Accuracy: fb.Accuracy}
		}
		r.Version, r.Fallback = s.Version, r.Fallback || s.Fallback
		if s.Fallback {
			r.Version = nil
			r.Error = s.Err
		}
	}
	r.DownloadBytes = s.Download
	r.StoredBytes = it.Size.Stored(s.Download)
	r.TransientBytes = it.Size.Transient(s.Download)
	r.Accuracy = s.Accuracy
	r.DeltaStoredBytes = r.StoredBytes
	if c.Change.Op == "change" {
		if e := w.byID[c.Change.StoreID]; e != nil && e.DockID == c.DockID {
			r.DeltaStoredBytes -= w.entryStored(e)
		}
	}
	if v, err := it.Variant(c.Variant); err == nil && it.Model != nil && v.RAMBytes > 0 {
		r.RAMBytes = model.Ptr(v.RAMBytes)
	}
	return r
}

// footprints lays every store entry and planned change out per dock, before and after the stow plan.
func (w *world) footprints(changes []model.PlannedChange) map[string][]Footprint {
	out := map[string][]Footprint{}
	touched := map[string]*model.PlannedChange{}
	for i := range changes {
		if id := changes[i].Change.StoreID; id != "" {
			touched[id] = &changes[i]
		}
	}
	for i := range w.entries {
		e := &w.entries[i]
		stored := w.entryStored(e)
		f := Footprint{StoreID: e.ID, Category: e.Category, StoredBefore: stored, StoredAfter: stored, Transient: w.entryTransient(e)}
		c := touched[e.ID]
		if c == nil {
			out[e.DockID] = append(out[e.DockID], f)
			continue
		}
		f.ChangeID = c.ChangeID
		r := c.Resolution
		switch c.Change.Op {
		case "remove":
			f.StoredAfter, f.Transient = 0, 0
		case "move":
			if c.DockID != e.DockID {
				out[c.DockID] = append(out[c.DockID], Footprint{StoreID: e.ID, ChangeID: c.ChangeID, Category: e.Category,
					StoredAfter: stored, Transient: f.Transient})
				f.StoredAfter, f.Transient = 0, 0
			}
		case "change":
			if c.DockID != e.DockID {
				out[c.DockID] = append(out[c.DockID], Footprint{StoreID: e.ID, ChangeID: c.ChangeID, Category: e.Category,
					StoredAfter: r.StoredBytes, Transient: r.TransientBytes})
				f.StoredAfter, f.Transient = 0, 0
			} else {
				f.StoredAfter = r.StoredBytes
				f.Transient = ReplacementTransient(stored, r.StoredBytes, r.TransientBytes)
			}
		}
		out[e.DockID] = append(out[e.DockID], f)
	}
	for _, c := range changes {
		if c.Change.Op == "add" && c.DockID != "" {
			out[c.DockID] = append(out[c.DockID], Footprint{ChangeID: c.ChangeID, Category: c.Category,
				StoredAfter: c.Resolution.StoredBytes, Transient: c.Resolution.TransientBytes})
		}
	}
	return out
}

func (w *world) input(v *model.Dock) DockInput {
	return DockInput{ID: v.ID, Name: v.Name, CapacityBytes: v.CapacityBytes, FreeBytes: v.FreeBytes,
		StoresUsedBytes: w.used(v.ID), ReserveBytes: w.reserve(v)}
}

func before(fps []Footprint) []Footprint {
	out := make([]Footprint, 0, len(fps))
	for _, f := range fps {
		if f.StoredBefore == 0 && f.ChangeID != "" {
			continue
		}
		f.StoredAfter = f.StoredBefore
		out = append(out, f)
	}
	return out
}

// dockEval is one dock's figures with what the stow plan does to it.
type dockEval struct {
	vol       *model.Dock
	stowPlan  model.DockPlan
	increased bool
}

// fill recomputes every derived field of a stow plan from the world and the sizes resolved so far.
func (p *StowPlanner) fill(w *world, d *stowPlanDoc) {
	pl := &d.StowPlan
	resolving := pl.Status == model.StowPlanResolving
	if resolving {
		d.Internal.Sizes = nil
	}
	pl.Docks, pl.Categories, pl.Models, pl.Totals = nil, nil, nil, model.StowPlanTotals{}
	pl.Blockers, pl.Warnings, pl.Suggestions = nil, nil, nil
	for i := range pl.Changes {
		c := &pl.Changes[i]
		c.Resolution = w.resolution(c, d.Internal.Sizes[c.ChangeID], resolving)
	}
	d.Internal.Basis = w.basis()

	fps := w.footprints(pl.Changes)
	touched := map[string]bool{}
	for _, c := range pl.Changes {
		touched[c.DockID] = true
		if e := w.byID[c.Change.StoreID]; e != nil {
			touched[e.DockID] = true
		}
	}
	cats := map[string]*model.CategoryBytes{}
	var evals []*dockEval
	for i := range w.vols {
		v := &w.vols[i]
		if !v.Adopted && !touched[v.ID] {
			continue
		}
		in := w.input(v)
		vp := Figures(in, fps[v.ID])
		for _, c := range vp.ByCategory {
			t := cats[c.Category]
			if t == nil {
				t = &model.CategoryBytes{Category: c.Category}
				cats[c.Category] = t
			}
			t.Bytes += c.Bytes
			t.Count += c.Count
		}
		pl.Totals.StoredAfterBytes += vp.SteadyBytes + vp.OverheadBytes
		if touched[v.ID] {
			was := Figures(in, before(fps[v.ID]))
			evals = append(evals, &dockEval{vol: v, stowPlan: vp, increased: Need(vp) > Need(was)})
			pl.Docks = append(pl.Docks, vp)
		}
	}
	pl.Categories = SortCategories(cats)

	p.issues(w, pl, evals)
	p.models(w, pl)
	p.totals(w, pl)

	pl.Fit = Unknown
	if !resolving {
		fit, any := Green, false
		for _, e := range evals {
			if e.increased {
				fit, any = Worse(fit, e.stowPlan.Fit), true
			}
		}
		if !any {
			for _, e := range evals {
				f := e.stowPlan.Fit
				if f == Red {
					f = Amber
				}
				fit = Worse(fit, f)
			}
		}
		pl.Fit = fit
		p.suggest(w, pl, evals)
	}
	pl.Acknowledgement = acknowledgement(pl)
	normalise(pl)
}

func issue(code, msg string, overridable bool, volID, changeID string) model.StowPlanIssue {
	return model.StowPlanIssue{Code: code, Message: msg, Overridable: overridable, DockID: volID, ChangeID: changeID}
}

func (p *StowPlanner) issues(w *world, pl *model.StowPlan, evals []*dockEval) {
	for _, e := range evals {
		vp := e.stowPlan
		if !e.increased {
			continue
		}
		switch vp.Fit {
		case Red:
			pl.Blockers = append(pl.Blockers, issue("dock_full",
				fmt.Sprintf("%s needs %s more space than it has.", vp.Name, FormatBytes(-vp.HeadroomBytes)), true, vp.DockID, ""))
		case Amber:
			pl.Warnings = append(pl.Warnings, issue("dock_tight",
				fmt.Sprintf("%s will have only %s to spare.", vp.Name, FormatBytes(vp.HeadroomBytes)), false, vp.DockID, ""))
		}
	}

	removing := map[string]bool{}
	for _, c := range pl.Changes {
		if c.Change.Op == "remove" {
			removing[c.Change.StoreID] = true
		}
	}
	type ident struct{ item, params string }
	seen := map[ident]bool{}
	for i := range w.entries {
		e := &w.entries[i]
		if !removing[e.ID] {
			seen[ident{e.SupplyID, paramsKey(e.Params)}] = true
		}
	}
	modelsVol := w.modelsVolAfter(pl.Changes)
	for _, c := range pl.Changes {
		it := w.item(c.SupplyID)
		vol := w.volByID[c.DockID]
		if c.Change.Op != "remove" {
			if !usable(vol) {
				name := c.DockID
				if vol != nil {
					name = vol.Name
				}
				pl.Blockers = append(pl.Blockers, issue("dock_offline",
					fmt.Sprintf("%s can't go on %s: the dock isn't connected or can't be written to.", c.Title, name), false, c.DockID, c.ChangeID))
			}
			if c.Change.Op == "move" {
				if e := w.byID[c.Change.StoreID]; e != nil && !usable(w.volByID[e.DockID]) {
					pl.Blockers = append(pl.Blockers, issue("dock_offline",
						fmt.Sprintf("%s can't be moved while its dock is disconnected.", c.Title), false, e.DockID, c.ChangeID))
				}
			}
		}
		if c.Change.Op == "add" {
			if it != nil && !p.cfg.Available(it) {
				pl.Blockers = append(pl.Blockers, issue("item_not_available",
					fmt.Sprintf("%s isn't available in this version of Snug Harbor.", c.Title), false, "", c.ChangeID))
			}
			k := ident{c.SupplyID, paramsKey(c.Change.Params)}
			if seen[k] {
				pl.Blockers = append(pl.Blockers, issue("duplicate_entry",
					fmt.Sprintf("%s is already in your store list.", c.Title), false, "", c.ChangeID))
			}
			seen[k] = true
		}
		if it != nil && it.Model != nil && c.Change.Op != "remove" && modelsVol != "" && c.DockID != modelsVol {
			name := modelsVol
			if v := w.volByID[modelsVol]; v != nil {
				name = v.Name
			}
			pl.Blockers = append(pl.Blockers, issue("models_split",
				fmt.Sprintf("All AI models live on one dock. Put %s on %s, or move every model.", c.Title, name), false, c.DockID, c.ChangeID))
		}
		switch errCode(c.Resolution.Error) {
		case "credentials_required":
			pl.Blockers = append(pl.Blockers, issue("credentials_required", c.Resolution.Error.Detail, false, "", c.ChangeID))
		case "resolve_failed":
			pl.Blockers = append(pl.Blockers, issue("resolve_failed", c.Resolution.Error.Detail, false, "", c.ChangeID))
		}
		if c.Change.Op == "add" || c.Change.Op == "change" {
			if c.Resolution.State == "resolved" && c.Resolution.Accuracy == "estimate" {
				msg := fmt.Sprintf("The size of %s is an estimate.", c.Title)
				if c.Resolution.Fallback {
					msg = fmt.Sprintf("Couldn't measure %s, so its size is the manifest's estimate.", c.Title)
				}
				pl.Warnings = append(pl.Warnings, issue("size_estimate", msg, false, c.DockID, c.ChangeID))
			}
			if c.LicenceReview {
				pl.Warnings = append(pl.Warnings, issue("licence_review",
					fmt.Sprintf("The licence of %s is still under review.", c.Title), false, "", c.ChangeID))
			}
		}
		if it != nil && c.Change.Op != "remove" && vol != nil && !vol.Fast && (it.Model != nil || it.Storage.Prefer == "fast") {
			pl.Warnings = append(pl.Warnings, issue("slow_dock",
				fmt.Sprintf("%s runs best from a fast dock; %s may be slow.", c.Title, vol.Name), false, c.DockID, c.ChangeID))
		}
	}
}

func errCode(p *model.Problem) string {
	if p == nil {
		return ""
	}
	return p.Code
}

func paramsKey(p model.Params) string {
	if r, ok := p.Region(); ok && r.ID != "" {
		c := model.Params{}
		for k, v := range p {
			c[k] = v
		}
		c["region"] = r.ID
		return canonical(c)
	}
	if len(p) == 0 {
		return "{}"
	}
	return canonical(p)
}

// modelsVolAfter is the dock every model must be on: where the models are (after moves), else where the first
// planned model goes.
func (w *world) modelsVolAfter(changes []model.PlannedChange) string {
	for _, c := range changes {
		if it := w.item(c.SupplyID); it != nil && it.Model != nil && c.Change.Op == "move" {
			return c.DockID
		}
	}
	for i := range w.entries {
		if it := w.item(w.entries[i].SupplyID); it != nil && it.Model != nil {
			return w.entries[i].DockID
		}
	}
	for _, c := range changes {
		if it := w.item(c.SupplyID); it != nil && it.Model != nil && c.Change.Op == "add" {
			return c.DockID
		}
	}
	return ""
}

func (p *StowPlanner) models(w *world, pl *model.StowPlan) {
	var budget int64 = -1
	for _, c := range pl.Changes {
		if c.Change.Op != "add" && c.Change.Op != "change" {
			continue
		}
		it := w.item(c.SupplyID)
		if it == nil || it.Model == nil {
			continue
		}
		v, err := it.Variant(c.Variant)
		if err != nil || v.RAMBytes <= 0 {
			continue
		}
		if budget < 0 {
			budget = p.cfg.GPUBudget()
		}
		m := model.StowPlanModel{ChangeID: c.ChangeID, SupplyID: it.ID, Variant: v.ID, RAMBytes: v.RAMBytes, GPUBudgetBytes: budget,
			Fit: ModelFit(v.RAMBytes, budget)}
		pl.Models = append(pl.Models, m)
		switch m.Fit {
		case sysinfo.TooLarge:
			pl.Blockers = append(pl.Blockers, issue("model_too_large",
				fmt.Sprintf("%s needs %s of memory; this Mac can give models about %s.", c.Title, FormatBytes(v.RAMBytes), FormatBytes(budget)),
				true, "", c.ChangeID))
		case sysinfo.Tight:
			pl.Warnings = append(pl.Warnings, issue("model_tight",
				fmt.Sprintf("%s will barely fit in memory and may run slowly.", c.Title), false, "", c.ChangeID))
		}
	}
}

func (p *StowPlanner) totals(w *world, pl *model.StowPlan) {
	t := &pl.Totals
	for _, c := range pl.Changes {
		t.StoredDeltaBytes += c.Resolution.DeltaStoredBytes
		if c.Change.Op == "add" || c.Change.Op == "change" {
			t.DownloadBytes += c.Resolution.DownloadBytes
			if c.Resolution.Accuracy == "estimate" {
				t.HasEstimates = true
			}
		}
	}
	t.BandwidthSource = "unknown"
	t.BandwidthBps, t.EstimatedSeconds = nil, nil
	bps := p.cfg.Bandwidth()
	if bps > 0 {
		if lim := w.settings.Downloads.BandwidthLimitBps; lim != nil && *lim > 0 && *lim < bps {
			bps = *lim
		}
		t.BandwidthSource = "measured"
		t.BandwidthBps = model.Ptr(bps)
		t.EstimatedSeconds = EstimateSeconds(t.DownloadBytes, bps)
	}
}

func acknowledgement(pl *model.StowPlan) model.Acknowledgement {
	a := model.Acknowledgement{Reasons: []string{}}
	if pl.Fit == Red {
		a.Reasons = append(a.Reasons, "override_storage")
	}
	for _, b := range pl.Blockers {
		if b.Code == "model_too_large" {
			a.Reasons = append(a.Reasons, "override_model")
			break
		}
	}
	for _, c := range pl.Changes {
		if c.LicenceReview && (c.Change.Op == "add" || c.Change.Op == "change") {
			a.Reasons = append(a.Reasons, "licence_review")
			break
		}
	}
	a.Required = len(a.Reasons) > 0
	if a.Required {
		a.Text = map[string]string{"override_storage": AckStorage, "override_model": AckModel, "licence_review": AckLicence}[a.Reasons[0]]
	}
	return a
}

// suggest offers changes that make a red dock or a too-large model fit.
func (p *StowPlanner) suggest(w *world, pl *model.StowPlan, evals []*dockEval) {
	add := func(s model.Suggestion) {
		h := fnv.New64a()
		h.Write([]byte(s.Kind + canonical(s.Change)))
		s.ID = fmt.Sprintf("sug_%x", h.Sum64())
		for _, x := range pl.Suggestions {
			if x.ID == s.ID {
				return
			}
		}
		pl.Suggestions = append(pl.Suggestions, s)
	}
	onlyBlocker := func(volID, changeID string) bool {
		for _, b := range pl.Blockers {
			if (volID == "" || b.DockID != volID) && (changeID == "" || b.ChangeID != changeID) {
				return false
			}
		}
		return true
	}
	headroom := map[string]int64{}
	for _, e := range evals {
		headroom[e.stowPlan.DockID] = e.stowPlan.HeadroomBytes
	}
	for _, e := range evals {
		vp := e.stowPlan
		if !e.increased || vp.Fit != Red {
			continue
		}
		resolves := func(saves int64) bool { return vp.HeadroomBytes+saves >= 0 && onlyBlocker(vp.DockID, "") }
		var mine []model.PlannedChange
		for _, c := range pl.Changes {
			if c.DockID == vp.DockID && (c.Change.Op == "add" || c.Change.Op == "change") {
				mine = append(mine, c)
			}
		}
		sort.SliceStable(mine, func(i, j int) bool { return mine[i].Resolution.StoredBytes > mine[j].Resolution.StoredBytes })
		for _, c := range mine {
			it := w.item(c.SupplyID)
			if it == nil {
				continue
			}
			if sv, saves := smaller(it, c.Variant, c.Resolution.StoredBytes+c.Resolution.TransientBytes); sv != nil {
				ch := c.Change
				ch.Variant = sv.ID
				add(model.Suggestion{Kind: smallerKind(it, c.Variant, sv.ID), Title: fmt.Sprintf("Use %s (%s) instead of %s", it.Title, sv.Title, variantTitle(it, c.Variant)),
					SavesBytes: saves, DockID: vp.DockID, Change: ch, ReplacesChangeID: model.Ptr(c.ChangeID), Resolves: resolves(saves)})
			}
			if c.Change.Op == "add" && it.Model == nil {
				need := c.Resolution.StoredBytes + c.Resolution.TransientBytes
				best, room := "", int64(0)
				for _, o := range evals {
					if o.vol.ID != vp.DockID && usable(o.vol) && o.stowPlan.HeadroomBytes > room {
						best, room = o.vol.ID, o.stowPlan.HeadroomBytes
					}
				}
				for i := range w.vols {
					o := &w.vols[i]
					if _, ok := headroom[o.ID]; ok || !usable(o) {
						continue
					}
					if r := Figures(w.input(o), w.footprints(nil)[o.ID]).HeadroomBytes; r > room {
						best, room = o.ID, r
					}
				}
				if best != "" && room >= need {
					ch := c.Change
					ch.DockID = best
					add(model.Suggestion{Kind: "move_dock", Title: fmt.Sprintf("Put %s on %s instead", c.Title, w.volByID[best].Name),
						SavesBytes: c.Resolution.StoredBytes, DockID: vp.DockID, Change: ch, ReplacesChangeID: model.Ptr(c.ChangeID),
						Resolves: resolves(c.Resolution.StoredBytes)})
				}
			}
		}
		planned := map[string]bool{}
		for _, c := range pl.Changes {
			planned[c.Change.StoreID] = true
		}
		var cands []*model.StoreEntry
		for i := range w.entries {
			en := &w.entries[i]
			if en.DockID == vp.DockID && !planned[en.ID] && en.Category != RuntimeCategory && en.Bytes != nil && *en.Bytes > 0 {
				cands = append(cands, en)
			}
		}
		sort.SliceStable(cands, func(i, j int) bool { return *cands[i].Bytes > *cands[j].Bytes })
		for i, en := range cands {
			if i == 3 {
				break
			}
			add(model.Suggestion{Kind: "remove", Title: fmt.Sprintf("Remove %s to free %s", en.Title, FormatBytes(*en.Bytes)),
				SavesBytes: *en.Bytes, DockID: vp.DockID, Change: model.StowPlanChange{Op: "remove", StoreID: en.ID},
				Resolves: resolves(*en.Bytes)})
		}
	}
	budget := int64(-1)
	for _, m := range pl.Models {
		if m.Fit != sysinfo.TooLarge {
			continue
		}
		budget = m.GPUBudgetBytes
		var c *model.PlannedChange
		for i := range pl.Changes {
			if pl.Changes[i].ChangeID == m.ChangeID {
				c = &pl.Changes[i]
			}
		}
		it := w.item(m.SupplyID)
		if c == nil || it == nil {
			continue
		}
		var best *manifest.Variant
		for i := range it.Variants {
			v := &it.Variants[i]
			if v.RAMBytes > 0 && ModelFit(v.RAMBytes, budget) != sysinfo.TooLarge && (best == nil || v.RAMBytes > best.RAMBytes) {
				best = v
			}
		}
		if best == nil {
			continue
		}
		var saves int64
		if cur, err := it.Variant(c.Variant); err == nil && cur.ApproxBytes > best.ApproxBytes {
			saves = cur.ApproxBytes - best.ApproxBytes
		}
		ch := c.Change
		ch.Variant = best.ID
		add(model.Suggestion{Kind: "smaller_model", Title: fmt.Sprintf("Use %s (%s) instead", it.Title, best.Title), SavesBytes: saves,
			DockID: c.DockID, Change: ch, ReplacesChangeID: model.Ptr(c.ChangeID), Resolves: onlyBlocker("", c.ChangeID)})
	}
}

// smaller is the next smaller variant of an item and the bytes it saves, scaled from the measured size.
func smaller(it *manifest.Supply, current string, measured int64) (*manifest.Variant, int64) {
	cur, err := it.Variant(current)
	if err != nil || cur.ApproxBytes <= 0 {
		return nil, 0
	}
	var best *manifest.Variant
	for i := range it.Variants {
		v := &it.Variants[i]
		if v.ApproxBytes < cur.ApproxBytes && (best == nil || v.ApproxBytes > best.ApproxBytes) {
			best = v
		}
	}
	if best == nil {
		return nil, 0
	}
	saves := measured - int64(float64(measured)*float64(best.ApproxBytes)/float64(cur.ApproxBytes))
	return best, saves
}

func variantTitle(it *manifest.Supply, id string) string {
	if v, err := it.Variant(id); err == nil && v.Title != "" {
		return v.Title
	}
	return id
}

// smallerKind names what a smaller variant gives up: map themes, zoom levels, model size or just the variant.
func smallerKind(it *manifest.Supply, from, to string) string {
	if it.Model != nil {
		return "smaller_model"
	}
	a, errA := it.ResolvedSource(from)
	b, errB := it.ResolvedSource(to)
	if errA == nil && errB == nil {
		var ma, mb map[string]any
		if json.Unmarshal(a, &ma) == nil && json.Unmarshal(b, &mb) == nil {
			if canonical(ma["themes"]) != canonical(mb["themes"]) {
				return "fewer_themes"
			}
			if canonical(ma["max_zoom"]) != canonical(mb["max_zoom"]) {
				return "lower_zoom"
			}
		}
	}
	return "smaller_variant"
}

// refreshStale expires an old stow plan, or marks a ready stow plan stale when what it was computed against changed.
func (p *StowPlanner) refreshStale(ctx context.Context, id string) (bool, error) {
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	d, err := p.load(ctx, id)
	if err != nil {
		return false, err
	}
	switch d.Status {
	case model.StowPlanResolving, model.StowPlanReady, model.StowPlanStale, model.StowPlanFailed:
		if d.ExpiresAt != nil && !p.cfg.Now().Before(*d.ExpiresAt) {
			d.Status, d.ExpiresAt, d.UpdatedAt = model.StowPlanDiscarded, nil, p.now()
			d.Internal.Gen++
			if err := p.save(ctx, d); err != nil {
				return false, err
			}
			p.publish(events.StowPlanUpdated, d.StowPlan)
			return true, nil
		}
	}
	if d.Status != model.StowPlanReady {
		return false, nil
	}
	w, err := p.world(ctx)
	if err != nil {
		return false, err
	}
	reason := staleReason(d.Internal.Basis, w.basis(), &d.StowPlan)
	if reason == "" {
		return false, nil
	}
	d.Status, d.UpdatedAt = model.StowPlanStale, p.now()
	if err := p.save(ctx, d); err != nil {
		return false, err
	}
	p.publish(events.StowPlanStale, map[string]string{"stow_plan_id": d.ID, "reason": reason})
	return true, nil
}

// staleReason compares what a stow plan was computed against with now. Free space must move by more than 1 GB or 1% of
// the dock to count, so ordinary disk churn doesn't invalidate stow plans.
func staleReason(was, now basis, pl *model.StowPlan) string {
	if was.Manifest != now.Manifest {
		return StaleManifest
	}
	if was.Stores != now.Stores {
		return StaleStore
	}
	for _, vp := range pl.Docks {
		a, okA := was.Docks[vp.DockID]
		b, okB := now.Docks[vp.DockID]
		if okA != okB || a.State != b.State {
			return StaleDock
		}
		tol := max(int64(gb), vp.CapacityBytes/100)
		if d := (b.Free + b.Used) - (a.Free + a.Used); d > tol || d < -tol {
			return StaleFreeSpace
		}
	}
	return ""
}

// Run keeps stow plans current until ctx ends: it marks stow plans stale when stow, docks or the manifest change, expires old
// stow plans and purges discarded ones after a week.
func (p *StowPlanner) Run(ctx context.Context) {
	p.mu.Lock()
	p.bg = ctx
	p.mu.Unlock()
	// Stow plans that were resolving when the daemon stopped resolve again.
	if pending, err := store.List[stowPlanDoc](ctx, p.cfg.DB, store.KindStowPlan, store.Query{
		Where: "json_extract(data, '$.status') = 'resolving'"}); err == nil {
		for _, d := range pending {
			go p.resolve(d.ID, d.Internal.Gen)
		}
	}
	var ch <-chan events.Event
	if p.cfg.Bus != nil {
		c, _, _, cancel := p.cfg.Bus.Subscribe([]string{events.StoreUpdated, events.StoreRemoved, events.ManifestUpdated, events.DockChanged}, 0)
		defer cancel()
		ch = c
	}
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-p.kick:
		case <-ch:
		}
		p.Sweep(ctx)
	}
}

// Sweep checks every open stow plan once for staleness and expiry and purges old discarded stow plans.
func (p *StowPlanner) Sweep(ctx context.Context) {
	open, err := store.List[model.StowPlan](ctx, p.cfg.DB, store.KindStowPlan, store.Query{
		Where: "json_extract(data, '$.status') IN ('resolving', 'ready', 'stale', 'failed')"})
	if err != nil {
		p.log.Error("stow plan sweep", "err", err)
		return
	}
	for _, pl := range open {
		if _, err := p.refreshStale(ctx, pl.ID); err != nil {
			p.log.Warn("stow plan staleness check", "stow_plan", pl.ID, "err", err)
		}
	}
	old, err := store.List[model.StowPlan](ctx, p.cfg.DB, store.KindStowPlan, store.Query{
		Where: "json_extract(data, '$.status') = 'discarded' AND json_extract(data, '$.updated_at') < ?",
		Args:  []any{p.cfg.Now().UTC().Add(-7 * 24 * time.Hour).Format(time.RFC3339)}})
	if err == nil {
		for _, pl := range old {
			_ = p.cfg.DB.Delete(ctx, store.KindStowPlan, pl.ID)
		}
	}
}
