// Package seaworthy runs the quick, full and offline-drill seaworthy checks that prove Snug Harbor works with no
// internet, and keeps their logbook.
package seaworthy

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// Levels.
const (
	Quick        = "quick"
	Full         = "full"
	OfflineDrill = "offline_drill"
)

// Run states.
const (
	Running        = "running"
	WaitingForUser = "waiting_for_user"
	Passed         = "passed"
	Warned         = "warned"
	Failed         = "failed"
	Cancelled      = "cancelled"
)

// Check results.
const (
	Pass    = "pass"
	Warn    = "warn"
	Fail    = "fail"
	Skipped = "skipped"
)

// Drill steps.
const (
	StepDisconnect     = "disconnect"
	StepWaitingOffline = "waiting_offline"
	StepWaitingSharing = "waiting_sharing"
	StepChecking       = "checking"
	StepReconnect      = "reconnect"
	StepDone           = "done"
)

const (
	promptDisconnect = "Unplug the cable between your router and your modem, or turn the modem off. Leave the router on, then click Continue."
	promptReconnect  = "Reconnect the internet: plug the modem back in, then click Continue."
)

// Check is the admin SeaworthyCheck schema.
type Check struct {
	ID        string  `json:"id"`
	Group     string  `json:"group"`
	Title     string  `json:"title"`
	Result    string  `json:"result"`
	Message   *string `json:"message"`
	Fix       *string `json:"fix"`
	FixAction *string `json:"fix_action"`
	// Impact says what stops working while the check isn't passing. Steps are the things to do about it, in order,
	// and FixScreen is the Mac app screen where the user does them. All three are set by guide, not by the probes.
	Impact    *string        `json:"impact,omitempty"`
	Steps     []string       `json:"steps,omitempty"`
	FixScreen *string        `json:"fix_screen,omitempty"`
	Subject   *model.Subject `json:"subject,omitempty"`
}

// Summary counts a run's checks by result.
type Summary struct {
	Pass    int `json:"pass"`
	Warn    int `json:"warn"`
	Fail    int `json:"fail"`
	Skipped int `json:"skipped"`
}

// Run is the admin SeaworthyRun schema.
type Run struct {
	ID         string     `json:"id"`
	Level      string     `json:"level"`
	State      string     `json:"state"`
	Step       *string    `json:"step"`
	Prompt     *string    `json:"prompt"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Checks     []Check    `json:"checks"`
	Summary    Summary    `json:"summary"`
}

// Overview is the admin SeaworthyOverview schema.
type Overview struct {
	Quick        *Run `json:"quick"`
	Full         *Run `json:"full"`
	OfflineDrill *Run `json:"offline_drill"`
	Running      *Run `json:"running"`
}

// Probe contributes checks at a level: Quick probes run in every run, Full probes in full runs and drills.
type Probe struct {
	Level string
	Run   func(ctx context.Context) []Check
}

// Endpoint is a gateway path a full run requests, expecting a 2xx answer.
type Endpoint struct {
	ID      string
	Group   string
	Title   string
	Path    string
	Subject *model.Subject
}

// Config wires the runner to the rest of the daemon. Nil hooks skip their checks.
type Config struct {
	DB  *store.DB
	Bus *events.Bus
	Log *slog.Logger
	Now func() time.Time

	// Server runs the read-only macOS server checks; nil skips them.
	Server *Server
	// Services lists the services and their states.
	Services func(ctx context.Context) []model.Service
	// Stow lists the store entries.
	Stores func(ctx context.Context) ([]model.StoreEntry, error)
	// Docks lists the docks.
	Docks func() []model.Dock
	// DockRoot returns a dock's mount point.
	DockRoot func(id string) (string, bool)

	// Gateway is the gateway's loopback base URL, for example http://127.0.0.1:8080.
	Gateway func() string
	// HTTP is the client for gateway requests. It must only reach loopback.
	HTTP *http.Client
	// Endpoints lists the portal pages and API endpoints a full run requests through the gateway.
	Endpoints func(ctx context.Context) []Endpoint
	// Portal is the embedded portal, scanned for remote URLs.
	Portal fs.FS
	// Probes add checks that need other subsystems (maps tiles, the Ask round trip).
	Probes []Probe

	// Connectivity returns the monitor's state: online, degraded, offline or unknown.
	Connectivity func() string
	// AutoShare reports whether automatic sharing is on and its delay.
	AutoShare func() (bool, time.Duration)
	// HomeNetwork reports whether the Mac is on a network marked as home, the only place automatic sharing happens.
	HomeNetwork func() bool
	// Sharing reports whether LAN sharing is on.
	Sharing func() bool
	// OfflineTimeout bounds the wait for the monitor to report offline (default 15 minutes).
	OfflineTimeout time.Duration
	// Poll is how often the drill polls connectivity and sharing (default 2 seconds).
	Poll time.Duration
}

// Runner starts, tracks and stores seaworthiness runs. One run is active at a time.
type Runner struct {
	c      Config
	base   context.Context
	mu     sync.Mutex
	active *active
}

type active struct {
	run     *Run
	cancel  context.CancelFunc
	proceed chan struct{}
}

// ErrNotFound is returned for unknown run ids.
var ErrNotFound = errors.New("seaworthiness run not found")

// New returns a runner. Runs are cancelled when ctx ends.
func New(ctx context.Context, c Config) *Runner {
	if c.Log == nil {
		c.Log = slog.Default()
	}
	if c.Now == nil {
		c.Now = func() time.Time { return time.Now().UTC() }
	}
	if c.OfflineTimeout == 0 {
		c.OfflineTimeout = 15 * time.Minute
	}
	if c.Poll == 0 {
		c.Poll = 2 * time.Second
	}
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 20 * time.Second}
	}
	return &Runner{c: c, base: ctx}
}

// Recover marks runs left running by a previous daemon as cancelled.
func (r *Runner) Recover(ctx context.Context) error {
	runs, err := store.List[Run](ctx, r.c.DB, store.KindSeaworthy, store.Query{
		Where: "json_extract(data,'$.state') IN (?, ?)", Args: []any{Running, WaitingForUser}})
	if err != nil {
		return err
	}
	for i := range runs {
		run := &runs[i]
		run.State = Cancelled
		run.Prompt = nil
		now := r.c.Now()
		run.FinishedAt = &now
		run.Checks = append(run.Checks, Check{ID: "run.interrupted", Group: "server", Title: "Run interrupted",
			Result: Skipped, Message: ptr("harbord restarted during the run.")})
		run.Summary = summarize(run.Checks)
		if err := r.c.DB.Put(ctx, store.KindSeaworthy, run.ID, run); err != nil {
			return err
		}
	}
	return nil
}

// Start begins a run at level. It fails with seaworthy_running while another run is active.
func (r *Runner) Start(level string) (*Run, error) {
	switch level {
	case Quick, Full, OfflineDrill:
	default:
		return nil, problem.InvalidParams("Unknown level.", problem.FieldError{Pointer: "/level", Message: "must be quick, full or offline_drill"})
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil {
		return nil, problem.Conflict("seaworthy_running", "A seaworthiness run is already in progress.").With("run_id", r.active.run.ID)
	}
	run := &Run{ID: ids.New(ids.Seaworthy), Level: level, State: Running, StartedAt: r.c.Now(), Checks: []Check{}}
	ctx, cancel := context.WithCancel(r.base)
	a := &active{run: run, cancel: cancel, proceed: make(chan struct{}, 1)}
	r.active = a
	r.saveLocked(run)
	go r.execute(ctx, a)
	return clone(run), nil
}

// Current returns the active run, or nil.
func (r *Runner) Current() *Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		return nil
	}
	return clone(r.active.run)
}

// Get returns a run.
func (r *Runner) Get(ctx context.Context, id string) (*Run, error) {
	if cur := r.Current(); cur != nil && cur.ID == id {
		return cur, nil
	}
	var run Run
	if err := r.c.DB.Get(ctx, store.KindSeaworthy, id, &run); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &run, nil
}

// List returns runs newest first, only those at level unless it is empty.
func (r *Runner) List(ctx context.Context, level string, limit int, cursor string) ([]Run, *string, error) {
	q := store.Query{Desc: true, Limit: limit, After: cursor}
	if level != "" {
		q.Where, q.Args = "json_extract(data,'$.level') = ?", []any{level}
	}
	return store.Page(ctx, r.c.DB, store.KindSeaworthy, q, func(x Run) string { return x.ID })
}

// Overview returns the latest run of each level and the active run.
func (r *Runner) Overview(ctx context.Context) (*Overview, error) {
	o := &Overview{Running: r.Current()}
	for _, lvl := range []struct {
		level string
		dst   **Run
	}{{Quick, &o.Quick}, {Full, &o.Full}, {OfflineDrill, &o.OfflineDrill}} {
		runs, err := store.List[Run](ctx, r.c.DB, store.KindSeaworthy, store.Query{Desc: true, Limit: 1,
			Where: "json_extract(data,'$.level') = ?", Args: []any{lvl.level}})
		if err != nil {
			return nil, err
		}
		if len(runs) > 0 {
			run := runs[0]
			if o.Running != nil && o.Running.ID == run.ID {
				run = *o.Running
			}
			*lvl.dst = &run
		}
	}
	return o, nil
}

// Latest returns the newest finished run, for the portal's status page.
func (r *Runner) Latest(ctx context.Context) *Run {
	runs, err := store.List[Run](ctx, r.c.DB, store.KindSeaworthy, store.Query{Desc: true, Limit: 1,
		Where: "json_extract(data,'$.state') IN (?, ?, ?)", Args: []any{Passed, Warned, Failed}})
	if err != nil || len(runs) == 0 {
		return nil
	}
	return &runs[0]
}

// Continue confirms the drill's current step.
func (r *Runner) Continue(ctx context.Context, id string) (*Run, error) {
	r.mu.Lock()
	if r.active != nil && r.active.run.ID == id {
		defer r.mu.Unlock()
		if r.active.run.State != WaitingForUser {
			return nil, problem.Conflict("seaworthy_not_waiting", "The run isn't waiting for you.")
		}
		select {
		case r.active.proceed <- struct{}{}:
		default:
		}
		return clone(r.active.run), nil
	}
	r.mu.Unlock()
	if _, err := r.Get(ctx, id); err != nil {
		return nil, err
	}
	return nil, problem.Conflict("seaworthy_finished", "The run has already ended.")
}

// Cancel stops the active run.
func (r *Runner) Cancel(ctx context.Context, id string) (*Run, error) {
	r.mu.Lock()
	if r.active != nil && r.active.run.ID == id {
		a := r.active
		a.run.State = Cancelled
		a.run.Prompt = nil
		now := r.c.Now()
		a.run.FinishedAt = &now
		a.run.Summary = summarize(a.run.Checks)
		r.saveLocked(a.run)
		r.active = nil
		r.mu.Unlock()
		a.cancel()
		return clone(a.run), nil
	}
	r.mu.Unlock()
	if _, err := r.Get(ctx, id); err != nil {
		return nil, err
	}
	return nil, problem.Conflict("seaworthy_finished", "The run has already ended.")
}

func (r *Runner) execute(ctx context.Context, a *active) {
	defer func() {
		if v := recover(); v != nil {
			r.c.Log.Error("seaworthiness run panic", "run_id", a.run.ID, "panic", v)
			r.finish(a, Failed)
		}
	}()
	switch a.run.Level {
	case Quick:
		r.add(a, r.checks(ctx, Quick)...)
	case Full:
		r.add(a, r.checks(ctx, Full)...)
	case OfflineDrill:
		if !r.drill(ctx, a) {
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	r.finish(a, "")
}

func (r *Runner) drill(ctx context.Context, a *active) bool {
	r.step(a, StepDisconnect, WaitingForUser, promptDisconnect)
	if !r.wait(ctx, a) {
		return false
	}
	r.step(a, StepWaitingOffline, Running, "")
	offline := r.until(ctx, r.c.OfflineTimeout, func() bool { return r.c.Connectivity != nil && r.c.Connectivity() == "offline" })
	if ctx.Err() != nil {
		return false
	}
	detected := Check{ID: "offline.detected", Group: "offline", Title: "Snug Harbor noticed the internet is down", Result: Pass}
	if !offline {
		detected.Result = Fail
		detected.Message = ptr("The connectivity check still reached the internet after " + r.c.OfflineTimeout.String() + ".")
		detected.Fix = ptr("Make sure the cable between the router and the modem is unplugged, or the modem is off.")
	}
	r.add(a, detected)

	r.step(a, StepWaitingSharing, Running, "")
	r.add(a, r.autoShare(ctx, offline))
	if ctx.Err() != nil {
		return false
	}

	r.step(a, StepChecking, Running, "")
	r.add(a, r.checks(ctx, Full)...)
	if ctx.Err() != nil {
		return false
	}

	r.step(a, StepReconnect, WaitingForUser, promptReconnect)
	if !r.wait(ctx, a) {
		return false
	}
	r.step(a, StepDone, Running, "")
	return true
}

func (r *Runner) autoShare(ctx context.Context, offline bool) Check {
	c := Check{ID: "lan.auto_share", Group: "lan", Title: "Sharing turned on by itself"}
	if r.c.AutoShare == nil || r.c.Sharing == nil {
		c.Result, c.Message = Skipped, ptr("LAN sharing isn't available.")
		return c
	}
	on, delay := r.c.AutoShare()
	wait := delay + 2*time.Minute
	switch {
	case !on:
		c.Result, c.Message = Skipped, ptr("Share on the network is set to Off.")
	case r.c.HomeNetwork != nil && !r.c.HomeNetwork():
		c.Result, c.Message = Skipped, ptr("This network isn't marked as home, so sharing doesn't turn on by itself here.")
	case !offline:
		c.Result, c.Message = Skipped, ptr("The Mac never went offline.")
	case r.until(ctx, wait, r.c.Sharing):
		c.Result = Pass
	default:
		c.Result = Fail
		c.Message = ptr("Sharing was still off " + wait.String() + " after the internet went down.")
		c.Fix = ptr("Check Share on the network in Sharing, or turn sharing on by hand.")
	}
	return c
}

func (r *Runner) checks(ctx context.Context, level string) []Check {
	var out []Check
	if r.c.Server != nil {
		out = append(out, r.c.Server.Checks(ctx, r.c.Docks)...)
	}
	out = append(out, r.services(ctx)...)
	out = append(out, r.content(ctx)...)
	for _, p := range r.c.Probes {
		if p.Level == Quick {
			out = append(out, p.Run(ctx)...)
		}
	}
	if level == Quick {
		return out
	}
	out = append(out, r.endpoints(ctx)...)
	out = append(out, r.portalAssets()...)
	for _, p := range r.c.Probes {
		if p.Level != Quick {
			out = append(out, p.Run(ctx)...)
		}
	}
	return out
}

func (r *Runner) wait(ctx context.Context, a *active) bool {
	select {
	case <-ctx.Done():
		return false
	case <-a.proceed:
		return true
	}
}

func (r *Runner) until(ctx context.Context, max time.Duration, ok func() bool) bool {
	deadline := time.NewTimer(max)
	defer deadline.Stop()
	tick := time.NewTicker(r.c.Poll)
	defer tick.Stop()
	for {
		if ok() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return ok()
		case <-tick.C:
		}
	}
}

func (r *Runner) step(a *active, step, state, prompt string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != a {
		return
	}
	a.run.Step = ptr(step)
	a.run.State = state
	a.run.Prompt = nil
	if prompt != "" {
		a.run.Prompt = ptr(prompt)
	}
	r.saveLocked(a.run)
}

func (r *Runner) add(a *active, cs ...Check) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != a {
		return
	}
	for i := range cs {
		cs[i] = guide(cs[i])
	}
	a.run.Checks = append(a.run.Checks, cs...)
	a.run.Summary = summarize(a.run.Checks)
	r.saveLocked(a.run)
}

func (r *Runner) finish(a *active, state string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != a {
		return
	}
	a.run.Summary = summarize(a.run.Checks)
	if state == "" {
		state = Passed
		if a.run.Summary.Fail > 0 {
			state = Failed
		} else if a.run.Summary.Warn > 0 {
			state = Warned
		}
	}
	a.run.State = state
	a.run.Prompt = nil
	now := r.c.Now()
	a.run.FinishedAt = &now
	r.saveLocked(a.run)
	r.active = nil
	a.cancel()
	r.c.Log.Info("seaworthiness run finished", "run_id", a.run.ID, "level", a.run.Level, "state", state,
		"pass", a.run.Summary.Pass, "warn", a.run.Summary.Warn, "fail", a.run.Summary.Fail)
}

func (r *Runner) saveLocked(run *Run) {
	if err := r.c.DB.Put(context.Background(), store.KindSeaworthy, run.ID, run); err != nil {
		r.c.Log.Error("save seaworthiness run", "run_id", run.ID, "err", err)
	}
	if r.c.Bus != nil {
		r.c.Bus.Publish(events.SeaworthyUpdated, clone(run))
	}
}

func summarize(cs []Check) Summary {
	var s Summary
	for _, c := range cs {
		switch c.Result {
		case Pass:
			s.Pass++
		case Warn:
			s.Warn++
		case Fail:
			s.Fail++
		default:
			s.Skipped++
		}
	}
	return s
}

func clone(run *Run) *Run {
	c := *run
	c.Checks = append([]Check{}, run.Checks...)
	return &c
}

func ptr[T any](v T) *T { return &v }
