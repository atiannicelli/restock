package preflight

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

// Volumes lists the volumes harbord knows; *volumes.Manager satisfies it.
type Volumes interface {
	List() []model.Volume
}

// Applier carries out an applied plan: it adds, changes, moves and removes stock entries and queues their jobs.
type Applier interface {
	ApplyPlan(ctx context.Context, plan *model.Plan) ([]model.Job, error)
}

// Config wires the planner to the rest of the daemon.
type Config struct {
	DB       *store.DB
	Catalog  func() *catalog.Snapshot
	Registry *core.Registry
	Volumes  Volumes
	Settings func() model.Settings
	Bus      *events.Bus
	Log      *slog.Logger
	// Env returns the adapter environment for resolvers (no WorkDir needed).
	Env func() *core.Env
	// Credentials returns the stored credentials for an item, or nil.
	Credentials func(itemID string) *core.Credentials
	// GPUBudget returns the memory the GPU can use for models (default sysinfo.Budget).
	GPUBudget func() int64
	// Bandwidth returns the measured download speed in bytes per second, or 0 when unknown.
	Bandwidth func() int64
	// Available reports whether an item belongs to a phase this build implements (default: phase mvp).
	Available func(*catalog.Item) bool
	Now       func() time.Time
	// ResolveTimeout bounds one item's size resolution (default 2 minutes).
	ResolveTimeout time.Duration
	// Concurrency bounds parallel resolutions across all plans (default 4).
	Concurrency int
	// CacheTTL is how long a resolved size is reused (default 10 minutes).
	CacheTTL time.Duration
	// PlanTTL is how long an unapplied plan lives (default 24 hours).
	PlanTTL time.Duration
}

// Planner computes, stores and applies storage plans.
type Planner struct {
	cfg Config
	log *slog.Logger
	sem chan struct{}

	mu      sync.Mutex
	bg      context.Context
	waiters map[string]chan struct{}
	cache   map[string]*sized
	applyMu sync.Mutex
	kick    chan struct{}
}

// New makes a planner. Zero config fields get their defaults.
func New(cfg Config) *Planner {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Settings == nil {
		cfg.Settings = func() model.Settings { return model.DefaultSettings("") }
	}
	if cfg.GPUBudget == nil {
		cfg.GPUBudget = sysinfo.Budget
	}
	if cfg.Bandwidth == nil {
		cfg.Bandwidth = func() int64 { return 0 }
	}
	if cfg.Available == nil {
		cfg.Available = func(it *catalog.Item) bool {
			return it.Phase == "mvp" || it.Phase == "1" || catalog.ServiceShipped(it)
		}
	}
	if cfg.Env == nil {
		cfg.Env = func() *core.Env { return &core.Env{} }
	}
	if cfg.ResolveTimeout <= 0 {
		cfg.ResolveTimeout = 2 * time.Minute
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 4
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 10 * time.Minute
	}
	if cfg.PlanTTL <= 0 {
		cfg.PlanTTL = 24 * time.Hour
	}
	return &Planner{cfg: cfg, log: cfg.Log, sem: make(chan struct{}, cfg.Concurrency), bg: context.Background(),
		waiters: map[string]chan struct{}{}, cache: map[string]*sized{}, kick: make(chan struct{}, 1)}
}

type planDoc struct {
	model.Plan
	Internal planState `json:"_internal"`
}

type planState struct {
	Gen   int               `json:"gen"`
	Sizes map[string]*sized `json:"sizes,omitempty"`
	Basis basis             `json:"basis"`
}

type basis struct {
	Stock   string              `json:"stock"`
	Catalog string              `json:"catalog"`
	Volumes map[string]volBasis `json:"volumes"`
}

type volBasis struct {
	State string `json:"state"`
	Free  int64  `json:"free"`
	Used  int64  `json:"used"`
}

// background is the context resolves run under: Run's context once it started.
func (p *Planner) background() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bg
}

func (p *Planner) now() time.Time { return p.cfg.Now().UTC().Truncate(time.Second) }

func (p *Planner) load(ctx context.Context, id string) (*planDoc, error) {
	var d planDoc
	if err := p.cfg.DB.Get(ctx, store.KindPlan, id, &d); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, problem.NotFound("No such plan.")
		}
		return nil, err
	}
	normalise(&d.Plan)
	return &d, nil
}

func (p *Planner) save(ctx context.Context, d *planDoc) error {
	normalise(&d.Plan)
	if err := p.cfg.DB.Put(ctx, store.KindPlan, d.ID, d); err != nil {
		return err
	}
	p.mu.Lock()
	if ch, ok := p.waiters[d.ID]; ok {
		close(ch)
		delete(p.waiters, d.ID)
	}
	p.mu.Unlock()
	return nil
}

func (p *Planner) publish(typ string, data any) {
	if p.cfg.Bus != nil {
		p.cfg.Bus.Publish(typ, data)
	}
}

func normalise(pl *model.Plan) {
	if pl.Changes == nil {
		pl.Changes = []model.PlannedChange{}
	}
	if pl.Volumes == nil {
		pl.Volumes = []model.VolumePlan{}
	}
	if pl.Categories == nil {
		pl.Categories = []model.CategoryBytes{}
	}
	if pl.Models == nil {
		pl.Models = []model.PlanModel{}
	}
	if pl.Blockers == nil {
		pl.Blockers = []model.PlanIssue{}
	}
	if pl.Warnings == nil {
		pl.Warnings = []model.PlanIssue{}
	}
	if pl.Suggestions == nil {
		pl.Suggestions = []model.Suggestion{}
	}
	if pl.Acknowledgement.Reasons == nil {
		pl.Acknowledgement.Reasons = []string{}
	}
	for i := range pl.Volumes {
		if pl.Volumes[i].ByCategory == nil {
			pl.Volumes[i].ByCategory = []model.CategoryBytes{}
		}
	}
}

// waitFor blocks until the plan leaves resolving, wait elapses or ctx ends, then returns the plan.
func (p *Planner) waitFor(ctx context.Context, id string, wait time.Duration) (*model.Plan, error) {
	deadline := time.Now().Add(wait)
	for {
		p.mu.Lock()
		ch, ok := p.waiters[id]
		if !ok {
			ch = make(chan struct{})
			p.waiters[id] = ch
		}
		p.mu.Unlock()
		d, err := p.load(ctx, id)
		if err != nil {
			return nil, err
		}
		left := time.Until(deadline)
		if d.Status != model.PlanResolving || left <= 0 {
			return &d.Plan, nil
		}
		t := time.NewTimer(left)
		select {
		case <-ch:
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return &d.Plan, nil
		}
		t.Stop()
	}
}

// Create validates a plan request, stores the plan as resolving and starts resolving its sizes.
func (p *Planner) Create(ctx context.Context, req model.PlanRequest, wait time.Duration) (*model.Plan, error) {
	if len(req.Changes) == 0 && req.Kit == nil {
		return nil, problem.InvalidParams("A plan needs changes or a kit.", problem.FieldError{Pointer: "/changes", Message: "required"})
	}
	w, err := p.world(ctx)
	if err != nil {
		return nil, err
	}
	changes, err := p.expand(w, req, nil)
	if err != nil {
		return nil, err
	}
	now := p.now()
	d := &planDoc{Plan: model.Plan{ID: ids.New(ids.Plan), Status: model.PlanResolving, Fit: Unknown, CreatedAt: now,
		UpdatedAt: now, Changes: changes}}
	if req.Kit != nil {
		d.KitID = model.Ptr(req.Kit.ID)
	}
	exp := now.Add(p.cfg.PlanTTL)
	d.ExpiresAt = &exp
	p.mu.Lock()
	d.Internal.Gen = 1
	p.mu.Unlock()
	p.fill(w, d)
	if err := p.save(ctx, d); err != nil {
		return nil, err
	}
	p.publish(events.PlanUpdated, d.Plan)
	go p.resolve(d.ID, d.Internal.Gen)
	return p.waitFor(ctx, d.ID, wait)
}

// Get returns a plan, marking it stale first if the stock list, free space, catalog or volumes changed.
func (p *Planner) Get(ctx context.Context, id string, wait time.Duration) (*model.Plan, error) {
	if _, err := p.refreshStale(ctx, id); err != nil {
		return nil, err
	}
	return p.waitFor(ctx, id, wait)
}

// List returns plans newest first, optionally filtered by status.
func (p *Planner) List(ctx context.Context, status string, limit int, cursor string) ([]model.Plan, *string, error) {
	q := store.Query{Desc: true, Limit: limit, After: cursor}
	if status != "" {
		q.Where, q.Args = "json_extract(data, '$.status') = ?", []any{status}
	}
	plans, next, err := store.Page(ctx, p.cfg.DB, store.KindPlan, q, func(pl model.Plan) string { return pl.ID })
	for i := range plans {
		normalise(&plans[i])
	}
	return plans, next, err
}

func editable(d *planDoc) error {
	switch d.Status {
	case model.PlanApplied, model.PlanDiscarded:
		return problem.Conflict("plan_not_ready", "The plan was already "+d.Status+".")
	}
	return nil
}

// Update replaces the plan's changes and resolves it again; it also refreshes a stale plan.
func (p *Planner) Update(ctx context.Context, id string, changes []model.PlanChange, wait time.Duration) (*model.Plan, error) {
	if len(changes) == 0 {
		return nil, problem.InvalidParams("A plan needs changes.", problem.FieldError{Pointer: "/changes", Message: "required"})
	}
	w, err := p.world(ctx)
	if err != nil {
		return nil, err
	}
	p.applyMu.Lock()
	d, err := p.load(ctx, id)
	if err == nil {
		err = editable(d)
	}
	if err != nil {
		p.applyMu.Unlock()
		return nil, err
	}
	planned, err := p.expand(w, model.PlanRequest{Changes: changes}, d.Changes)
	if err != nil {
		p.applyMu.Unlock()
		return nil, err
	}
	d.Changes = planned
	if err := p.restart(ctx, w, d); err != nil {
		p.applyMu.Unlock()
		return nil, err
	}
	p.applyMu.Unlock()
	return p.waitFor(ctx, id, wait)
}

func (p *Planner) restart(ctx context.Context, w *world, d *planDoc) error {
	d.Status, d.Fit = model.PlanResolving, Unknown
	d.UpdatedAt = p.now()
	exp := d.UpdatedAt.Add(p.cfg.PlanTTL)
	d.ExpiresAt = &exp
	d.Internal.Gen++
	p.fill(w, d)
	if err := p.save(ctx, d); err != nil {
		return err
	}
	p.publish(events.PlanUpdated, d.Plan)
	go p.resolve(d.ID, d.Internal.Gen)
	return nil
}

// AcceptSuggestion adds a suggestion's change to the plan (replacing the change it targets) and resolves again.
func (p *Planner) AcceptSuggestion(ctx context.Context, planID, suggestionID string, wait time.Duration) (*model.Plan, error) {
	w, err := p.world(ctx)
	if err != nil {
		return nil, err
	}
	p.applyMu.Lock()
	d, err := p.load(ctx, planID)
	if err == nil {
		err = editable(d)
	}
	if err == nil && d.Status == model.PlanResolving {
		err = problem.Conflict("plan_not_ready", "The plan is still resolving.")
	}
	if err != nil {
		p.applyMu.Unlock()
		return nil, err
	}
	var s *model.Suggestion
	for i := range d.Suggestions {
		if d.Suggestions[i].ID == suggestionID {
			s = &d.Suggestions[i]
		}
	}
	if s == nil {
		p.applyMu.Unlock()
		return nil, problem.NotFound("No such suggestion.")
	}
	d.Changes = applySuggestion(d.Changes, *s)
	planned, err := p.expand(w, model.PlanRequest{Changes: userChanges(d.Changes)}, d.Changes)
	if err == nil {
		d.Changes = planned
		err = p.restart(ctx, w, d)
	}
	p.applyMu.Unlock()
	if err != nil {
		return nil, err
	}
	return p.waitFor(ctx, planID, wait)
}

// Discard marks a plan discarded.
func (p *Planner) Discard(ctx context.Context, id string) error {
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	d, err := p.load(ctx, id)
	if err != nil {
		return err
	}
	if d.Status == model.PlanApplied || d.Status == model.PlanDiscarded {
		return nil
	}
	d.Status, d.ExpiresAt, d.UpdatedAt = model.PlanDiscarded, nil, p.now()
	d.Internal.Gen++
	if err := p.save(ctx, d); err != nil {
		return err
	}
	p.publish(events.PlanUpdated, d.Plan)
	return nil
}

// Ack texts the user must confirm, by reason.
const (
	AckStorage = "I understand this may fill the drive"
	AckModel   = "I understand this model may not run well on this Mac"
	AckLicence = "I understand some items' licences are still under review"
)

// Apply checks the override and acknowledgement gate, then hands the plan to the applier and marks it applied.
func (p *Planner) Apply(ctx context.Context, id string, req model.ApplyPlanRequest, a Applier) (*model.Plan, []model.Job, error) {
	if _, err := p.refreshStale(ctx, id); err != nil {
		return nil, nil, err
	}
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	d, err := p.load(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if err := Gate(&d.Plan, req); err != nil {
		return nil, nil, err
	}
	jobs, err := a.ApplyPlan(ctx, &d.Plan)
	if err != nil {
		return nil, nil, err
	}
	d.Status, d.ExpiresAt, d.UpdatedAt = model.PlanApplied, nil, p.now()
	d.JobIDs = make([]string, 0, len(jobs))
	for _, j := range jobs {
		d.JobIDs = append(d.JobIDs, j.ID)
	}
	d.Internal.Gen++
	if err := p.save(ctx, d); err != nil {
		return nil, nil, err
	}
	p.publish(events.PlanUpdated, d.Plan)
	p.Kick()
	if jobs == nil {
		jobs = []model.Job{}
	}
	return &d.Plan, jobs, nil
}

// Gate enforces the apply rules: a ready plan, overridable blockers only with override, and the acknowledgement.
func Gate(pl *model.Plan, req model.ApplyPlanRequest) error {
	switch pl.Status {
	case model.PlanReady:
	case model.PlanStale:
		return problem.New(410, "plan_stale", "The stock list or free space changed. Refresh the plan and review it again.")
	default:
		return problem.Conflict("plan_not_ready", "The plan is "+pl.Status+".")
	}
	needsOverride := pl.Fit == Red
	for _, b := range pl.Blockers {
		if !b.Overridable {
			return problem.Conflict("plan_blocked", b.Message)
		}
		needsOverride = true
	}
	if needsOverride && !req.Override {
		return problem.Conflict("plan_blocked", "The plan doesn't fit. Accept a suggestion or apply it with an override.")
	}
	if pl.Acknowledgement.Required && req.Acknowledgement != pl.Acknowledgement.Text {
		return problem.New(422, "acknowledgement_required", "Confirm: "+pl.Acknowledgement.Text)
	}
	return nil
}

// Kick asks Run to re-check plans for staleness soon.
func (p *Planner) Kick() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

func canonical(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
