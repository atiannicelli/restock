package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/ask"
	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/preflight"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/scheduler"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

var (
	_ Planner = (*preflight.Planner)(nil)
	_ AI      = (*ask.Service)(nil)
)

// fakePipeline stores entries and jobs directly; the real pipeline is tested in its own package.
type fakePipeline struct {
	db     *store.DB
	mu     sync.Mutex
	paused bool
}

func (p *fakePipeline) UpdateEntry(ctx context.Context, id string, fn func(*model.StockEntry) error) (*model.StockEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var e model.StockEntry
	if err := p.db.Get(ctx, store.KindStock, id, &e); err != nil {
		return nil, err
	}
	if err := fn(&e); err != nil {
		return nil, err
	}
	return &e, p.db.Put(ctx, store.KindStock, id, &e)
}

func (p *fakePipeline) queue(ctx context.Context, id, kind string) (*model.Job, error) {
	var job *model.Job
	_, err := p.UpdateEntry(ctx, id, func(e *model.StockEntry) error {
		if e.CurrentJobID != nil {
			return problem.Conflict("job_already_running", "A job is already running.").With("job_id", *e.CurrentJobID)
		}
		job = &model.Job{ID: ids.New(ids.Job), StockID: id, ItemID: e.ItemID, Title: e.Title, Kind: kind, Trigger: "manual",
			State: model.JobQueued, Phases: []model.JobPhaseState{}, Attempt: 1, CreatedAt: time.Now().UTC()}
		e.CurrentJobID = &job.ID
		return p.db.Put(ctx, store.KindJob, job.ID, job)
	})
	return job, err
}

func (p *fakePipeline) Restock(ctx context.Context, id string, _ bool) (*model.Job, error) {
	return p.queue(ctx, id, "restock")
}

func (p *fakePipeline) Verify(ctx context.Context, id string) (*model.Job, error) {
	return p.queue(ctx, id, "verify")
}

func (p *fakePipeline) CancelJob(ctx context.Context, id string) (*model.Job, error) {
	var j model.Job
	if err := p.db.Get(ctx, store.KindJob, id, &j); err != nil {
		return nil, err
	}
	if j.State != model.JobQueued && j.State != model.JobRunning {
		return nil, problem.Conflict("job_finished", "The job has finished.")
	}
	j.State = model.JobCancelled
	return &j, p.db.Put(ctx, store.KindJob, id, &j)
}

func (p *fakePipeline) ApplyPlan(context.Context, *model.Plan) ([]model.Job, error) { return nil, nil }

func (p *fakePipeline) Queue() model.Queue {
	p.mu.Lock()
	defer p.mu.Unlock()
	return model.Queue{Paused: p.paused, Running: []model.Job{}, Queued: []model.Job{},
		Limits: model.QueueLimits{LargeDownloads: 1, SmallDownloads: 3, Builds: 1, LargeThresholdBytes: 1 << 30}}
}

func (p *fakePipeline) Pause(context.Context) (model.Queue, error) {
	p.mu.Lock()
	p.paused = true
	p.mu.Unlock()
	return p.Queue(), nil
}

func (p *fakePipeline) Resume(context.Context) (model.Queue, error) {
	p.mu.Lock()
	p.paused = false
	p.mu.Unlock()
	return p.Queue(), nil
}

func (p *fakePipeline) EnqueueScheduled(ctx context.Context, id, _ string) (*model.Job, error) {
	return p.queue(ctx, id, "restock")
}

type fakeServices struct{ started []string }

func (f *fakeServices) Services(ctx context.Context) []model.Service {
	var out []model.Service
	for _, id := range serviceIDs {
		s, _ := f.Service(ctx, id)
		out = append(out, *s)
	}
	return out
}

func (f *fakeServices) Service(_ context.Context, id string) (*model.Service, bool) {
	kind := "supervised"
	if id == "gateway" || id == "search" {
		kind = "builtin"
	}
	return &model.Service{ID: id, Title: id, Kind: kind, Phase: "mvp", State: "stopped"}, true
}

func (f *fakeServices) Start(ctx context.Context, id string) (*model.Service, error) {
	if id == "gateway" {
		return nil, problem.Conflict("service_not_controllable", "The gateway can't be stopped or started.")
	}
	f.started = append(f.started, id)
	s, _ := f.Service(ctx, id)
	s.State = "starting"
	return s, nil
}
func (f *fakeServices) Stop(ctx context.Context, id string) (*model.Service, error) {
	return f.Start(ctx, id)
}
func (f *fakeServices) Restart(ctx context.Context, id string) (*model.Service, error) {
	return f.Start(ctx, id)
}
func (f *fakeServices) OllamaState(context.Context) (string, *string, *bool) {
	v, gpu := "0.12.0", true
	return "running", &v, &gpu
}
func (f *fakeServices) LoadedModels(context.Context) ([]string, error) {
	return []string{"qwen3:0.6b"}, nil
}

type fakeAI struct {
	set     ask.AiSettings
	chatID  string
	patched json.RawMessage
}

func (a *fakeAI) AISettings(context.Context) (ask.AiSettings, error) { return a.set, nil }
func (a *fakeAI) PatchAISettings(_ context.Context, p json.RawMessage) (ask.AiSettings, error) {
	var in struct {
		MaxQueue *int `json:"max_queue"`
	}
	if err := json.Unmarshal(p, &in); err != nil {
		return a.set, err
	}
	if in.MaxQueue != nil {
		if *in.MaxQueue > 32 {
			return a.set, problem.InvalidParams("bad", problem.FieldError{Pointer: "/max_queue", Message: "at most 32"})
		}
		a.set.MaxQueue = *in.MaxQueue
	}
	a.patched = p
	return a.set, nil
}
func (a *fakeAI) AskStatus(context.Context) (bool, *string, int, int) { return true, nil, 0, 2 }
func (a *fakeAI) ChatModel(context.Context) *ask.Model {
	if a.chatID == "" {
		return nil
	}
	return &ask.Model{StockID: a.chatID}
}
func (a *fakeAI) EmbeddingChoice(context.Context) *ask.Model { return nil }

// tinySource sizes every item at 1 GB.
type tinySource struct{}

func (tinySource) Name() string { return "fake" }
func (tinySource) Check(context.Context, *core.Env, core.Request) (*core.Version, error) {
	return &core.Version{ID: "2026-01", Files: []core.RemoteFile{{Name: "f", Bytes: -1}}}, nil
}
func (tinySource) Fetch(context.Context, *core.Env, core.Request, *core.Version, string, core.Progress) error {
	return nil
}
func (tinySource) Verify(context.Context, *core.Env, core.Request, *core.Version, string) error {
	return nil
}
func (tinySource) Build(context.Context, *core.Env, core.Request, *core.Version, string, core.Progress) error {
	return nil
}
func (tinySource) Resolve(context.Context, *core.Env, core.Request, *core.Version) (*core.Size, error) {
	return &core.Size{DownloadBytes: 1 << 30, Accuracy: "exact"}, nil
}

type wave3 struct {
	*fixture
	pipe *fakePipeline
	svc  *fakeServices
	ai   *fakeAI
}

func newWave3(t *testing.T) *wave3 {
	f := newFixture(t)
	d := &f.srv.d
	w := &wave3{fixture: f, pipe: &fakePipeline{db: d.DB}, svc: &fakeServices{}, ai: &fakeAI{set: ask.DefaultAiSettings()}}
	snap := func() *catalog.Snapshot { return d.Catalog.Store.Snapshot() }
	d.Pipeline, d.Services, d.AI = w.pipe, w.svc, w.ai
	d.Scheduler = scheduler.New(scheduler.Config{DB: d.DB, Catalog: snap, Settings: d.Settings.Get, Stock: w.pipe,
		QueuePaused: func() bool { return w.pipe.Queue().Paused }, Bus: d.Bus, Log: d.Log})
	tiny := catalog.Item{ID: "tiny", Title: "Tiny", Category: "reference", Phase: "mvp",
		Source:         catalog.Source{Adapter: "fake", Config: json.RawMessage(`{}`)},
		Variants:       []catalog.Variant{{ID: "default", Title: "Default", Tier: "essential", ApproxBytes: 1 << 30}},
		DefaultVariant: "default", Size: catalog.Size{Resolver: "fake", Accuracy: "exact"}, Storage: catalog.Storage{Dir: "library"}}
	psnap := catalog.NewSnapshot(catalog.File{Version: "2026.01.1", Items: []catalog.Item{tiny}}, nil, "bundled")
	reg := core.NewRegistry()
	reg.AddAdapter(tinySource{})
	reg.AddResolver(tinySource{})
	d.Planner = preflight.New(preflight.Config{DB: d.DB, Catalog: func() *catalog.Snapshot { return psnap }, Registry: reg,
		Volumes: d.Volumes, Settings: d.Settings.Get, Bus: d.Bus, Log: d.Log, GPUBudget: func() int64 { return 16 << 30 }})
	return w
}

func (w *wave3) addEntry(t *testing.T, itemID, variant, state string) model.StockEntry {
	t.Helper()
	ctx := context.Background()
	it, ok := w.srv.d.Catalog.Store.Snapshot().Item(itemID)
	if !ok {
		t.Fatalf("no item %s", itemID)
	}
	vols := w.srv.d.Volumes.List()
	ver, n, now := "2026-01", int64(1<<30), time.Now().UTC()
	e := model.StockEntry{ID: ids.New(ids.Stock), ItemID: it.ID, Title: it.Title, Category: it.Category, Variant: variant,
		Params: model.Params{}, VolumeID: vols[0].ID, State: state, Version: &ver, Bytes: &n, LastRestockedAt: &now, AddedAt: now,
		Served: true}
	w.srv.d.Scheduler.Refresh(&e)
	if err := w.srv.d.DB.Put(ctx, store.KindStock, e.ID, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestStockJobsAndQueue(t *testing.T) {
	w := newWave3(t)
	ctx := context.Background()
	e := w.addEntry(t, "wikipedia-en", "", model.StockReady)
	w.addEntry(t, "overture-region", "", model.StockFailed)

	resp, b := w.do(t, "GET", "/stock", "")
	want(t, resp, 200, b)
	var list struct {
		Entries []model.StockEntry  `json:"entries"`
		Totals  struct{ Count int } `json:"totals"`
	}
	if err := json.Unmarshal(b, &list); err != nil || list.Totals.Count != 2 {
		t.Fatalf("%v %s", err, b)
	}
	resp, b = w.do(t, "GET", "/stock?state=failed&category=maps", "")
	want(t, resp, 200, b)
	if err := json.Unmarshal(b, &list); err != nil || list.Totals.Count != 1 || list.Entries[0].ItemID != "overture-region" {
		t.Fatalf("filtered: %s", b)
	}
	for _, p := range []string{"/stock?state=bogus", "/stock?category=bogus"} {
		resp, b = w.do(t, "GET", p, "")
		want(t, resp, 422, b)
	}
	resp, b = w.do(t, "GET", "/stock/"+e.ID, "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "GET", "/stock/stk_nope", "")
	want(t, resp, 404, b)

	resp, b = w.do(t, "PATCH", "/stock/"+e.ID, `{"label":"  Kitchen copy ","paused":true,"schedule":{"kind":"interval","every":"P7D"}}`)
	want(t, resp, 200, b)
	var got model.StockEntry
	json.Unmarshal(b, &got)
	if got.Label == nil || *got.Label != "Kitchen copy" || !got.Schedule.Paused || got.Schedule.Kind != "interval" || got.Schedule.Source != "user" {
		t.Fatalf("patched: %s", b)
	}
	resp, b = w.do(t, "PATCH", "/stock/"+e.ID, `{"label":null,"schedule":null}`)
	want(t, resp, 200, b)
	json.Unmarshal(b, &got)
	if got.Label != nil || got.Schedule.Source == "user" || !got.Schedule.Paused {
		t.Fatalf("cleared: %s", b)
	}
	for _, body := range []string{`{"variant":"mini"}`, `{"label":"` + strings.Repeat("x", 81) + `"}`, `{"paused":"yes"}`,
		`{"schedule":{"kind":"hourly"}}`} {
		resp, b = w.do(t, "PATCH", "/stock/"+e.ID, body)
		want(t, resp, 422, b)
	}

	resp, b = w.do(t, "POST", "/stock/"+e.ID+"/restock", `{"force":true}`)
	want(t, resp, 202, b)
	var job model.Job
	json.Unmarshal(b, &job)
	resp, b = w.do(t, "POST", "/stock/"+e.ID+"/verify", "")
	want(t, resp, 409, b)
	if !strings.Contains(string(b), job.ID) {
		t.Errorf("conflict should name the running job: %s", b)
	}
	w.srv.d.DB.AppendLog(ctx, store.KindJob, job.ID, "info", "checking")
	w.srv.d.DB.AppendLog(ctx, store.KindJob, job.ID, "warn", "slow mirror")
	resp, b = w.do(t, "GET", "/jobs/"+job.ID+"/log?tail=1", "")
	want(t, resp, 200, b)
	if lines := strings.Split(strings.TrimSpace(string(b)), "\n"); len(lines) != 1 || !strings.HasSuffix(lines[0], "WARN slow mirror") {
		t.Errorf("tail: %q", b)
	}
	resp, b = w.do(t, "GET", "/jobs?state=queued,running&stock_id="+e.ID, "")
	want(t, resp, 200, b)
	if !strings.Contains(string(b), job.ID) {
		t.Errorf("job list: %s", b)
	}
	resp, b = w.do(t, "GET", "/jobs?state=done", "")
	want(t, resp, 422, b)
	resp, b = w.do(t, "GET", "/jobs?item_id=wikipedia-en", "")
	want(t, resp, 200, b)
	if !strings.Contains(string(b), job.ID) {
		t.Errorf("jobs by item: %s", b)
	}
	resp, b = w.do(t, "GET", "/jobs?item_id=overture-region", "")
	want(t, resp, 200, b)
	if strings.Contains(string(b), job.ID) {
		t.Errorf("jobs of another item: %s", b)
	}
	resp, b = w.do(t, "GET", "/jobs?item_id=Not_An_Item", "")
	want(t, resp, 422, b)
	resp, b = w.do(t, "GET", "/jobs/"+job.ID, "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "POST", "/jobs/"+job.ID+"/cancel", "")
	want(t, resp, 202, b)
	resp, b = w.do(t, "POST", "/jobs/"+job.ID+"/cancel", "")
	want(t, resp, 409, b)
	resp, b = w.do(t, "GET", "/jobs/job_nope", "")
	want(t, resp, 404, b)

	from := "2025-12"
	for i, id := range []string{ids.New(ids.Job), ids.New(ids.Job)} {
		h := model.HistoryEvent{JobID: id, Kind: "restock", Trigger: "schedule", Result: "succeeded", Changed: true,
			FromVersion: &from, StartedAt: time.Now().UTC().Add(time.Duration(i) * time.Minute), FinishedAt: time.Now().UTC()}
		if err := w.srv.d.DB.Put(ctx, store.KindHistory, e.ID+"/"+id, &h); err != nil {
			t.Fatal(err)
		}
	}
	resp, b = w.do(t, "GET", "/stock/"+e.ID+"/history?limit=1", "")
	want(t, resp, 200, b)
	var hist struct {
		History []model.HistoryEvent `json:"history"`
		Next    *string              `json:"next_cursor"`
	}
	json.Unmarshal(b, &hist)
	if len(hist.History) != 1 || hist.Next == nil {
		t.Fatalf("history page: %s", b)
	}
	resp, b = w.do(t, "GET", "/stock/"+e.ID+"/history?limit=1&cursor="+*hist.Next, "")
	want(t, resp, 200, b)
	var hist2 struct {
		History []model.HistoryEvent `json:"history"`
	}
	json.Unmarshal(b, &hist2)
	if len(hist2.History) != 1 || hist2.History[0].JobID == hist.History[0].JobID {
		t.Fatalf("second page: %s", b)
	}

	resp, b = w.do(t, "GET", "/schedule?days=30", "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "POST", "/queue/pause", "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "GET", "/queue", "")
	want(t, resp, 200, b)
	if !strings.Contains(string(b), `"paused":true`) {
		t.Errorf("queue: %s", b)
	}
	resp, b = w.do(t, "POST", "/queue/resume", "")
	want(t, resp, 200, b)
}

func TestPlansAndStorage(t *testing.T) {
	w := newWave3(t)
	resp, b := w.do(t, "POST", "/plans?wait=10", `{"changes":[{"op":"add","item_id":"tiny"}]}`)
	want(t, resp, 201, b)
	var pl model.Plan
	if err := json.Unmarshal(b, &pl); err != nil {
		t.Fatal(err)
	}
	if pl.Status != model.PlanReady {
		t.Fatalf("plan not ready: %s", b)
	}
	resp, b = w.do(t, "GET", "/plans/"+pl.ID, "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "GET", "/plans?status=ready", "")
	want(t, resp, 200, b)
	if !strings.Contains(string(b), pl.ID) {
		t.Errorf("list: %s", b)
	}
	resp, b = w.do(t, "PATCH", "/plans/"+pl.ID+"?wait=10", `{"changes":[{"op":"add","item_id":"tiny","variant":"default"}]}`)
	want(t, resp, 200, b)
	resp, b = w.do(t, "PATCH", "/plans/"+pl.ID, `{}`)
	want(t, resp, 422, b)
	resp, b = w.do(t, "POST", "/plans/"+pl.ID+"/suggestions/sug_nope/accept", "")
	if resp.StatusCode != 404 && resp.StatusCode != 409 {
		t.Fatalf("accept unknown suggestion: %d %s", resp.StatusCode, b)
	}
	resp, b = w.do(t, "POST", "/plans/"+pl.ID+"/apply", `{}`)
	want(t, resp, 202, b)
	resp, b = w.do(t, "POST", "/plans/"+pl.ID+"/apply", `{}`)
	if resp.StatusCode != 409 && resp.StatusCode != 410 {
		t.Fatalf("second apply: %d %s", resp.StatusCode, b)
	}
	resp, b = w.do(t, "GET", "/plans/pln_nope", "")
	want(t, resp, 404, b)
	resp, b = w.do(t, "GET", "/plans?wait=999", "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "GET", "/plans/"+pl.ID+"?wait=999", "")
	want(t, resp, 422, b)

	resp, b = w.do(t, "POST", "/plans", `{"changes":[{"op":"add","item_id":"tiny"}]}`)
	want(t, resp, 201, b)
	json.Unmarshal(b, &pl)
	resp, b = w.do(t, "DELETE", "/plans/"+pl.ID, "")
	want(t, resp, 204, b)

	resp, b = w.do(t, "GET", "/storage", "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "GET", "/storage/trend?days=7", "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "GET", "/storage/trend?days=91", "")
	want(t, resp, 422, b)
}

func TestServicesAndAI(t *testing.T) {
	w := newWave3(t)
	resp, b := w.do(t, "GET", "/services", "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "GET", "/services/kiwix", "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "GET", "/services/nope", "")
	want(t, resp, 404, b)
	resp, b = w.do(t, "POST", "/services/kiwix/restart", "")
	want(t, resp, 202, b)
	resp, b = w.do(t, "POST", "/services/gateway/stop", "")
	want(t, resp, 409, b)
	if len(w.svc.started) != 1 {
		t.Errorf("actions: %v", w.svc.started)
	}
	resp, b = w.do(t, "GET", "/services/kiwix/log?tail=5", "")
	want(t, resp, 200, b)

	m := w.addEntry(t, "ollama-qwen3", "8b", model.StockReady)
	w.ai.chatID = m.ID
	resp, b = w.do(t, "GET", "/ai", "")
	want(t, resp, 200, b)
	var st aiState
	json.Unmarshal(b, &st)
	if len(st.Models) != 1 || st.Models[0].OllamaName != "qwen3:8b" || st.Models[0].Loaded || st.ChatModel == nil ||
		*st.ChatModel != m.ID || st.Ollama.State != "running" || st.Ask.Sessions != 2 {
		t.Fatalf("ai state: %s", b)
	}
	resp, b = w.do(t, "GET", "/ai/settings", "")
	want(t, resp, 200, b)
	resp, b = w.do(t, "PATCH", "/ai/settings", `{"max_queue":4}`)
	want(t, resp, 200, b)
	if w.ai.set.MaxQueue != 4 {
		t.Errorf("patch not applied: %s", b)
	}
	resp, b = w.do(t, "PATCH", "/ai/settings", `{"max_queue":64}`)
	want(t, resp, 422, b)

	resp, b = w.do(t, "GET", "/ai/recommendations", "")
	want(t, resp, 200, b)
	var rec struct {
		GPUBudget int64              `json:"gpu_budget_bytes"`
		Recs      []aiRecommendation `json:"recommendations"`
	}
	json.Unmarshal(b, &rec)
	recommended := map[string]int{}
	for _, r := range rec.Recs {
		if r.Recommended {
			recommended[r.Role]++
			if r.Fit != "fits" {
				t.Errorf("recommended %s/%s does not fit", r.ItemID, r.Variant)
			}
		}
		if r.ItemID == "ollama-qwen3" && r.Variant == "8b" && r.Role == "ask" && !r.Stocked {
			t.Error("stocked model not marked")
		}
	}
	for role, n := range recommended {
		if n != 1 {
			t.Errorf("role %s has %d recommendations", role, n)
		}
	}
	if rec.GPUBudget > 8<<30 && recommended["ask"] == 0 {
		t.Errorf("no ask recommendation with a %d byte budget", rec.GPUBudget)
	}
}

func TestNotRunning(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/queue", "/services", "/ai", "/storage", "/schedule"} {
		resp, b := f.do(t, "GET", p, "")
		want(t, resp, 500, b)
	}
	if err := errors.New("x"); notFound(err, "y") != err {
		t.Error("notFound must pass other errors through")
	}
}
