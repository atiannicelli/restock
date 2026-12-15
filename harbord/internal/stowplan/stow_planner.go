package stowplan

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

// Docks lists the docks harbord knows; *docks.Manager satisfies it.
type Docks interface {
	List() []model.Dock
}

// Applier carries out an applied stow plan: it adds, changes, moves and removes store entries and queues their jobs.
type Applier interface {
	ApplyStowPlan(ctx context.Context, stowPlan *model.StowPlan) ([]model.Job, error)
}

// Config wires the stow planner to the rest of the daemon.
type Config struct {
	DB       *store.DB
	Manifest func() *manifest.Snapshot
	Registry *core.Registry
	Docks    Docks
	Settings func() model.Settings
	Bus      *events.Bus
	Log      *slog.Logger
	// Env returns the adapter environment for resolvers (no WorkDir needed).
	Env func() *core.Env
	// Credentials returns the stored credentials for an item, or nil.
	Credentials func(supplyID string) *core.Credentials
	// GPUBudget returns the memory the GPU can use for models (default sysinfo.Budget).
	GPUBudget func() int64
	// Bandwidth returns the measured download speed in bytes per second, or 0 when unknown.
	Bandwidth func() int64
	// Available reports whether an item belongs to a phase this build implements (default: phase mvp).
	Available func(*manifest.Supply) bool
	Now       func() time.Time
	// ResolveTimeout bounds one item's size resolution (default 2 minutes).
	ResolveTimeout time.Duration
	// Concurrency bounds parallel resolutions across all stow plans (default 4).
	Concurrency int
	// CacheTTL is how long a resolved size is reused (default 10 minutes).
	CacheTTL time.Duration
	// StowPlanTTL is how long an unapplied stow plan lives (default 24 hours).
	StowPlanTTL time.Duration
}

// Stow planner computes, stores and applies stow plan.
type StowPlanner struct {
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

// New makes a stow planner. Zero config fields get their defaults.
func New(cfg Config) *StowPlanner {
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
		cfg.Available = func(it *manifest.Supply) bool {
			return it.Phase == "mvp" || it.Phase == "1" || manifest.ServiceShipped(it)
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
	if cfg.StowPlanTTL <= 0 {
		cfg.StowPlanTTL = 24 * time.Hour
	}
	return &StowPlanner{cfg: cfg, log: cfg.Log, sem: make(chan struct{}, cfg.Concurrency), bg: context.Background(),
		waiters: map[string]chan struct{}{}, cache: map[string]*sized{}, kick: make(chan struct{}, 1)}
}

type stowPlanDoc struct {
	model.StowPlan
	Internal stowPlanState `json:"_internal"`
}

type stowPlanState struct {
	Gen   int               `json:"gen"`
	Sizes map[string]*sized `json:"sizes,omitempty"`
	Basis basis             `json:"basis"`
}

type basis struct {
	Stores   string              `json:"stores"`
	Manifest string              `json:"manifest"`
	Docks    map[string]volBasis `json:"docks"`
}

type volBasis struct {
	State string `json:"state"`
	Free  int64  `json:"free"`
	Used  int64  `json:"used"`
}

// background is the context resolves run under: Run's context once it started.
func (p *StowPlanner) background() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bg
}

func (p *StowPlanner) now() time.Time { return p.cfg.Now().UTC().Truncate(time.Second) }

func (p *StowPlanner) load(ctx context.Context, id string) (*stowPlanDoc, error) {
	var d stowPlanDoc
	if err := p.cfg.DB.Get(ctx, store.KindStowPlan, id, &d); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, problem.NotFound("No such stow plan.")
		}
		return nil, err
	}
	normalise(&d.StowPlan)
	return &d, nil
}

func (p *StowPlanner) save(ctx context.Context, d *stowPlanDoc) error {
	normalise(&d.StowPlan)
	if err := p.cfg.DB.Put(ctx, store.KindStowPlan, d.ID, d); err != nil {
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

func (p *StowPlanner) publish(typ string, data any) {
	if p.cfg.Bus != nil {
		p.cfg.Bus.Publish(typ, data)
	}
}

func normalise(pl *model.StowPlan) {
	if pl.Changes == nil {
		pl.Changes = []model.PlannedChange{}
	}
	if pl.Docks == nil {
		pl.Docks = []model.DockPlan{}
	}
	if pl.Categories == nil {
		pl.Categories = []model.CategoryBytes{}
	}
	if pl.Models == nil {
		pl.Models = []model.StowPlanModel{}
	}
	if pl.Blockers == nil {
		pl.Blockers = []model.StowPlanIssue{}
	}
	if pl.Warnings == nil {
		pl.Warnings = []model.StowPlanIssue{}
	}
	if pl.Suggestions == nil {
		pl.Suggestions = []model.Suggestion{}
	}
	if pl.Acknowledgement.Reasons == nil {
		pl.Acknowledgement.Reasons = []string{}
	}
	for i := range pl.Docks {
		if pl.Docks[i].ByCategory == nil {
			pl.Docks[i].ByCategory = []model.CategoryBytes{}
		}
	}
}

// waitFor blocks until the stow plan leaves resolving, wait elapses or ctx ends, then returns the stow plan.
func (p *StowPlanner) waitFor(ctx context.Context, id string, wait time.Duration) (*model.StowPlan, error) {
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
		if d.Status != model.StowPlanResolving || left <= 0 {
			return &d.StowPlan, nil
		}
		t := time.NewTimer(left)
		select {
		case <-ch:
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return &d.StowPlan, nil
		}
		t.Stop()
	}
}

// Create validates a stow plan request, stores the stow plan as resolving and starts resolving its sizes.
func (p *StowPlanner) Create(ctx context.Context, req model.StowPlanRequest, wait time.Duration) (*model.StowPlan, error) {
	if len(req.Changes) == 0 && req.Loadout == nil {
		return nil, problem.InvalidParams("A stow plan needs changes or a loadout.", problem.FieldError{Pointer: "/changes", Message: "required"})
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
	d := &stowPlanDoc{StowPlan: model.StowPlan{ID: ids.New(ids.StowPlan), Status: model.StowPlanResolving, Fit: Unknown, CreatedAt: now,
		UpdatedAt: now, Changes: changes}}
	if req.Loadout != nil {
		d.LoadoutID = model.Ptr(req.Loadout.ID)
	}
	exp := now.Add(p.cfg.StowPlanTTL)
	d.ExpiresAt = &exp
	p.mu.Lock()
	d.Internal.Gen = 1
	p.mu.Unlock()
	p.fill(w, d)
	if err := p.save(ctx, d); err != nil {
		return nil, err
	}
	p.publish(events.StowPlanUpdated, d.StowPlan)
	go p.resolve(d.ID, d.Internal.Gen)
	return p.waitFor(ctx, d.ID, wait)
}

// Get returns a stow plan, marking it stale first if the store list, free space, manifest or docks changed.
func (p *StowPlanner) Get(ctx context.Context, id string, wait time.Duration) (*model.StowPlan, error) {
	if _, err := p.refreshStale(ctx, id); err != nil {
		return nil, err
	}
	return p.waitFor(ctx, id, wait)
}

// List returns stow plans newest first, optionally filtered by status.
func (p *StowPlanner) List(ctx context.Context, status string, limit int, cursor string) ([]model.StowPlan, *string, error) {
	q := store.Query{Desc: true, Limit: limit, After: cursor}
	if status != "" {
		q.Where, q.Args = "json_extract(data, '$.status') = ?", []any{status}
	}
	stowPlans, next, err := store.Page(ctx, p.cfg.DB, store.KindStowPlan, q, func(pl model.StowPlan) string { return pl.ID })
	for i := range stowPlans {
		normalise(&stowPlans[i])
	}
	return stowPlans, next, err
}

func editable(d *stowPlanDoc) error {
	switch d.Status {
	case model.StowPlanApplied, model.StowPlanDiscarded:
		return problem.Conflict("stow_plan_not_ready", "The stow plan was already "+d.Status+".")
	}
	return nil
}

// Update replaces the stow plan's changes and resolves it again; it also refreshes a stale stow plan.
func (p *StowPlanner) Update(ctx context.Context, id string, changes []model.StowPlanChange, wait time.Duration) (*model.StowPlan, error) {
	if len(changes) == 0 {
		return nil, problem.InvalidParams("A stow plan needs changes.", problem.FieldError{Pointer: "/changes", Message: "required"})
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
	planned, err := p.expand(w, model.StowPlanRequest{Changes: changes}, d.Changes)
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

func (p *StowPlanner) restart(ctx context.Context, w *world, d *stowPlanDoc) error {
	d.Status, d.Fit = model.StowPlanResolving, Unknown
	d.UpdatedAt = p.now()
	exp := d.UpdatedAt.Add(p.cfg.StowPlanTTL)
	d.ExpiresAt = &exp
	d.Internal.Gen++
	p.fill(w, d)
	if err := p.save(ctx, d); err != nil {
		return err
	}
	p.publish(events.StowPlanUpdated, d.StowPlan)
	go p.resolve(d.ID, d.Internal.Gen)
	return nil
}

// AcceptSuggestion adds a suggestion's change to the stow plan (replacing the change it targets) and resolves again.
func (p *StowPlanner) AcceptSuggestion(ctx context.Context, stowPlanID, suggestionID string, wait time.Duration) (*model.StowPlan, error) {
	w, err := p.world(ctx)
	if err != nil {
		return nil, err
	}
	p.applyMu.Lock()
	d, err := p.load(ctx, stowPlanID)
	if err == nil {
		err = editable(d)
	}
	if err == nil && d.Status == model.StowPlanResolving {
		err = problem.Conflict("stow_plan_not_ready", "The stow plan is still resolving.")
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
	planned, err := p.expand(w, model.StowPlanRequest{Changes: userChanges(d.Changes)}, d.Changes)
	if err == nil {
		d.Changes = planned
		err = p.restart(ctx, w, d)
	}
	p.applyMu.Unlock()
	if err != nil {
		return nil, err
	}
	return p.waitFor(ctx, stowPlanID, wait)
}

// Discard marks a stow plan discarded.
func (p *StowPlanner) Discard(ctx context.Context, id string) error {
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	d, err := p.load(ctx, id)
	if err != nil {
		return err
	}
	if d.Status == model.StowPlanApplied || d.Status == model.StowPlanDiscarded {
		return nil
	}
	d.Status, d.ExpiresAt, d.UpdatedAt = model.StowPlanDiscarded, nil, p.now()
	d.Internal.Gen++
	if err := p.save(ctx, d); err != nil {
		return err
	}
	p.publish(events.StowPlanUpdated, d.StowPlan)
	return nil
}

// Ack texts the user must confirm, by reason.
const (
	AckStorage = "I understand this may fill the drive"
	AckModel   = "I understand this model may not run well on this Mac"
	AckLicence = "I understand some items' licences are still under review"
)

// Apply checks the override and acknowledgement gate, then hands the stow plan to the applier and marks it applied.
func (p *StowPlanner) Apply(ctx context.Context, id string, req model.ApplyStowPlanRequest, a Applier) (*model.StowPlan, []model.Job, error) {
	if _, err := p.refreshStale(ctx, id); err != nil {
		return nil, nil, err
	}
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	d, err := p.load(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if err := Gate(&d.StowPlan, req); err != nil {
		return nil, nil, err
	}
	jobs, err := a.ApplyStowPlan(ctx, &d.StowPlan)
	if err != nil {
		return nil, nil, err
	}
	d.Status, d.ExpiresAt, d.UpdatedAt = model.StowPlanApplied, nil, p.now()
	d.JobIDs = make([]string, 0, len(jobs))
	for _, j := range jobs {
		d.JobIDs = append(d.JobIDs, j.ID)
	}
	d.Internal.Gen++
	if err := p.save(ctx, d); err != nil {
		return nil, nil, err
	}
	p.publish(events.StowPlanUpdated, d.StowPlan)
	p.Kick()
	if jobs == nil {
		jobs = []model.Job{}
	}
	return &d.StowPlan, jobs, nil
}

// Gate enforces the apply rules: a ready stow plan, overridable blockers only with override, and the acknowledgement.
func Gate(pl *model.StowPlan, req model.ApplyStowPlanRequest) error {
	switch pl.Status {
	case model.StowPlanReady:
	case model.StowPlanStale:
		return problem.New(410, "stow_plan_stale", "The store list or free space changed. Refresh the stow plan and review it again.")
	default:
		return problem.Conflict("stow_plan_not_ready", "The stow plan is "+pl.Status+".")
	}
	needsOverride := pl.Fit == Red
	for _, b := range pl.Blockers {
		if !b.Overridable {
			return problem.Conflict("stow_plan_blocked", b.Message)
		}
		needsOverride = true
	}
	if needsOverride && !req.Override {
		return problem.Conflict("stow_plan_blocked", "The stow plan doesn't fit. Accept a suggestion or apply it with an override.")
	}
	if pl.Acknowledgement.Required && req.Acknowledgement != pl.Acknowledgement.Text {
		return problem.New(422, "acknowledgement_required", "Confirm: "+pl.Acknowledgement.Text)
	}
	return nil
}

// Kick asks Run to re-check stow plans for staleness soon.
func (p *StowPlanner) Kick() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

func canonical(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
