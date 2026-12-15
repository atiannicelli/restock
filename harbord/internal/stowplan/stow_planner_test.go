package stowplan

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// fakeSource is an adapter and resolver whose sizes and errors tests set per item.
type fakeSource struct {
	mu     sync.Mutex
	bytes  map[string]int64 // item/variant → download bytes
	errs   map[string]error // item → Check error
	checks int
}

func (f *fakeSource) Name() string { return "fake" }
func (f *fakeSource) Check(_ context.Context, _ *core.Env, req core.Request) (*core.Version, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	if err := f.errs[req.Item.ID]; err != nil {
		return nil, err
	}
	return &core.Version{ID: "2026-01", Files: []core.RemoteFile{{Name: req.Item.ID, Bytes: -1}}}, nil
}
func (f *fakeSource) Fetch(context.Context, *core.Env, core.Request, *core.Version, string, core.Progress) error {
	return nil
}
func (f *fakeSource) Verify(context.Context, *core.Env, core.Request, *core.Version, string) error {
	return nil
}
func (f *fakeSource) Build(context.Context, *core.Env, core.Request, *core.Version, string, core.Progress) error {
	return nil
}
func (f *fakeSource) Resolve(_ context.Context, _ *core.Env, req core.Request, _ *core.Version) (*core.Size, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.bytes[req.Item.ID+"/"+req.Variant]
	if !ok {
		return nil, errors.New("no size")
	}
	return &core.Size{DownloadBytes: n, Accuracy: "exact"}, nil
}

type fakeDocks struct {
	mu   sync.Mutex
	vols []model.Dock
}

func (f *fakeDocks) List() []model.Dock {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.Dock(nil), f.vols...)
}

func (f *fakeDocks) set(id string, fn func(*model.Dock)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.vols {
		if f.vols[i].ID == id {
			fn(&f.vols[i])
		}
	}
}

func vol(id, name string, capacity, free int64) model.Dock {
	return model.Dock{ID: id, Name: name, Kind: "external", Filesystem: "apfs", State: "online", Adopted: true,
		CapacityBytes: capacity, FreeBytes: free, Issues: []string{}}
}

func testManifest() *manifest.Snapshot {
	item := func(id, title, category string, variants ...manifest.Variant) manifest.Supply {
		return manifest.Supply{ID: id, Title: title, Category: category, Phase: "mvp",
			Source:   manifest.Source{Adapter: "fake", Config: json.RawMessage(`{"themes":["a","b","c"]}`)},
			Variants: variants, DefaultVariant: variants[0].ID, Size: manifest.Size{Resolver: "fake", Accuracy: "exact"},
			Storage: manifest.Storage{Dir: category}}
	}
	wiki := item("wiki", "Wikipedia", "reference",
		manifest.Variant{ID: "maxi", Title: "Full", Tier: "comprehensive", ApproxBytes: 100 * GB},
		manifest.Variant{ID: "nopic", Title: "No pictures", Tier: "standard", ApproxBytes: 40 * GB},
		manifest.Variant{ID: "mini", Title: "Intros", Tier: "essential", ApproxBytes: 10 * GB})
	maps := item("maps", "Overture", "maps",
		manifest.Variant{ID: "standard", Title: "Adds buildings", Tier: "standard", ApproxBytes: 20 * GB},
		manifest.Variant{ID: "essential", Title: "Roads", Tier: "essential", ApproxBytes: 10 * GB, Source: json.RawMessage(`{"themes":["a","b"]}`)})
	maps.Params = []manifest.Param{{Name: "region", Type: "region", Title: "Region", Required: true}}
	maps.Requires = []string{"viewer"}
	viewer := item("viewer", "Map viewer", "runtime", manifest.Variant{ID: "default", ApproxBytes: 1 * GB})
	llm := item("llm", "Llama", "ai", manifest.Variant{ID: "big", Title: "70B", ApproxBytes: 30 * GB, RAMBytes: 40 * GB},
		manifest.Variant{ID: "small", Title: "8B", ApproxBytes: 3 * GB, RAMBytes: 4 * GB})
	llm.Model = &manifest.Model{Family: "llama"}
	later := item("later", "Later", "reference", manifest.Variant{ID: "default", ApproxBytes: GB})
	later.Phase = "2"
	books := item("books", "Books", "books", manifest.Variant{ID: "default", ApproxBytes: 2 * GB})
	books.Licence.Review = true
	return manifest.NewSnapshot(manifest.File{Version: "2026.01.1", Supplies: []manifest.Supply{wiki, maps, viewer, llm, later, books},
		Loadouts: []manifest.Loadout{{ID: "starter", Title: "Starter", Supplies: []manifest.LoadoutEntry{
			{Supply: "wiki", Variant: "nopic"},
			{Supply: "maps", Params: map[string]any{"region": "ask"}},
		}}}}, nil, "bundled")
}

type harness struct {
	t    *testing.T
	p    *StowPlanner
	db   *store.DB
	src  *fakeSource
	vols *fakeDocks
	snap *manifest.Snapshot
	bus  *events.Bus
	now  time.Time
	mu   sync.Mutex
}

func newHarness(t *testing.T, vols ...model.Dock) *harness {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h := &harness{t: t, db: db, vols: &fakeDocks{vols: vols}, snap: testManifest(), bus: events.NewBus(),
		now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		src: &fakeSource{bytes: map[string]int64{
			"wiki/maxi": 100 * GB, "wiki/nopic": 40 * GB, "wiki/mini": 10 * GB,
			"maps/standard": 20 * GB, "maps/essential": 10 * GB, "viewer/default": GB,
			"llm/big": 30 * GB, "llm/small": 3 * GB, "llm2/small": 3 * GB, "books/default": 2 * GB,
		}, errs: map[string]error{}}}
	reg := core.NewRegistry()
	reg.AddAdapter(h.src)
	reg.AddResolver(h.src)
	h.p = New(Config{DB: db, Manifest: func() *manifest.Snapshot { return h.snap }, Registry: reg, Docks: h.vols, Bus: h.bus,
		GPUBudget: func() int64 { return 16 * GB }, Now: h.clock})
	return h
}

func (h *harness) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	h.now = h.now.Add(d)
	h.mu.Unlock()
}

func (h *harness) create(req model.StowPlanRequest) *model.StowPlan {
	h.t.Helper()
	pl, err := h.p.Create(context.Background(), req, 5*time.Second)
	if err != nil {
		h.t.Fatalf("create: %v", err)
	}
	if pl.Status != model.StowPlanReady {
		h.t.Fatalf("status = %s", pl.Status)
	}
	h.valid(pl)
	return pl
}

func (h *harness) valid(pl *model.StowPlan) {
	h.t.Helper()
	if err := apitest.Admin(h.t).ValidateValue("StowPlan", pl); err != nil {
		h.t.Fatalf("stow plan doesn't match the contract: %v", err)
	}
}

func (h *harness) stores(supplyID, variant, volID string, bytes int64, params model.Params) *model.StoreEntry {
	h.t.Helper()
	it, _ := h.snap.Supply(supplyID)
	e := &model.StoreEntry{ID: ids.New(ids.Stores), SupplyID: supplyID, Title: it.Title, Category: it.Category, Variant: variant,
		Params: params, DockID: volID, State: model.StoreReady, Bytes: model.Ptr(bytes), AddedAt: h.now}
	if err := h.db.Put(context.Background(), store.KindStore, e.ID, e); err != nil {
		h.t.Fatal(err)
	}
	return e
}

func codes(issues []model.StowPlanIssue) []string {
	var out []string
	for _, i := range issues {
		out = append(out, i.Code)
	}
	return out
}

func has(issues []model.StowPlanIssue, code string) bool {
	for _, i := range issues {
		if i.Code == code {
			return true
		}
	}
	return false
}

func probCode(err error) string {
	var pe *problem.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

type fakeApplier struct{ stowPlans []*model.StowPlan }

func (a *fakeApplier) ApplyStowPlan(_ context.Context, pl *model.StowPlan) ([]model.Job, error) {
	a.stowPlans = append(a.stowPlans, pl)
	return []model.Job{{ID: "job_1"}}, nil
}

func TestStowPlanAddFits(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	h.p.cfg.Bandwidth = func() int64 { return 100_000_000 }
	pl := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki", Variant: "nopic"}}})
	if pl.Fit != Green || len(pl.Blockers) != 0 {
		t.Fatalf("fit %s blockers %v", pl.Fit, codes(pl.Blockers))
	}
	c := pl.Changes[0]
	if c.DockID != "v1" || c.Resolution.State != "resolved" || c.Resolution.StoredBytes != 40*GB || c.Resolution.Accuracy != "exact" {
		t.Fatalf("change %+v", c)
	}
	if *c.Resolution.Version != "2026-01" || c.AddedBy != "user" || c.Title != "Wikipedia" {
		t.Errorf("change %+v", c)
	}
	v := pl.Docks[0]
	if v.SteadyBytes != 40*GB || v.PeakBytes != 80*GB || v.ReserveBytes != 100*GB || v.HeadroomBytes != 900*GB-180*GB {
		t.Errorf("dock %+v", v)
	}
	if pl.Totals.DownloadBytes != 40*GB || pl.Totals.StoredDeltaBytes != 40*GB || pl.Totals.BandwidthSource != "measured" ||
		*pl.Totals.EstimatedSeconds != 400 {
		t.Errorf("totals %+v", pl.Totals)
	}
	if pl.Acknowledgement.Required || pl.Acknowledgement.Text != "" || pl.ExpiresAt == nil || !pl.ExpiresAt.Equal(h.now.Add(24*time.Hour)) {
		t.Errorf("ack %+v expires %v", pl.Acknowledgement, pl.ExpiresAt)
	}
	a := &fakeApplier{}
	applied, jobs, err := h.p.Apply(context.Background(), pl.ID, model.ApplyStowPlanRequest{}, a)
	if err != nil || applied.Status != model.StowPlanApplied || len(jobs) != 1 || applied.JobIDs[0] != "job_1" {
		t.Fatalf("apply: %v %+v", err, applied)
	}
	if _, _, err := h.p.Apply(context.Background(), pl.ID, model.ApplyStowPlanRequest{}, a); probCode(err) != "stow_plan_not_ready" {
		t.Errorf("second apply: %v", err)
	}
}

func TestStowPlanRedGateAndSuggestions(t *testing.T) {
	h := newHarness(t, vol("v1", "Small", 200*GB, 150*GB), vol("v2", "Big", 2000*GB, 1900*GB))
	h.stores("books", "default", "v1", 2*GB, nil)
	pl := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki", DockID: "v1"}}})
	// need 100 stored + 100 next download + 2 books + 20 reserve > 152 available
	if pl.Fit != Red || !has(pl.Blockers, "dock_full") || !pl.Blockers[0].Overridable {
		t.Fatalf("fit %s blockers %+v", pl.Fit, pl.Blockers)
	}
	kinds := map[string]model.Suggestion{}
	for _, s := range pl.Suggestions {
		kinds[s.Kind] = s
	}
	sv, ok := kinds["smaller_variant"]
	if !ok || sv.Change.Variant != "nopic" || !sv.Resolves || *sv.ReplacesChangeID != pl.Changes[0].ChangeID || sv.SavesBytes != 120*GB {
		t.Errorf("smaller variant %+v", sv)
	}
	if mv, ok := kinds["move_dock"]; !ok || mv.Change.DockID != "v2" || !mv.Resolves {
		t.Errorf("move %+v", mv)
	}
	if rm, ok := kinds["remove"]; !ok || rm.Resolves || rm.ReplacesChangeID != nil {
		t.Errorf("remove %+v", rm)
	}
	if !pl.Acknowledgement.Required || pl.Acknowledgement.Text != AckStorage || pl.Acknowledgement.Reasons[0] != "override_storage" {
		t.Errorf("ack %+v", pl.Acknowledgement)
	}

	a := &fakeApplier{}
	ctx := context.Background()
	if _, _, err := h.p.Apply(ctx, pl.ID, model.ApplyStowPlanRequest{}, a); probCode(err) != "stow_plan_blocked" {
		t.Errorf("no override: %v", err)
	}
	if _, _, err := h.p.Apply(ctx, pl.ID, model.ApplyStowPlanRequest{Override: true}, a); probCode(err) != "acknowledgement_required" {
		t.Errorf("no ack: %v", err)
	}
	if _, _, err := h.p.Apply(ctx, pl.ID, model.ApplyStowPlanRequest{Override: true, Acknowledgement: AckStorage}, a); err != nil {
		t.Errorf("override: %v", err)
	}

	pl = h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki", DockID: "v1"}}})
	accepted, err := h.p.AcceptSuggestion(ctx, pl.ID, sv.ID, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	h.valid(accepted)
	if accepted.Fit != Green || len(accepted.Changes) != 1 || accepted.Changes[0].Variant != "nopic" || accepted.Changes[0].AddedBy != "suggestion" {
		t.Errorf("accepted %s %+v", accepted.Fit, accepted.Changes)
	}
	if _, err := h.p.AcceptSuggestion(ctx, pl.ID, "sug_nope", 0); probCode(err) != "not_found" {
		t.Errorf("unknown suggestion: %v", err)
	}
}

func TestStowPlanOfflineFallsBackToEstimate(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	h.src.errs["wiki"] = core.ErrOffline
	pl := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki", Variant: "mini"}}})
	r := pl.Changes[0].Resolution
	if r.State != "resolved" || !r.Fallback || r.Accuracy != "estimate" || r.StoredBytes != 10*GB || r.Version != nil {
		t.Errorf("resolution %+v", r)
	}
	if !has(pl.Warnings, "size_estimate") || !pl.Totals.HasEstimates || pl.Totals.BandwidthSource != "unknown" || pl.Totals.EstimatedSeconds != nil {
		t.Errorf("warnings %v totals %+v", codes(pl.Warnings), pl.Totals)
	}
}

func TestStowPlanResolveErrors(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	h.src.errs["wiki"] = core.ErrNotFound
	h.src.errs["books"] = core.ErrCredentials
	pl := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki"}, {Op: "add", SupplyID: "books"}}})
	if !has(pl.Blockers, "resolve_failed") || !has(pl.Blockers, "credentials_required") || pl.Changes[0].Resolution.State != "failed" {
		t.Errorf("blockers %v", codes(pl.Blockers))
	}
	if !has(pl.Warnings, "licence_review") || pl.Acknowledgement.Text != AckLicence {
		t.Errorf("warnings %v ack %+v", codes(pl.Warnings), pl.Acknowledgement)
	}
	if _, _, err := h.p.Apply(context.Background(), pl.ID, model.ApplyStowPlanRequest{Override: true, Acknowledgement: AckLicence}, &fakeApplier{}); probCode(err) != "stow_plan_blocked" {
		t.Errorf("non-overridable blockers must block: %v", err)
	}
}

func TestStowPlanValidation(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	ctx := context.Background()
	tests := []struct {
		name string
		req  model.StowPlanRequest
		code string
	}{
		{"empty", model.StowPlanRequest{}, "invalid_params"},
		{"unknown item", model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "nope"}}}, "invalid_params"},
		{"unknown variant", model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki", Variant: "x"}}}, "invalid_params"},
		{"missing region", model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "maps"}}}, "invalid_params"},
		{"unknown entry", model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "remove", StoreID: "stk_x"}}}, "invalid_params"},
		{"later phase", model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "later"}}}, "item_not_available"},
		{"loadout without region", model.StowPlanRequest{Loadout: &model.LoadoutSelection{ID: "starter"}}, "invalid_params"},
	}
	for _, tc := range tests {
		if _, err := h.p.Create(ctx, tc.req, 0); probCode(err) != tc.code {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestStowPlanAddsHiddenCompanion(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	// A hidden model item that requires llm: adding llm should pull it in automatically.
	h.snap = h.snap.WithCustom([]manifest.Supply{{
		ID: "llm-models", Title: "LLM models", Category: "ai", Phase: "mvp", Hidden: true,
		DefaultVariant: "default", Variants: []manifest.Variant{{ID: "default", Title: "default", ApproxBytes: 5 * GB}},
		Size: manifest.Size{Resolver: "declared", Accuracy: "exact"}, Requires: []string{"llm"},
	}})
	pl := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "llm"}}})
	got := []string{}
	for _, c := range pl.Changes {
		got = append(got, c.SupplyID+":"+c.AddedBy)
	}
	if strings.Join(got, ",") != "llm:user,llm-models:requires" {
		t.Fatalf("changes %v", got)
	}
	if pl.Changes[1].DockID != "v1" {
		t.Errorf("companion dock %q", pl.Changes[1].DockID)
	}
	// Not added again when already stowed.
	h.stores("llm-models", "default", "v1", 5*GB, nil)
	pl = h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "llm"}}})
	if len(pl.Changes) != 1 || pl.Changes[0].SupplyID != "llm" {
		t.Fatalf("companion re-added: %+v", pl.Changes)
	}
}

func TestStowPlanLoadoutAndRequires(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	region := map[string]any{"id": "us-ma", "name": "Massachusetts", "bbox": []float64{-73.5, 41.2, -69.9, 42.9}}
	pl := h.create(model.StowPlanRequest{Loadout: &model.LoadoutSelection{ID: "starter", Params: model.Params{"region": region}}})
	if pl.LoadoutID == nil || *pl.LoadoutID != "starter" || len(pl.Changes) != 3 {
		t.Fatalf("loadout %v changes %+v", pl.LoadoutID, pl.Changes)
	}
	got := []string{}
	for _, c := range pl.Changes {
		got = append(got, c.SupplyID+":"+c.AddedBy)
	}
	if strings.Join(got, ",") != "wiki:loadout,viewer:requires,maps:loadout" {
		t.Errorf("changes %v", got)
	}
	if pl.Changes[2].Title != "Overture – Massachusetts" || pl.Changes[1].DockID != "v1" {
		t.Errorf("title %q", pl.Changes[2].Title)
	}
	v := pl.Docks[0]
	if v.OverheadBytes != GB || v.SteadyBytes != 60*GB {
		t.Errorf("overhead %d steady %d", v.OverheadBytes, v.SteadyBytes)
	}

	// Once stowed, the loadout's entries and the runtime aren't added again; a duplicate add is blocked.
	h.stores("wiki", "nopic", "v1", 40*GB, nil)
	h.stores("viewer", "default", "v1", GB, nil)
	pl = h.create(model.StowPlanRequest{Loadout: &model.LoadoutSelection{ID: "starter", Params: model.Params{"region": region}}})
	if len(pl.Changes) != 1 || pl.Changes[0].SupplyID != "maps" {
		t.Errorf("changes %+v", pl.Changes)
	}
	pl = h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki", Variant: "mini"}}})
	if !has(pl.Blockers, "duplicate_entry") {
		t.Errorf("blockers %v", codes(pl.Blockers))
	}
}

func TestStowPlanModels(t *testing.T) {
	fast := vol("v2", "Fast", 1000*GB, 900*GB)
	fast.Fast = true
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB), fast)
	pl := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "llm", DockID: "v2"}}})
	if len(pl.Models) != 1 || pl.Models[0].Fit != "too_large" || pl.Models[0].GPUBudgetBytes != 16*GB {
		t.Fatalf("models %+v", pl.Models)
	}
	if !has(pl.Blockers, "model_too_large") || pl.Acknowledgement.Text != AckModel {
		t.Errorf("blockers %v ack %+v", codes(pl.Blockers), pl.Acknowledgement)
	}
	var sm *model.Suggestion
	for i := range pl.Suggestions {
		if pl.Suggestions[i].Kind == "smaller_model" {
			sm = &pl.Suggestions[i]
		}
	}
	if sm == nil || sm.Change.Variant != "small" || !sm.Resolves {
		t.Fatalf("suggestions %+v", pl.Suggestions)
	}
	if _, _, err := h.p.Apply(context.Background(), pl.ID, model.ApplyStowPlanRequest{Override: true, Acknowledgement: AckModel}, &fakeApplier{}); err != nil {
		t.Errorf("override model: %v", err)
	}

	h.stores("llm", "small", "v2", 3*GB, nil)
	pl = h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "change", StoreID: firstStow(t, h), Variant: "small"}}})
	if pl.Changes[0].DockID != "v2" {
		t.Errorf("change dock %s", pl.Changes[0].DockID)
	}
	h2 := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB), fast)
	h2.stores("llm", "small", "v2", 3*GB, nil)
	h2.snap = h2.snap.WithCustom([]manifest.Supply{func() manifest.Supply {
		it, _ := h2.snap.Supply("llm")
		c := *it
		c.ID = "llm2"
		return c
	}()})
	pl = h2.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "llm2", Variant: "small", DockID: "v1"}}})
	if !has(pl.Blockers, "models_split") || !has(pl.Warnings, "slow_dock") {
		t.Errorf("blockers %v warnings %v", codes(pl.Blockers), codes(pl.Warnings))
	}
	pl = h2.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "llm2", Variant: "small"}}})
	if pl.Changes[0].DockID != "v2" || has(pl.Blockers, "models_split") {
		t.Errorf("models go with the other models: %s %v", pl.Changes[0].DockID, codes(pl.Blockers))
	}
}

func firstStow(t *testing.T, h *harness) string {
	es, err := store.List[model.StoreEntry](context.Background(), h.db, store.KindStore, store.Query{})
	if err != nil || len(es) == 0 {
		t.Fatal(err)
	}
	return es[0].ID
}

func TestStowPlanReplacementAndRemoval(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 300*GB, 50*GB))
	wiki := h.stores("wiki", "maxi", "v1", 100*GB, nil)
	books := h.stores("books", "default", "v1", 30*GB, nil)

	pl := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "change", StoreID: wiki.ID, Variant: "nopic"}}})
	c := pl.Changes[0]
	if c.Resolution.DeltaStoredBytes != -60*GB || c.Resolution.DownloadBytes != 40*GB {
		t.Errorf("resolution %+v", c.Resolution)
	}
	v := pl.Docks[0]
	// The old 100 GB stays live while the 40 GB download lands: peak extra is max(100, 30 for books).
	if v.SteadyBeforeBytes != 130*GB || v.SteadyBytes != 70*GB || v.PeakExtraBytes != 100*GB || v.PeakExtraFrom.ChangeID != c.ChangeID {
		t.Errorf("dock %+v", v)
	}
	if pl.Totals.DownloadBytes != 40*GB || pl.Totals.StoredDeltaBytes != -60*GB {
		t.Errorf("totals %+v", pl.Totals)
	}

	// The dock is already over its budget (130 + 100 + 30 reserve > 180); removing books lowers the need, so
	// the stow plan isn't blocked even though the dock stays red.
	pl = h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "remove", StoreID: books.ID}}})
	if pl.Docks[0].Fit != Red || pl.Fit != Amber || len(pl.Blockers) != 0 || pl.Changes[0].Resolution.State != "not_needed" ||
		pl.Totals.StoredDeltaBytes != -30*GB || pl.Totals.DownloadBytes != 0 {
		t.Errorf("fit %s/%s blockers %v %+v", pl.Fit, pl.Docks[0].Fit, codes(pl.Blockers), pl.Totals)
	}
}

func TestStowPlanMoveModelsTogether(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB), vol("v2", "HarborB", 1000*GB, 900*GB))
	h.snap = h.snap.WithCustom([]manifest.Supply{func() manifest.Supply {
		it, _ := h.snap.Supply("llm")
		c := *it
		c.ID = "llm2"
		return c
	}()})
	a := h.stores("llm", "small", "v1", 3*GB, nil)
	h.stores("llm2", "small", "v1", 3*GB, nil)
	pl := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "move", StoreID: a.ID, DockID: "v2"}}})
	if len(pl.Changes) != 2 || pl.Changes[1].Change.Op != "move" || pl.Changes[1].AddedBy != "requires" || has(pl.Blockers, "models_split") {
		t.Fatalf("changes %+v blockers %v", pl.Changes, codes(pl.Blockers))
	}
	for _, v := range pl.Docks {
		want := int64(0)
		if v.DockID == "v2" {
			want = 6 * GB
		}
		if v.SteadyBytes != want {
			t.Errorf("%s steady %d", v.DockID, v.SteadyBytes)
		}
	}
	if pl.Totals.DownloadBytes != 0 {
		t.Errorf("moves download nothing: %+v", pl.Totals)
	}
}

func TestStowPlanStaleAndRefresh(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	ctx := context.Background()
	ch, _, _, cancel := h.bus.Subscribe([]string{events.StowPlanStale}, 0)
	defer cancel()
	pl := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki"}}})

	h.vols.set("v1", func(v *model.Dock) { v.FreeBytes -= GB / 2 })
	if got, _ := h.p.Get(ctx, pl.ID, 0); got.Status != model.StowPlanReady {
		t.Errorf("small free-space churn made it %s", got.Status)
	}
	h.vols.set("v1", func(v *model.Dock) { v.FreeBytes -= 50 * GB })
	got, _ := h.p.Get(ctx, pl.ID, 0)
	if got.Status != model.StowPlanStale {
		t.Fatalf("status %s", got.Status)
	}
	select {
	case ev := <-ch:
		if d := ev.Data.(map[string]string); d["reason"] != StaleFreeSpace || d["stow_plan_id"] != pl.ID {
			t.Errorf("event %+v", ev.Data)
		}
	case <-time.After(time.Second):
		t.Error("no stow plan.stale event")
	}
	if _, _, err := h.p.Apply(ctx, pl.ID, model.ApplyStowPlanRequest{}, &fakeApplier{}); probCode(err) != "stow_plan_stale" {
		t.Errorf("apply stale: %v", err)
	}
	upd, err := h.p.Update(ctx, pl.ID, []model.StowPlanChange{pl.Changes[0].Change}, 5*time.Second)
	if err != nil || upd.Status != model.StowPlanReady || upd.Changes[0].ChangeID != pl.Changes[0].ChangeID {
		t.Fatalf("refresh: %v %+v", err, upd)
	}

	h.stores("books", "default", "v1", GB, nil)
	h.p.Sweep(ctx)
	if got, _ := h.p.Get(ctx, pl.ID, 0); got.Status != model.StowPlanStale {
		t.Errorf("stow change: %s", got.Status)
	}

	h.advance(25 * time.Hour)
	if got, _ := h.p.Get(ctx, pl.ID, 0); got.Status != model.StowPlanDiscarded {
		t.Errorf("expired: %s", got.Status)
	}
	if _, err := h.p.Update(ctx, pl.ID, []model.StowPlanChange{pl.Changes[0].Change}, 0); probCode(err) != "stow_plan_not_ready" {
		t.Errorf("update discarded: %v", err)
	}
}

func TestStowPlanListAndDiscard(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	ctx := context.Background()
	a := h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki"}}})
	h.create(model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "books"}}})
	if err := h.p.Discard(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	ready, _, err := h.p.List(ctx, model.StowPlanReady, 10, "")
	if err != nil || len(ready) != 1 {
		t.Fatalf("ready stow plans %d %v", len(ready), err)
	}
	all, _, _ := h.p.List(ctx, "", 10, "")
	if len(all) != 2 || all[0].ID < all[1].ID {
		t.Errorf("list newest first: %d", len(all))
	}
	if _, err := h.p.Get(ctx, "pln_missing", 0); probCode(err) != "not_found" {
		t.Errorf("missing: %v", err)
	}
}

func TestStowPlanCachesSizes(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	req := model.StowPlanRequest{Changes: []model.StowPlanChange{{Op: "add", SupplyID: "wiki"}}}
	h.create(req)
	h.create(req)
	if h.src.checks != 1 {
		t.Errorf("checks = %d, want 1 (cached)", h.src.checks)
	}
	h.advance(11 * time.Minute)
	h.create(req)
	if h.src.checks != 2 {
		t.Errorf("checks = %d after the cache expired", h.src.checks)
	}
}

func TestResolve(t *testing.T) {
	h := newHarness(t)
	r, err := h.p.Resolve(context.Background(), "llm", "big", nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.DownloadBytes != 30*GB || r.StoredBytes != 30*GB || r.Accuracy != "exact" || *r.RAMBytes != 40*GB || *r.Version != "2026-01" {
		t.Errorf("%+v", r)
	}
	if err := apitest.Admin(t).ValidateValue("SizeResolution", r); err != nil {
		t.Error(err)
	}
	if _, err := h.p.Resolve(context.Background(), "nope", "", nil); probCode(err) != "not_found" {
		t.Errorf("unknown: %v", err)
	}
}

func TestRecheck(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 200*GB, 70*GB))
	e := h.stores("wiki", "nopic", "v1", 40*GB, nil)
	it, _ := h.snap.Supply("wiki")
	req := core.Request{Item: it, Variant: "nopic"}
	ver := &core.Version{ID: "2026-02", Files: []core.RemoteFile{{Name: "w.zim", Bytes: 40 * GB}}}
	ctx := context.Background()
	r, err := h.p.Recheck(ctx, e, req, ver, 0)
	if err != nil || !r.OK || r.DownloadBytes != 40*GB {
		t.Fatalf("%+v %v", r, err)
	}
	r, _ = h.p.Recheck(ctx, e, req, ver, 20*GB)
	if r.OK || r.ShortBytes != 10*GB || r.Reason != "needs 10.0 GB more on HarborA" {
		t.Errorf("%+v", r)
	}
	withSource := *it
	withSource.SourceCode = &manifest.SourceCode{URL: "https://example.org/{version}.tar.gz", ApproxBytes: 30_000_000}
	r, _ = h.p.Recheck(ctx, e, core.Request{Item: &withSource, Variant: "nopic"}, ver, 0)
	if r.DownloadBytes != 40*GB+30_000_000 {
		t.Errorf("stowed source not counted: %+v", r)
	}
	withSource.SourceCode.ApproxBytes = 60_000_000
	if r, _ = h.p.Recheck(ctx, e, core.Request{Item: &withSource, Variant: "nopic"}, ver, 0); r.DownloadBytes != 40*GB {
		t.Errorf("linked-only source counted: %+v", r)
	}
	h.vols.set("v1", func(v *model.Dock) { v.State = "offline" })
	if r, _ = h.p.Recheck(ctx, e, req, ver, 0); r.OK {
		t.Error("offline dock must not pass")
	}
}

func TestStorageOverviewAndTrend(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 800*GB), vol("v2", "HarborB", 500*GB, 400*GB))
	h.stores("wiki", "nopic", "v1", 40*GB, nil)
	h.stores("viewer", "default", "v1", GB, nil)
	ctx := context.Background()
	s, err := h.p.Storage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := apitest.Admin(t).ValidateValue("StorageOverview", s); err != nil {
		t.Fatal(err)
	}
	if len(s.Docks) != 2 || s.Docks[0].StoresUsedBytes != 41*GB || s.Docks[0].PeakBytes != 81*GB || s.Totals.CapacityBytes != 1500*GB {
		t.Errorf("%+v", s)
	}
	for i := 0; i < 3; i++ {
		if err := h.p.RecordTrend(ctx); err != nil {
			t.Fatal(err)
		}
		h.advance(24 * time.Hour)
	}
	pts, err := h.p.Trend(ctx, 90, "v1")
	if err != nil || len(pts) != 3 || pts[0].Date != "2026-03-01" || pts[0].StoresUsedBytes != 41*GB {
		t.Fatalf("%v %+v", err, pts)
	}
	for _, pt := range pts {
		if err := apitest.Admin(t).ValidateValue("StorageTrendPoint", pt); err != nil {
			t.Fatal(err)
		}
	}
	if pts, _ := h.p.Trend(ctx, 1, ""); len(pts) != 0 {
		t.Errorf("last day only (none recorded today): %+v", pts)
	}
	h.advance(100 * 24 * time.Hour)
	if err := h.p.RecordTrend(ctx); err != nil {
		t.Fatal(err)
	}
	if pts, _ := h.p.Trend(ctx, 90, ""); len(pts) != 2 {
		t.Errorf("old points are dropped: %+v", pts)
	}
}
