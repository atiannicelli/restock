package preflight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/volumes"
)

// PlannedBytesKey is the StockInternal.Meta key holding the stored size a plan expected, for entries not yet stocked.
const PlannedBytesKey = "planned_stored_bytes"

// world is a consistent snapshot of what the planner works against.
type world struct {
	snap      *catalog.Snapshot
	entries   []model.StockEntry
	byID      map[string]*model.StockEntry
	vols      []model.Volume
	volByID   map[string]*model.Volume
	settings  model.Settings
	modelsVol string
}

func (p *Planner) world(ctx context.Context) (*world, error) {
	w := &world{byID: map[string]*model.StockEntry{}, volByID: map[string]*model.Volume{}, settings: p.cfg.Settings()}
	if p.cfg.Catalog != nil {
		w.snap = p.cfg.Catalog()
	}
	if w.snap == nil {
		w.snap = catalog.NewSnapshot(catalog.File{}, nil, "")
	}
	entries, err := store.List[model.StockEntry](ctx, p.cfg.DB, store.KindStock, store.Query{})
	if err != nil {
		return nil, err
	}
	w.entries = entries
	for i := range w.entries {
		w.byID[w.entries[i].ID] = &w.entries[i]
	}
	if p.cfg.Volumes != nil {
		w.vols = p.cfg.Volumes.List()
	}
	for i := range w.vols {
		w.volByID[w.vols[i].ID] = &w.vols[i]
	}
	for i := range w.entries {
		if it, ok := w.snap.Item(w.entries[i].ItemID); ok && it.Model != nil {
			w.modelsVol = w.entries[i].VolumeID
			break
		}
	}
	if w.modelsVol == "" {
		for _, v := range w.vols {
			if v.HoldsModels && v.Adopted {
				w.modelsVol = v.ID
			}
		}
	}
	return w, nil
}

func (w *world) item(id string) *catalog.Item {
	it, _ := w.snap.Item(id)
	return it
}

func usable(v *model.Volume) bool { return v != nil && v.Adopted && v.State == "online" }

func (w *world) reserve(v *model.Volume) int64 {
	return volumes.ReserveBytes(v.CapacityBytes, w.settings.Storage.ReservePercent, w.settings.Storage.ReserveMinBytes, v.ReserveOverrideBytes)
}

// entryStored is the space an entry uses, or is expected to use once stocked.
func (w *world) entryStored(e *model.StockEntry) int64 {
	if e.Bytes != nil {
		return *e.Bytes
	}
	if s, ok := e.Internal.Meta[PlannedBytesKey]; ok {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
	}
	if it := w.item(e.ItemID); it != nil {
		if v, err := it.Variant(e.Variant); err == nil {
			return v.ApproxBytes + it.SourceCode.StockedBytes()
		}
	}
	return 0
}

func (w *world) entryTransient(e *model.StockEntry) int64 {
	it := w.item(e.ItemID)
	if it == nil || e.Retired {
		return 0
	}
	return Transient(it.Size, DownloadFromStored(it.Size, w.entryStored(e)))
}

func (w *world) used(volID string) int64 {
	var n int64
	for i := range w.entries {
		if w.entries[i].VolumeID == volID && w.entries[i].Bytes != nil {
			n += *w.entries[i].Bytes
		}
	}
	return n
}

func (w *world) stockFingerprint() string {
	h := sha256.New()
	es := append([]model.StockEntry(nil), w.entries...)
	sort.Slice(es, func(i, j int) bool { return es[i].ID < es[j].ID })
	for i := range es {
		e := &es[i]
		fmt.Fprintf(h, "%s|%s|%s|%s|%s|%d\n", e.ID, e.ItemID, e.Variant, canonical(e.Params), e.VolumeID, w.entryStored(e))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (w *world) basis() basis {
	b := basis{Stock: w.stockFingerprint(), Catalog: w.snap.Version(), Volumes: map[string]volBasis{}}
	for _, v := range w.vols {
		if v.Adopted {
			b.Volumes[v.ID] = volBasis{State: v.State, Free: v.FreeBytes, Used: w.used(v.ID)}
		}
	}
	return b
}

// EntryTitle is the item title plus the region name for regional items.
func EntryTitle(it *catalog.Item, params model.Params) string {
	if it == nil {
		return ""
	}
	if r, ok := params.Region(); ok && r.Name != "" {
		return it.Title + " – " + r.Name
	}
	return it.Title
}

func sameParams(a, b model.Params) bool {
	ra, oka := a.Region()
	rb, okb := b.Region()
	if oka && okb && ra.ID != "" && ra.ID == rb.ID {
		strip := func(p model.Params) model.Params {
			c := model.Params{}
			for k, v := range p {
				if k != "region" {
					c[k] = v
				}
			}
			return c
		}
		return canonical(strip(a)) == canonical(strip(b))
	}
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return canonical(a) == canonical(b)
}

func field(ptr, msg string) problem.FieldError { return problem.FieldError{Pointer: ptr, Message: msg} }

// expand validates a request and turns it into planned changes: kit entries, defaults, volume placement and the
// items added changes require. prev keeps change ids and origins stable across updates.
func (p *Planner) expand(w *world, req model.PlanRequest, prev []model.PlannedChange) ([]model.PlannedChange, error) {
	type in struct {
		c  model.PlanChange
		by string
	}
	var ins []in
	var errs []problem.FieldError
	for i, c := range req.Changes {
		ptr := fmt.Sprintf("/changes/%d", i)
		switch c.Op {
		case "add":
			it := w.item(c.ItemID)
			if it == nil {
				errs = append(errs, field(ptr+"/item_id", "No such catalog item."))
				continue
			}
			if !p.cfg.Available(it) {
				return nil, problem.New(422, "item_not_available", it.Title+" isn't available in this version of Snug Harbor.")
			}
			if c.Variant != "" {
				if _, err := it.Variant(c.Variant); err != nil {
					errs = append(errs, field(ptr+"/variant", "No such variant."))
					continue
				}
			}
			for _, prm := range it.Params {
				if _, ok := c.Params[prm.Name]; prm.Required && !ok && prm.Default == nil {
					errs = append(errs, field(ptr+"/params/"+prm.Name, prm.Title+" is required."))
				}
			}
			if c.VolumeID != "" && w.volByID[c.VolumeID] == nil {
				errs = append(errs, field(ptr+"/volume_id", "No such volume."))
			}
		case "remove", "change", "move":
			e := w.byID[c.StockID]
			if e == nil {
				errs = append(errs, field(ptr+"/stock_id", "No such stock entry."))
				continue
			}
			if c.Op == "change" {
				it := w.item(e.ItemID)
				if it == nil {
					return nil, problem.New(422, "item_not_available", e.Title+" was removed from the catalog and can't be changed.")
				}
				if c.Variant != "" {
					if _, err := it.Variant(c.Variant); err != nil {
						errs = append(errs, field(ptr+"/variant", "No such variant."))
					}
				}
			}
			if c.Op == "move" && w.volByID[c.VolumeID] == nil {
				errs = append(errs, field(ptr+"/volume_id", "No such volume."))
			}
		default:
			errs = append(errs, field(ptr+"/op", "Must be add, remove, change or move."))
			continue
		}
		ins = append(ins, in{c: c, by: "user"})
	}
	if req.Kit != nil {
		kit, ok := w.snap.Kit(req.Kit.ID)
		if !ok {
			errs = append(errs, field("/kit/id", "No such kit."))
		} else {
			for _, ke := range kit.Items {
				params := model.Params{}
				for k, v := range ke.Params {
					if s, ok := v.(string); ok && s == "ask" {
						val, ok := req.Kit.Params[k]
						if !ok {
							errs = append(errs, field("/kit/params/"+k, "This kit needs a "+k+"."))
							continue
						}
						v = val
					}
					params[k] = v
				}
				if len(params) == 0 {
					params = nil
				}
				if w.stocked(ke.Item, params) {
					continue
				}
				ins = append(ins, in{c: model.PlanChange{Op: "add", ItemID: ke.Item, Variant: ke.Variant, Params: params,
					VolumeID: req.Kit.VolumeID, Schedule: ke.Schedule}, by: "kit"})
			}
		}
	}
	if len(errs) > 0 {
		return nil, problem.InvalidParams("Some changes are invalid.", errs...)
	}
	for _, pc := range prev {
		if pc.AddedBy == "requires" {
			continue
		}
		for i := range ins {
			if ins[i].by == "user" && canonical(ins[i].c) == canonical(pc.Change) {
				ins[i].by = pc.AddedBy
			}
		}
	}

	pl := newPlacer(w)
	reuse := map[string][]string{}
	for _, pc := range prev {
		k := pc.AddedBy + canonical(pc.Change)
		reuse[k] = append(reuse[k], pc.ChangeID)
	}
	idFor := func(by string, c model.PlanChange) string {
		k := by + canonical(c)
		if l := reuse[k]; len(l) > 0 {
			reuse[k] = l[1:]
			return l[0]
		}
		return ids.New(ids.Change)
	}
	adding := map[string]bool{}
	for _, x := range ins {
		if x.c.Op == "add" {
			adding[x.c.ItemID] = true
		}
	}
	removing := map[string]bool{}
	for _, x := range ins {
		if x.c.Op == "remove" {
			removing[x.c.StockID] = true
		}
	}
	var out []model.PlannedChange
	for _, x := range ins {
		pc := p.describe(w, x.c, x.by, pl)
		if x.c.Op == "add" {
			for _, rid := range w.snap.Requires(x.c.ItemID) {
				if adding[rid] || w.hasItem(rid, removing) {
					continue
				}
				adding[rid] = true
				rc := model.PlanChange{Op: "add", ItemID: rid}
				rpc := p.describe(w, rc, "requires", nil)
				rpc.VolumeID = pc.VolumeID
				rpc.ChangeID = idFor("requires", rc)
				out = append(out, rpc)
			}
		}
		pc.ChangeID = idFor(x.by, x.c)
		out = append(out, pc)
		// Hidden companions: items that require this one (e.g. a service's
		// machine-learning models) are stocked automatically with it.
		if x.c.Op == "add" {
			for _, dep := range w.snap.Items() {
				if !dep.Hidden || adding[dep.ID] || w.hasItem(dep.ID, removing) {
					continue
				}
				wants := false
				for _, r := range dep.Requires {
					if r == x.c.ItemID {
						wants = true
						break
					}
				}
				if !wants {
					continue
				}
				adding[dep.ID] = true
				rc := model.PlanChange{Op: "add", ItemID: dep.ID}
				rpc := p.describe(w, rc, "requires", nil)
				rpc.VolumeID = pc.VolumeID
				rpc.ChangeID = idFor("requires", rc)
				out = append(out, rpc)
			}
		}
	}
	if out == nil {
		out = []model.PlannedChange{}
	}
	p.expandModelMoves(w, &out, idFor)
	return out, nil
}

// expandModelMoves adds moves for every other model when one model moves, because Ollama has a single store.
func (p *Planner) expandModelMoves(w *world, out *[]model.PlannedChange, idFor func(string, model.PlanChange) string) {
	target := ""
	moving := map[string]bool{}
	for _, pc := range *out {
		if pc.Change.Op != "move" {
			continue
		}
		moving[pc.Change.StockID] = true
		if it := w.item(pc.ItemID); it != nil && it.Model != nil && target == "" {
			target = pc.Change.VolumeID
		}
	}
	if target == "" {
		return
	}
	for i := range w.entries {
		e := &w.entries[i]
		it := w.item(e.ItemID)
		if it == nil || it.Model == nil || moving[e.ID] || e.VolumeID == target {
			continue
		}
		c := model.PlanChange{Op: "move", StockID: e.ID, VolumeID: target}
		pc := p.describe(w, c, "requires", nil)
		pc.ChangeID = idFor("requires", c)
		*out = append(*out, pc)
	}
}

func (w *world) stocked(itemID string, params model.Params) bool {
	for i := range w.entries {
		if w.entries[i].ItemID == itemID && sameParams(w.entries[i].Params, params) {
			return true
		}
	}
	return false
}

func (w *world) hasItem(itemID string, except map[string]bool) bool {
	for i := range w.entries {
		if w.entries[i].ItemID == itemID && !except[w.entries[i].ID] {
			return true
		}
	}
	return false
}

// describe fills in a planned change's item, title, category, variant and volume.
func (p *Planner) describe(w *world, c model.PlanChange, by string, pl *placer) model.PlannedChange {
	pc := model.PlannedChange{Change: c, AddedBy: by, Resolution: model.Resolution{State: "pending"}}
	switch c.Op {
	case "add":
		it := w.item(c.ItemID)
		pc.ItemID = c.ItemID
		if it == nil {
			return pc
		}
		pc.Title, pc.Category, pc.LicenceReview = EntryTitle(it, c.Params), it.Category, it.Licence.Review
		pc.Variant = c.Variant
		if pc.Variant == "" {
			pc.Variant = it.DefaultVariant
		}
		pc.VolumeID = c.VolumeID
		if pc.VolumeID == "" && pl != nil {
			pc.VolumeID = pl.place(it, pc.Variant)
		}
	default:
		e := w.byID[c.StockID]
		if e == nil {
			return pc
		}
		pc.ItemID, pc.Title, pc.Category, pc.Variant, pc.VolumeID = e.ItemID, e.Title, e.Category, e.Variant, e.VolumeID
		it := w.item(e.ItemID)
		if c.Op == "change" && it != nil {
			if c.Variant != "" {
				pc.Variant = c.Variant
			}
			params := e.Params
			if c.Params != nil {
				params = c.Params
			}
			pc.Title, pc.LicenceReview = EntryTitle(it, params), it.Licence.Review
		}
		if c.Op == "move" {
			pc.VolumeID = c.VolumeID
		}
		if c.Op == "remove" {
			pc.Resolution.State = "not_needed"
		}
	}
	return pc
}

// placer picks volumes for added items: the models volume for models, otherwise the usable volume with the most
// headroom, preferring fast volumes when the item asks for them.
type placer struct {
	w     *world
	taken map[string]int64
}

func newPlacer(w *world) *placer { return &placer{w: w, taken: map[string]int64{}} }

func (pl *placer) place(it *catalog.Item, variant string) string {
	var size int64
	if v, err := it.Variant(variant); err == nil {
		size = v.ApproxBytes + it.SourceCode.StockedBytes()
	}
	if it.Model != nil && pl.w.modelsVol != "" {
		pl.taken[pl.w.modelsVol] += size
		return pl.w.modelsVol
	}
	best, bestRoom, bestFast := "", int64(0), false
	for i := range pl.w.vols {
		v := &pl.w.vols[i]
		if !usable(v) {
			continue
		}
		room := v.FreeBytes - pl.w.reserve(v) - pl.taken[v.ID]
		fast := it.Storage.Prefer == "fast" && v.Fast
		if best == "" || (fast && !bestFast) || (fast == bestFast && room > bestRoom) {
			best, bestRoom, bestFast = v.ID, room, fast
		}
	}
	pl.taken[best] += size
	return best
}

func userChanges(cs []model.PlannedChange) []model.PlanChange {
	var out []model.PlanChange
	for _, c := range cs {
		if c.AddedBy != "requires" {
			out = append(out, c.Change)
		}
	}
	return out
}

func applySuggestion(cs []model.PlannedChange, s model.Suggestion) []model.PlannedChange {
	out := append([]model.PlannedChange(nil), cs...)
	if s.ReplacesChangeID != nil {
		for i := range out {
			if out[i].ChangeID == *s.ReplacesChangeID {
				out[i].Change, out[i].AddedBy = s.Change, "suggestion"
				return out
			}
		}
	}
	return append(out, model.PlannedChange{ChangeID: ids.New(ids.Change), Change: s.Change, AddedBy: "suggestion"})
}
