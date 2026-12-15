package preflight

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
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

type fakeVolumes struct {
	mu   sync.Mutex
	vols []model.Volume
}

func (f *fakeVolumes) List() []model.Volume {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.Volume(nil), f.vols...)
}

func (f *fakeVolumes) set(id string, fn func(*model.Volume)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.vols {
		if f.vols[i].ID == id {
			fn(&f.vols[i])
		}
	}
}

func vol(id, name string, capacity, free int64) model.Volume {
	return model.Volume{ID: id, Name: name, Kind: "external", Filesystem: "apfs", State: "online", Adopted: true,
		CapacityBytes: capacity, FreeBytes: free, Issues: []string{}}
}

func testCatalog() *catalog.Snapshot {
	item := func(id, title, category string, variants ...catalog.Variant) catalog.Item {
		return catalog.Item{ID: id, Title: title, Category: category, Phase: "mvp",
			Source:   catalog.Source{Adapter: "fake", Config: json.RawMessage(`{"themes":["a","b","c"]}`)},
			Variants: variants, DefaultVariant: variants[0].ID, Size: catalog.Size{Resolver: "fake", Accuracy: "exact"},
			Storage: catalog.Storage{Dir: category}}
	}
	wiki := item("wiki", "Wikipedia", "reference",
		catalog.Variant{ID: "maxi", Title: "Full", Tier: "comprehensive", ApproxBytes: 100 * GB},
		catalog.Variant{ID: "nopic", Title: "No pictures", Tier: "standard", ApproxBytes: 40 * GB},
		catalog.Variant{ID: "mini", Title: "Intros", Tier: "essential", ApproxBytes: 10 * GB})
	maps := item("maps", "Overture", "maps",
		catalog.Variant{ID: "standard", Title: "Adds buildings", Tier: "standard", ApproxBytes: 20 * GB},
		catalog.Variant{ID: "essential", Title: "Roads", Tier: "essential", ApproxBytes: 10 * GB, Source: json.RawMessage(`{"themes":["a","b"]}`)})
	maps.Params = []catalog.Param{{Name: "region", Type: "region", Title: "Region", Required: true}}
	maps.Requires = []string{"viewer"}
	viewer := item("viewer", "Map viewer", "runtime", catalog.Variant{ID: "default", ApproxBytes: 1 * GB})
	llm := item("llm", "Llama", "ai", catalog.Variant{ID: "big", Title: "70B", ApproxBytes: 30 * GB, RAMBytes: 40 * GB},
		catalog.Variant{ID: "small", Title: "8B", ApproxBytes: 3 * GB, RAMBytes: 4 * GB})
	llm.Model = &catalog.Model{Family: "llama"}
	later := item("later", "Later", "reference", catalog.Variant{ID: "default", ApproxBytes: GB})
	later.Phase = "2"
	books := item("books", "Books", "books", catalog.Variant{ID: "default", ApproxBytes: 2 * GB})
	books.Licence.Review = true
	return catalog.NewSnapshot(catalog.File{Version: "2026.01.1", Items: []catalog.Item{wiki, maps, viewer, llm, later, books},
		Kits: []catalog.Kit{{ID: "starter", Title: "Starter", Items: []catalog.KitEntry{
			{Item: "wiki", Variant: "nopic"},
			{Item: "maps", Params: map[string]any{"region": "ask"}},
		}}}}, nil, "bundled")
}

type harness struct {
	t    *testing.T
	p    *Planner
	db   *store.DB
	src  *fakeSource
	vols *fakeVolumes
	snap *catalog.Snapshot
	bus  *events.Bus
	now  time.Time
	mu   sync.Mutex
}

func newHarness(t *testing.T, vols ...model.Volume) *harness {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h := &harness{t: t, db: db, vols: &fakeVolumes{vols: vols}, snap: testCatalog(), bus: events.NewBus(),
		now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		src: &fakeSource{bytes: map[string]int64{
			"wiki/maxi": 100 * GB, "wiki/nopic": 40 * GB, "wiki/mini": 10 * GB,
			"maps/standard": 20 * GB, "maps/essential": 10 * GB, "viewer/default": GB,
			"llm/big": 30 * GB, "llm/small": 3 * GB, "llm2/small": 3 * GB, "books/default": 2 * GB,
		}, errs: map[string]error{}}}
	reg := core.NewRegistry()
	reg.AddAdapter(h.src)
	reg.AddResolver(h.src)
	h.p = New(Config{DB: db, Catalog: func() *catalog.Snapshot { return h.snap }, Registry: reg, Volumes: h.vols, Bus: h.bus,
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

func (h *harness) create(req model.PlanRequest) *model.Plan {
	h.t.Helper()
	pl, err := h.p.Create(context.Background(), req, 5*time.Second)
	if err != nil {
		h.t.Fatalf("create: %v", err)
	}
	if pl.Status != model.PlanReady {
		h.t.Fatalf("status = %s", pl.Status)
	}
	h.valid(pl)
	return pl
}

func (h *harness) valid(pl *model.Plan) {
	h.t.Helper()
	if err := apitest.Admin(h.t).ValidateValue("Plan", pl); err != nil {
		h.t.Fatalf("plan doesn't match the contract: %v", err)
	}
}

func (h *harness) stock(itemID, variant, volID string, bytes int64, params model.Params) *model.StockEntry {
	h.t.Helper()
	it, _ := h.snap.Item(itemID)
	e := &model.StockEntry{ID: ids.New(ids.Stock), ItemID: itemID, Title: it.Title, Category: it.Category, Variant: variant,
		Params: params, VolumeID: volID, State: model.StockReady, Bytes: model.Ptr(bytes), AddedAt: h.now}
	if err := h.db.Put(context.Background(), store.KindStock, e.ID, e); err != nil {
		h.t.Fatal(err)
	}
	return e
}

func codes(issues []model.PlanIssue) []string {
	var out []string
	for _, i := range issues {
		out = append(out, i.Code)
	}
	return out
}

func has(issues []model.PlanIssue, code string) bool {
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

type fakeApplier struct{ plans []*model.Plan }

func (a *fakeApplier) ApplyPlan(_ context.Context, pl *model.Plan) ([]model.Job, error) {
	a.plans = append(a.plans, pl)
	return []model.Job{{ID: "job_1"}}, nil
}

func TestPlanAddFits(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	h.p.cfg.Bandwidth = func() int64 { return 100_000_000 }
	pl := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki", Variant: "nopic"}}})
	if pl.Fit != Green || len(pl.Blockers) != 0 {
		t.Fatalf("fit %s blockers %v", pl.Fit, codes(pl.Blockers))
	}
	c := pl.Changes[0]
	if c.VolumeID != "v1" || c.Resolution.State != "resolved" || c.Resolution.StoredBytes != 40*GB || c.Resolution.Accuracy != "exact" {
		t.Fatalf("change %+v", c)
	}
	if *c.Resolution.Version != "2026-01" || c.AddedBy != "user" || c.Title != "Wikipedia" {
		t.Errorf("change %+v", c)
	}
	v := pl.Volumes[0]
	if v.SteadyBytes != 40*GB || v.PeakBytes != 80*GB || v.ReserveBytes != 100*GB || v.HeadroomBytes != 900*GB-180*GB {
		t.Errorf("volume %+v", v)
	}
	if pl.Totals.DownloadBytes != 40*GB || pl.Totals.StoredDeltaBytes != 40*GB || pl.Totals.BandwidthSource != "measured" ||
		*pl.Totals.EstimatedSeconds != 400 {
		t.Errorf("totals %+v", pl.Totals)
	}
	if pl.Acknowledgement.Required || pl.Acknowledgement.Text != "" || pl.ExpiresAt == nil || !pl.ExpiresAt.Equal(h.now.Add(24*time.Hour)) {
		t.Errorf("ack %+v expires %v", pl.Acknowledgement, pl.ExpiresAt)
	}
	a := &fakeApplier{}
	applied, jobs, err := h.p.Apply(context.Background(), pl.ID, model.ApplyPlanRequest{}, a)
	if err != nil || applied.Status != model.PlanApplied || len(jobs) != 1 || applied.JobIDs[0] != "job_1" {
		t.Fatalf("apply: %v %+v", err, applied)
	}
	if _, _, err := h.p.Apply(context.Background(), pl.ID, model.ApplyPlanRequest{}, a); probCode(err) != "plan_not_ready" {
		t.Errorf("second apply: %v", err)
	}
}

func TestPlanRedGateAndSuggestions(t *testing.T) {
	h := newHarness(t, vol("v1", "Small", 200*GB, 150*GB), vol("v2", "Big", 2000*GB, 1900*GB))
	h.stock("books", "default", "v1", 2*GB, nil)
	pl := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki", VolumeID: "v1"}}})
	// need 100 stored + 100 next download + 2 books + 20 reserve > 152 available
	if pl.Fit != Red || !has(pl.Blockers, "volume_full") || !pl.Blockers[0].Overridable {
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
	if mv, ok := kinds["move_volume"]; !ok || mv.Change.VolumeID != "v2" || !mv.Resolves {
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
	if _, _, err := h.p.Apply(ctx, pl.ID, model.ApplyPlanRequest{}, a); probCode(err) != "plan_blocked" {
		t.Errorf("no override: %v", err)
	}
	if _, _, err := h.p.Apply(ctx, pl.ID, model.ApplyPlanRequest{Override: true}, a); probCode(err) != "acknowledgement_required" {
		t.Errorf("no ack: %v", err)
	}
	if _, _, err := h.p.Apply(ctx, pl.ID, model.ApplyPlanRequest{Override: true, Acknowledgement: AckStorage}, a); err != nil {
		t.Errorf("override: %v", err)
	}

	pl = h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki", VolumeID: "v1"}}})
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

func TestPlanOfflineFallsBackToEstimate(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	h.src.errs["wiki"] = core.ErrOffline
	pl := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki", Variant: "mini"}}})
	r := pl.Changes[0].Resolution
	if r.State != "resolved" || !r.Fallback || r.Accuracy != "estimate" || r.StoredBytes != 10*GB || r.Version != nil {
		t.Errorf("resolution %+v", r)
	}
	if !has(pl.Warnings, "size_estimate") || !pl.Totals.HasEstimates || pl.Totals.BandwidthSource != "unknown" || pl.Totals.EstimatedSeconds != nil {
		t.Errorf("warnings %v totals %+v", codes(pl.Warnings), pl.Totals)
	}
}

func TestPlanResolveErrors(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	h.src.errs["wiki"] = core.ErrNotFound
	h.src.errs["books"] = core.ErrCredentials
	pl := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki"}, {Op: "add", ItemID: "books"}}})
	if !has(pl.Blockers, "resolve_failed") || !has(pl.Blockers, "credentials_required") || pl.Changes[0].Resolution.State != "failed" {
		t.Errorf("blockers %v", codes(pl.Blockers))
	}
	if !has(pl.Warnings, "licence_review") || pl.Acknowledgement.Text != AckLicence {
		t.Errorf("warnings %v ack %+v", codes(pl.Warnings), pl.Acknowledgement)
	}
	if _, _, err := h.p.Apply(context.Background(), pl.ID, model.ApplyPlanRequest{Override: true, Acknowledgement: AckLicence}, &fakeApplier{}); probCode(err) != "plan_blocked" {
		t.Errorf("non-overridable blockers must block: %v", err)
	}
}

func TestPlanValidation(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	ctx := context.Background()
	tests := []struct {
		name string
		req  model.PlanRequest
		code string
	}{
		{"empty", model.PlanRequest{}, "invalid_params"},
		{"unknown item", model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "nope"}}}, "invalid_params"},
		{"unknown variant", model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki", Variant: "x"}}}, "invalid_params"},
		{"missing region", model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "maps"}}}, "invalid_params"},
		{"unknown entry", model.PlanRequest{Changes: []model.PlanChange{{Op: "remove", StockID: "stk_x"}}}, "invalid_params"},
		{"later phase", model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "later"}}}, "item_not_available"},
		{"kit without region", model.PlanRequest{Kit: &model.KitSelection{ID: "starter"}}, "invalid_params"},
	}
	for _, tc := range tests {
		if _, err := h.p.Create(ctx, tc.req, 0); probCode(err) != tc.code {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestPlanAddsHiddenCompanion(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	// A hidden model item that requires llm: adding llm should pull it in automatically.
	h.snap = h.snap.WithCustom([]catalog.Item{{
		ID: "llm-models", Title: "LLM models", Category: "ai", Phase: "mvp", Hidden: true,
		DefaultVariant: "default", Variants: []catalog.Variant{{ID: "default", Title: "default", ApproxBytes: 5 * GB}},
		Size: catalog.Size{Resolver: "declared", Accuracy: "exact"}, Requires: []string{"llm"},
	}})
	pl := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "llm"}}})
	got := []string{}
	for _, c := range pl.Changes {
		got = append(got, c.ItemID+":"+c.AddedBy)
	}
	if strings.Join(got, ",") != "llm:user,llm-models:requires" {
		t.Fatalf("changes %v", got)
	}
	if pl.Changes[1].VolumeID != "v1" {
		t.Errorf("companion volume %q", pl.Changes[1].VolumeID)
	}
	// Not added again when already stocked.
	h.stock("llm-models", "default", "v1", 5*GB, nil)
	pl = h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "llm"}}})
	if len(pl.Changes) != 1 || pl.Changes[0].ItemID != "llm" {
		t.Fatalf("companion re-added: %+v", pl.Changes)
	}
}

func TestPlanKitAndRequires(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	region := map[string]any{"id": "us-ma", "name": "Massachusetts", "bbox": []float64{-73.5, 41.2, -69.9, 42.9}}
	pl := h.create(model.PlanRequest{Kit: &model.KitSelection{ID: "starter", Params: model.Params{"region": region}}})
	if pl.KitID == nil || *pl.KitID != "starter" || len(pl.Changes) != 3 {
		t.Fatalf("kit %v changes %+v", pl.KitID, pl.Changes)
	}
	got := []string{}
	for _, c := range pl.Changes {
		got = append(got, c.ItemID+":"+c.AddedBy)
	}
	if strings.Join(got, ",") != "wiki:kit,viewer:requires,maps:kit" {
		t.Errorf("changes %v", got)
	}
	if pl.Changes[2].Title != "Overture – Massachusetts" || pl.Changes[1].VolumeID != "v1" {
		t.Errorf("title %q", pl.Changes[2].Title)
	}
	v := pl.Volumes[0]
	if v.OverheadBytes != GB || v.SteadyBytes != 60*GB {
		t.Errorf("overhead %d steady %d", v.OverheadBytes, v.SteadyBytes)
	}

	// Once stocked, the kit's entries and the runtime aren't added again; a duplicate add is blocked.
	h.stock("wiki", "nopic", "v1", 40*GB, nil)
	h.stock("viewer", "default", "v1", GB, nil)
	pl = h.create(model.PlanRequest{Kit: &model.KitSelection{ID: "starter", Params: model.Params{"region": region}}})
	if len(pl.Changes) != 1 || pl.Changes[0].ItemID != "maps" {
		t.Errorf("changes %+v", pl.Changes)
	}
	pl = h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki", Variant: "mini"}}})
	if !has(pl.Blockers, "duplicate_entry") {
		t.Errorf("blockers %v", codes(pl.Blockers))
	}
}

func TestPlanModels(t *testing.T) {
	fast := vol("v2", "Fast", 1000*GB, 900*GB)
	fast.Fast = true
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB), fast)
	pl := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "llm", VolumeID: "v2"}}})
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
	if _, _, err := h.p.Apply(context.Background(), pl.ID, model.ApplyPlanRequest{Override: true, Acknowledgement: AckModel}, &fakeApplier{}); err != nil {
		t.Errorf("override model: %v", err)
	}

	h.stock("llm", "small", "v2", 3*GB, nil)
	pl = h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "change", StockID: firstStock(t, h), Variant: "small"}}})
	if pl.Changes[0].VolumeID != "v2" {
		t.Errorf("change volume %s", pl.Changes[0].VolumeID)
	}
	h2 := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB), fast)
	h2.stock("llm", "small", "v2", 3*GB, nil)
	h2.snap = h2.snap.WithCustom([]catalog.Item{func() catalog.Item {
		it, _ := h2.snap.Item("llm")
		c := *it
		c.ID = "llm2"
		return c
	}()})
	pl = h2.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "llm2", Variant: "small", VolumeID: "v1"}}})
	if !has(pl.Blockers, "models_split") || !has(pl.Warnings, "slow_volume") {
		t.Errorf("blockers %v warnings %v", codes(pl.Blockers), codes(pl.Warnings))
	}
	pl = h2.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "llm2", Variant: "small"}}})
	if pl.Changes[0].VolumeID != "v2" || has(pl.Blockers, "models_split") {
		t.Errorf("models go with the other models: %s %v", pl.Changes[0].VolumeID, codes(pl.Blockers))
	}
}

func firstStock(t *testing.T, h *harness) string {
	es, err := store.List[model.StockEntry](context.Background(), h.db, store.KindStock, store.Query{})
	if err != nil || len(es) == 0 {
		t.Fatal(err)
	}
	return es[0].ID
}

func TestPlanReplacementAndRemoval(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 300*GB, 50*GB))
	wiki := h.stock("wiki", "maxi", "v1", 100*GB, nil)
	books := h.stock("books", "default", "v1", 30*GB, nil)

	pl := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "change", StockID: wiki.ID, Variant: "nopic"}}})
	c := pl.Changes[0]
	if c.Resolution.DeltaStoredBytes != -60*GB || c.Resolution.DownloadBytes != 40*GB {
		t.Errorf("resolution %+v", c.Resolution)
	}
	v := pl.Volumes[0]
	// The old 100 GB stays live while the 40 GB download lands: peak extra is max(100, 30 for books).
	if v.SteadyBeforeBytes != 130*GB || v.SteadyBytes != 70*GB || v.PeakExtraBytes != 100*GB || v.PeakExtraFrom.ChangeID != c.ChangeID {
		t.Errorf("volume %+v", v)
	}
	if pl.Totals.DownloadBytes != 40*GB || pl.Totals.StoredDeltaBytes != -60*GB {
		t.Errorf("totals %+v", pl.Totals)
	}

	// The volume is already over its budget (130 + 100 + 30 reserve > 180); removing books lowers the need, so
	// the plan isn't blocked even though the volume stays red.
	pl = h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "remove", StockID: books.ID}}})
	if pl.Volumes[0].Fit != Red || pl.Fit != Amber || len(pl.Blockers) != 0 || pl.Changes[0].Resolution.State != "not_needed" ||
		pl.Totals.StoredDeltaBytes != -30*GB || pl.Totals.DownloadBytes != 0 {
		t.Errorf("fit %s/%s blockers %v %+v", pl.Fit, pl.Volumes[0].Fit, codes(pl.Blockers), pl.Totals)
	}
}

func TestPlanMoveModelsTogether(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB), vol("v2", "HarborB", 1000*GB, 900*GB))
	h.snap = h.snap.WithCustom([]catalog.Item{func() catalog.Item {
		it, _ := h.snap.Item("llm")
		c := *it
		c.ID = "llm2"
		return c
	}()})
	a := h.stock("llm", "small", "v1", 3*GB, nil)
	h.stock("llm2", "small", "v1", 3*GB, nil)
	pl := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "move", StockID: a.ID, VolumeID: "v2"}}})
	if len(pl.Changes) != 2 || pl.Changes[1].Change.Op != "move" || pl.Changes[1].AddedBy != "requires" || has(pl.Blockers, "models_split") {
		t.Fatalf("changes %+v blockers %v", pl.Changes, codes(pl.Blockers))
	}
	for _, v := range pl.Volumes {
		want := int64(0)
		if v.VolumeID == "v2" {
			want = 6 * GB
		}
		if v.SteadyBytes != want {
			t.Errorf("%s steady %d", v.VolumeID, v.SteadyBytes)
		}
	}
	if pl.Totals.DownloadBytes != 0 {
		t.Errorf("moves download nothing: %+v", pl.Totals)
	}
}

func TestPlanStaleAndRefresh(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	ctx := context.Background()
	ch, _, _, cancel := h.bus.Subscribe([]string{events.PlanStale}, 0)
	defer cancel()
	pl := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki"}}})

	h.vols.set("v1", func(v *model.Volume) { v.FreeBytes -= GB / 2 })
	if got, _ := h.p.Get(ctx, pl.ID, 0); got.Status != model.PlanReady {
		t.Errorf("small free-space churn made it %s", got.Status)
	}
	h.vols.set("v1", func(v *model.Volume) { v.FreeBytes -= 50 * GB })
	got, _ := h.p.Get(ctx, pl.ID, 0)
	if got.Status != model.PlanStale {
		t.Fatalf("status %s", got.Status)
	}
	select {
	case ev := <-ch:
		if d := ev.Data.(map[string]string); d["reason"] != StaleFreeSpace || d["plan_id"] != pl.ID {
			t.Errorf("event %+v", ev.Data)
		}
	case <-time.After(time.Second):
		t.Error("no plan.stale event")
	}
	if _, _, err := h.p.Apply(ctx, pl.ID, model.ApplyPlanRequest{}, &fakeApplier{}); probCode(err) != "plan_stale" {
		t.Errorf("apply stale: %v", err)
	}
	upd, err := h.p.Update(ctx, pl.ID, []model.PlanChange{pl.Changes[0].Change}, 5*time.Second)
	if err != nil || upd.Status != model.PlanReady || upd.Changes[0].ChangeID != pl.Changes[0].ChangeID {
		t.Fatalf("refresh: %v %+v", err, upd)
	}

	h.stock("books", "default", "v1", GB, nil)
	h.p.Sweep(ctx)
	if got, _ := h.p.Get(ctx, pl.ID, 0); got.Status != model.PlanStale {
		t.Errorf("stock change: %s", got.Status)
	}

	h.advance(25 * time.Hour)
	if got, _ := h.p.Get(ctx, pl.ID, 0); got.Status != model.PlanDiscarded {
		t.Errorf("expired: %s", got.Status)
	}
	if _, err := h.p.Update(ctx, pl.ID, []model.PlanChange{pl.Changes[0].Change}, 0); probCode(err) != "plan_not_ready" {
		t.Errorf("update discarded: %v", err)
	}
}

func TestPlanListAndDiscard(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	ctx := context.Background()
	a := h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki"}}})
	h.create(model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "books"}}})
	if err := h.p.Discard(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	ready, _, err := h.p.List(ctx, model.PlanReady, 10, "")
	if err != nil || len(ready) != 1 {
		t.Fatalf("ready plans %d %v", len(ready), err)
	}
	all, _, _ := h.p.List(ctx, "", 10, "")
	if len(all) != 2 || all[0].ID < all[1].ID {
		t.Errorf("list newest first: %d", len(all))
	}
	if _, err := h.p.Get(ctx, "pln_missing", 0); probCode(err) != "not_found" {
		t.Errorf("missing: %v", err)
	}
}

func TestPlanCachesSizes(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 900*GB))
	req := model.PlanRequest{Changes: []model.PlanChange{{Op: "add", ItemID: "wiki"}}}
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
	e := h.stock("wiki", "nopic", "v1", 40*GB, nil)
	it, _ := h.snap.Item("wiki")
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
	withSource.SourceCode = &catalog.SourceCode{URL: "https://example.org/{version}.tar.gz", ApproxBytes: 30_000_000}
	r, _ = h.p.Recheck(ctx, e, core.Request{Item: &withSource, Variant: "nopic"}, ver, 0)
	if r.DownloadBytes != 40*GB+30_000_000 {
		t.Errorf("stocked source not counted: %+v", r)
	}
	withSource.SourceCode.ApproxBytes = 60_000_000
	if r, _ = h.p.Recheck(ctx, e, core.Request{Item: &withSource, Variant: "nopic"}, ver, 0); r.DownloadBytes != 40*GB {
		t.Errorf("linked-only source counted: %+v", r)
	}
	h.vols.set("v1", func(v *model.Volume) { v.State = "offline" })
	if r, _ = h.p.Recheck(ctx, e, req, ver, 0); r.OK {
		t.Error("offline volume must not pass")
	}
}

func TestStorageOverviewAndTrend(t *testing.T) {
	h := newHarness(t, vol("v1", "HarborA", 1000*GB, 800*GB), vol("v2", "HarborB", 500*GB, 400*GB))
	h.stock("wiki", "nopic", "v1", 40*GB, nil)
	h.stock("viewer", "default", "v1", GB, nil)
	ctx := context.Background()
	s, err := h.p.Storage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := apitest.Admin(t).ValidateValue("StorageOverview", s); err != nil {
		t.Fatal(err)
	}
	if len(s.Volumes) != 2 || s.Volumes[0].RestockUsedBytes != 41*GB || s.Volumes[0].PeakBytes != 81*GB || s.Totals.CapacityBytes != 1500*GB {
		t.Errorf("%+v", s)
	}
	for i := 0; i < 3; i++ {
		if err := h.p.RecordTrend(ctx); err != nil {
			t.Fatal(err)
		}
		h.advance(24 * time.Hour)
	}
	pts, err := h.p.Trend(ctx, 90, "v1")
	if err != nil || len(pts) != 3 || pts[0].Date != "2026-03-01" || pts[0].RestockUsedBytes != 41*GB {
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
