package preflight

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"sort"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

// Stale reasons (plan.stale event).
const (
	StaleStock     = "stock_changed"
	StaleFreeSpace = "free_space_changed"
	StaleCatalog   = "catalog_changed"
	StaleVolume    = "volume_changed"
)

const gb = 1_000_000_000

// resolve sizes every add and change of a plan generation, then fills in its figures and marks it ready.
func (p *Planner) resolve(id string, gen int) {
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
	if err != nil || d.Internal.Gen != gen || d.Status != model.PlanResolving {
		return
	}
	if w, err = p.world(ctx); err != nil {
		p.log.Error("plan resolve", "plan", id, "err", err)
		return
	}
	d.Internal.Sizes = sizes
	d.Status = model.PlanReady
	d.UpdatedAt = p.now()
	p.fill(w, d)
	if err := p.save(ctx, d); err != nil {
		p.log.Error("plan save", "plan", id, "err", err)
		return
	}
	p.publish(events.PlanUpdated, d.Plan)
}

func (p *Planner) fail(id string, gen int, cause error) {
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	ctx := p.background()
	d, err := p.load(ctx, id)
	if err != nil || d.Internal.Gen != gen {
		return
	}
	p.log.Error("plan resolve failed", "plan", id, "err", cause)
	d.Status, d.UpdatedAt = model.PlanFailed, p.now()
	if p.save(ctx, d) == nil {
		p.publish(events.PlanUpdated, d.Plan)
	}
}

// target is the catalog item and params an add or change will fetch.
func (w *world) target(c model.PlannedChange) (*catalog.Item, model.Params, bool) {
	switch c.Change.Op {
	case "add":
		it := w.item(c.ItemID)
		return it, c.Change.Params, it != nil
	case "change":
		e := w.byID[c.Change.StockID]
		it := w.item(c.ItemID)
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
		if e := w.byID[c.Change.StockID]; e != nil {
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
		if e := w.byID[c.Change.StockID]; e != nil && e.VolumeID == c.VolumeID {
			r.DeltaStoredBytes -= w.entryStored(e)
		}
	}
	if v, err := it.Variant(c.Variant); err == nil && it.Model != nil && v.RAMBytes > 0 {
		r.RAMBytes = model.Ptr(v.RAMBytes)
	}
	return r
}

// footprints lays every stock entry and planned change out per volume, before and after the plan.
func (w *world) footprints(changes []model.PlannedChange) map[string][]Footprint {
	out := map[string][]Footprint{}
	touched := map[string]*model.PlannedChange{}
	for i := range changes {
		if id := changes[i].Change.StockID; id != "" {
			touched[id] = &changes[i]
		}
	}
	for i := range w.entries {
		e := &w.entries[i]
		stored := w.entryStored(e)
		f := Footprint{StockID: e.ID, Category: e.Category, StoredBefore: stored, StoredAfter: stored, Transient: w.entryTransient(e)}
		c := touched[e.ID]
		if c == nil {
			out[e.VolumeID] = append(out[e.VolumeID], f)
			continue
		}
		f.ChangeID = c.ChangeID
		r := c.Resolution
		switch c.Change.Op {
		case "remove":
			f.StoredAfter, f.Transient = 0, 0
		case "move":
			if c.VolumeID != e.VolumeID {
				out[c.VolumeID] = append(out[c.VolumeID], Footprint{StockID: e.ID, ChangeID: c.ChangeID, Category: e.Category,
					StoredAfter: stored, Transient: f.Transient})
				f.StoredAfter, f.Transient = 0, 0
			}
		case "change":
			if c.VolumeID != e.VolumeID {
				out[c.VolumeID] = append(out[c.VolumeID], Footprint{StockID: e.ID, ChangeID: c.ChangeID, Category: e.Category,
					StoredAfter: r.StoredBytes, Transient: r.TransientBytes})
				f.StoredAfter, f.Transient = 0, 0
			} else {
				f.StoredAfter = r.StoredBytes
				f.Transient = ReplacementTransient(stored, r.StoredBytes, r.TransientBytes)
			}
		}
		out[e.VolumeID] = append(out[e.VolumeID], f)
	}
	for _, c := range changes {
		if c.Change.Op == "add" && c.VolumeID != "" {
			out[c.VolumeID] = append(out[c.VolumeID], Footprint{ChangeID: c.ChangeID, Category: c.Category,
				StoredAfter: c.Resolution.StoredBytes, Transient: c.Resolution.TransientBytes})
		}
	}
	return out
}

func (w *world) input(v *model.Volume) VolumeInput {
	return VolumeInput{ID: v.ID, Name: v.Name, CapacityBytes: v.CapacityBytes, FreeBytes: v.FreeBytes,
		RestockUsedBytes: w.used(v.ID), ReserveBytes: w.reserve(v)}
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

// volumeEval is one volume's figures with what the plan does to it.
type volumeEval struct {
	vol       *model.Volume
	plan      model.VolumePlan
	increased bool
}

// fill recomputes every derived field of a plan from the world and the sizes resolved so far.
func (p *Planner) fill(w *world, d *planDoc) {
	pl := &d.Plan
	resolving := pl.Status == model.PlanResolving
	if resolving {
		d.Internal.Sizes = nil
	}
	pl.Volumes, pl.Categories, pl.Models, pl.Totals = nil, nil, nil, model.PlanTotals{}
	pl.Blockers, pl.Warnings, pl.Suggestions = nil, nil, nil
	for i := range pl.Changes {
		c := &pl.Changes[i]
		c.Resolution = w.resolution(c, d.Internal.Sizes[c.ChangeID], resolving)
	}
	d.Internal.Basis = w.basis()

	fps := w.footprints(pl.Changes)
	touched := map[string]bool{}
	for _, c := range pl.Changes {
		touched[c.VolumeID] = true
		if e := w.byID[c.Change.StockID]; e != nil {
			touched[e.VolumeID] = true
		}
	}
	cats := map[string]*model.CategoryBytes{}
	var evals []*volumeEval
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
			evals = append(evals, &volumeEval{vol: v, plan: vp, increased: Need(vp) > Need(was)})
			pl.Volumes = append(pl.Volumes, vp)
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
				fit, any = Worse(fit, e.plan.Fit), true
			}
		}
		if !any {
			for _, e := range evals {
				f := e.plan.Fit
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

func issue(code, msg string, overridable bool, volID, changeID string) model.PlanIssue {
	return model.PlanIssue{Code: code, Message: msg, Overridable: overridable, VolumeID: volID, ChangeID: changeID}
}

func (p *Planner) issues(w *world, pl *model.Plan, evals []*volumeEval) {
	for _, e := range evals {
		vp := e.plan
		if !e.increased {
			continue
		}
		switch vp.Fit {
		case Red:
			pl.Blockers = append(pl.Blockers, issue("volume_full",
				fmt.Sprintf("%s needs %s more space than it has.", vp.Name, FormatBytes(-vp.HeadroomBytes)), true, vp.VolumeID, ""))
		case Amber:
			pl.Warnings = append(pl.Warnings, issue("volume_tight",
				fmt.Sprintf("%s will have only %s to spare.", vp.Name, FormatBytes(vp.HeadroomBytes)), false, vp.VolumeID, ""))
		}
	}

	removing := map[string]bool{}
	for _, c := range pl.Changes {
		if c.Change.Op == "remove" {
			removing[c.Change.StockID] = true
		}
	}
	type ident struct{ item, params string }
	seen := map[ident]bool{}
	for i := range w.entries {
		e := &w.entries[i]
		if !removing[e.ID] {
			seen[ident{e.ItemID, paramsKey(e.Params)}] = true
		}
	}
	modelsVol := w.modelsVolAfter(pl.Changes)
	for _, c := range pl.Changes {
		it := w.item(c.ItemID)
		vol := w.volByID[c.VolumeID]
		if c.Change.Op != "remove" {
			if !usable(vol) {
				name := c.VolumeID
				if vol != nil {
					name = vol.Name
				}
				pl.Blockers = append(pl.Blockers, issue("volume_offline",
					fmt.Sprintf("%s can't go on %s: the volume isn't connected or can't be written to.", c.Title, name), false, c.VolumeID, c.ChangeID))
			}
			if c.Change.Op == "move" {
				if e := w.byID[c.Change.StockID]; e != nil && !usable(w.volByID[e.VolumeID]) {
					pl.Blockers = append(pl.Blockers, issue("volume_offline",
						fmt.Sprintf("%s can't be moved while its volume is disconnected.", c.Title), false, e.VolumeID, c.ChangeID))
				}
			}
		}
		if c.Change.Op == "add" {
			if it != nil && !p.cfg.Available(it) {
				pl.Blockers = append(pl.Blockers, issue("item_not_available",
					fmt.Sprintf("%s isn't available in this version of Snug Harbor.", c.Title), false, "", c.ChangeID))
			}
			k := ident{c.ItemID, paramsKey(c.Change.Params)}
			if seen[k] {
				pl.Blockers = append(pl.Blockers, issue("duplicate_entry",
					fmt.Sprintf("%s is already in your stock list.", c.Title), false, "", c.ChangeID))
			}
			seen[k] = true
		}
		if it != nil && it.Model != nil && c.Change.Op != "remove" && modelsVol != "" && c.VolumeID != modelsVol {
			name := modelsVol
			if v := w.volByID[modelsVol]; v != nil {
				name = v.Name
			}
			pl.Blockers = append(pl.Blockers, issue("models_split",
				fmt.Sprintf("All AI models live on one volume. Put %s on %s, or move every model.", c.Title, name), false, c.VolumeID, c.ChangeID))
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
					msg = fmt.Sprintf("Couldn't measure %s, so its size is the catalog's estimate.", c.Title)
				}
				pl.Warnings = append(pl.Warnings, issue("size_estimate", msg, false, c.VolumeID, c.ChangeID))
			}
			if c.LicenceReview {
				pl.Warnings = append(pl.Warnings, issue("licence_review",
					fmt.Sprintf("The licence of %s is still under review.", c.Title), false, "", c.ChangeID))
			}
		}
		if it != nil && c.Change.Op != "remove" && vol != nil && !vol.Fast && (it.Model != nil || it.Storage.Prefer == "fast") {
			pl.Warnings = append(pl.Warnings, issue("slow_volume",
				fmt.Sprintf("%s runs best from a fast volume; %s may be slow.", c.Title, vol.Name), false, c.VolumeID, c.ChangeID))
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

// modelsVolAfter is the volume every model must be on: where the models are (after moves), else where the first
// planned model goes.
func (w *world) modelsVolAfter(changes []model.PlannedChange) string {
	for _, c := range changes {
		if it := w.item(c.ItemID); it != nil && it.Model != nil && c.Change.Op == "move" {
			return c.VolumeID
		}
	}
	for i := range w.entries {
		if it := w.item(w.entries[i].ItemID); it != nil && it.Model != nil {
			return w.entries[i].VolumeID
		}
	}
	for _, c := range changes {
		if it := w.item(c.ItemID); it != nil && it.Model != nil && c.Change.Op == "add" {
			return c.VolumeID
		}
	}
	return ""
}

func (p *Planner) models(w *world, pl *model.Plan) {
	var budget int64 = -1
	for _, c := range pl.Changes {
		if c.Change.Op != "add" && c.Change.Op != "change" {
			continue
		}
		it := w.item(c.ItemID)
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
		m := model.PlanModel{ChangeID: c.ChangeID, ItemID: it.ID, Variant: v.ID, RAMBytes: v.RAMBytes, GPUBudgetBytes: budget,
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

func (p *Planner) totals(w *world, pl *model.Plan) {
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

func acknowledgement(pl *model.Plan) model.Acknowledgement {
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

// suggest offers changes that make a red volume or a too-large model fit.
func (p *Planner) suggest(w *world, pl *model.Plan, evals []*volumeEval) {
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
			if (volID == "" || b.VolumeID != volID) && (changeID == "" || b.ChangeID != changeID) {
				return false
			}
		}
		return true
	}
	headroom := map[string]int64{}
	for _, e := range evals {
		headroom[e.plan.VolumeID] = e.plan.HeadroomBytes
	}
	for _, e := range evals {
		vp := e.plan
		if !e.increased || vp.Fit != Red {
			continue
		}
		resolves := func(saves int64) bool { return vp.HeadroomBytes+saves >= 0 && onlyBlocker(vp.VolumeID, "") }
		var mine []model.PlannedChange
		for _, c := range pl.Changes {
			if c.VolumeID == vp.VolumeID && (c.Change.Op == "add" || c.Change.Op == "change") {
				mine = append(mine, c)
			}
		}
		sort.SliceStable(mine, func(i, j int) bool { return mine[i].Resolution.StoredBytes > mine[j].Resolution.StoredBytes })
		for _, c := range mine {
			it := w.item(c.ItemID)
			if it == nil {
				continue
			}
			if sv, saves := smaller(it, c.Variant, c.Resolution.StoredBytes+c.Resolution.TransientBytes); sv != nil {
				ch := c.Change
				ch.Variant = sv.ID
				add(model.Suggestion{Kind: smallerKind(it, c.Variant, sv.ID), Title: fmt.Sprintf("Use %s (%s) instead of %s", it.Title, sv.Title, variantTitle(it, c.Variant)),
					SavesBytes: saves, VolumeID: vp.VolumeID, Change: ch, ReplacesChangeID: model.Ptr(c.ChangeID), Resolves: resolves(saves)})
			}
			if c.Change.Op == "add" && it.Model == nil {
				need := c.Resolution.StoredBytes + c.Resolution.TransientBytes
				best, room := "", int64(0)
				for _, o := range evals {
					if o.vol.ID != vp.VolumeID && usable(o.vol) && o.plan.HeadroomBytes > room {
						best, room = o.vol.ID, o.plan.HeadroomBytes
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
					ch.VolumeID = best
					add(model.Suggestion{Kind: "move_volume", Title: fmt.Sprintf("Put %s on %s instead", c.Title, w.volByID[best].Name),
						SavesBytes: c.Resolution.StoredBytes, VolumeID: vp.VolumeID, Change: ch, ReplacesChangeID: model.Ptr(c.ChangeID),
						Resolves: resolves(c.Resolution.StoredBytes)})
				}
			}
		}
		planned := map[string]bool{}
		for _, c := range pl.Changes {
			planned[c.Change.StockID] = true
		}
		var cands []*model.StockEntry
		for i := range w.entries {
			en := &w.entries[i]
			if en.VolumeID == vp.VolumeID && !planned[en.ID] && en.Category != RuntimeCategory && en.Bytes != nil && *en.Bytes > 0 {
				cands = append(cands, en)
			}
		}
		sort.SliceStable(cands, func(i, j int) bool { return *cands[i].Bytes > *cands[j].Bytes })
		for i, en := range cands {
			if i == 3 {
				break
			}
			add(model.Suggestion{Kind: "remove", Title: fmt.Sprintf("Remove %s to free %s", en.Title, FormatBytes(*en.Bytes)),
				SavesBytes: *en.Bytes, VolumeID: vp.VolumeID, Change: model.PlanChange{Op: "remove", StockID: en.ID},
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
		it := w.item(m.ItemID)
		if c == nil || it == nil {
			continue
		}
		var best *catalog.Variant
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
			VolumeID: c.VolumeID, Change: ch, ReplacesChangeID: model.Ptr(c.ChangeID), Resolves: onlyBlocker("", c.ChangeID)})
	}
}

// smaller is the next smaller variant of an item and the bytes it saves, scaled from the measured size.
func smaller(it *catalog.Item, current string, measured int64) (*catalog.Variant, int64) {
	cur, err := it.Variant(current)
	if err != nil || cur.ApproxBytes <= 0 {
		return nil, 0
	}
	var best *catalog.Variant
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

func variantTitle(it *catalog.Item, id string) string {
	if v, err := it.Variant(id); err == nil && v.Title != "" {
		return v.Title
	}
	return id
}

// smallerKind names what a smaller variant gives up: map themes, zoom levels, model size or just the variant.
func smallerKind(it *catalog.Item, from, to string) string {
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

// refreshStale expires an old plan, or marks a ready plan stale when what it was computed against changed.
func (p *Planner) refreshStale(ctx context.Context, id string) (bool, error) {
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	d, err := p.load(ctx, id)
	if err != nil {
		return false, err
	}
	switch d.Status {
	case model.PlanResolving, model.PlanReady, model.PlanStale, model.PlanFailed:
		if d.ExpiresAt != nil && !p.cfg.Now().Before(*d.ExpiresAt) {
			d.Status, d.ExpiresAt, d.UpdatedAt = model.PlanDiscarded, nil, p.now()
			d.Internal.Gen++
			if err := p.save(ctx, d); err != nil {
				return false, err
			}
			p.publish(events.PlanUpdated, d.Plan)
			return true, nil
		}
	}
	if d.Status != model.PlanReady {
		return false, nil
	}
	w, err := p.world(ctx)
	if err != nil {
		return false, err
	}
	reason := staleReason(d.Internal.Basis, w.basis(), &d.Plan)
	if reason == "" {
		return false, nil
	}
	d.Status, d.UpdatedAt = model.PlanStale, p.now()
	if err := p.save(ctx, d); err != nil {
		return false, err
	}
	p.publish(events.PlanStale, map[string]string{"plan_id": d.ID, "reason": reason})
	return true, nil
}

// staleReason compares what a plan was computed against with now. Free space must move by more than 1 GB or 1% of
// the volume to count, so ordinary disk churn doesn't invalidate plans.
func staleReason(was, now basis, pl *model.Plan) string {
	if was.Catalog != now.Catalog {
		return StaleCatalog
	}
	if was.Stock != now.Stock {
		return StaleStock
	}
	for _, vp := range pl.Volumes {
		a, okA := was.Volumes[vp.VolumeID]
		b, okB := now.Volumes[vp.VolumeID]
		if okA != okB || a.State != b.State {
			return StaleVolume
		}
		tol := max(int64(gb), vp.CapacityBytes/100)
		if d := (b.Free + b.Used) - (a.Free + a.Used); d > tol || d < -tol {
			return StaleFreeSpace
		}
	}
	return ""
}

// Run keeps plans current until ctx ends: it marks plans stale when stock, volumes or the catalog change, expires old
// plans and purges discarded ones after a week.
func (p *Planner) Run(ctx context.Context) {
	p.mu.Lock()
	p.bg = ctx
	p.mu.Unlock()
	// Plans that were resolving when the daemon stopped resolve again.
	if pending, err := store.List[planDoc](ctx, p.cfg.DB, store.KindPlan, store.Query{
		Where: "json_extract(data, '$.status') = 'resolving'"}); err == nil {
		for _, d := range pending {
			go p.resolve(d.ID, d.Internal.Gen)
		}
	}
	var ch <-chan events.Event
	if p.cfg.Bus != nil {
		c, _, _, cancel := p.cfg.Bus.Subscribe([]string{events.StockUpdated, events.StockRemoved, events.CatalogUpdated, events.VolumeChanged}, 0)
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

// Sweep checks every open plan once for staleness and expiry and purges old discarded plans.
func (p *Planner) Sweep(ctx context.Context) {
	open, err := store.List[model.Plan](ctx, p.cfg.DB, store.KindPlan, store.Query{
		Where: "json_extract(data, '$.status') IN ('resolving', 'ready', 'stale', 'failed')"})
	if err != nil {
		p.log.Error("plan sweep", "err", err)
		return
	}
	for _, pl := range open {
		if _, err := p.refreshStale(ctx, pl.ID); err != nil {
			p.log.Warn("plan staleness check", "plan", pl.ID, "err", err)
		}
	}
	old, err := store.List[model.Plan](ctx, p.cfg.DB, store.KindPlan, store.Query{
		Where: "json_extract(data, '$.status') = 'discarded' AND json_extract(data, '$.updated_at') < ?",
		Args:  []any{p.cfg.Now().UTC().Add(-7 * 24 * time.Hour).Format(time.RFC3339)}})
	if err == nil {
		for _, pl := range old {
			_ = p.cfg.DB.Delete(ctx, store.KindPlan, pl.ID)
		}
	}
}
