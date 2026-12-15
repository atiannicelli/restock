package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// Stow is the part of the pipeline the scheduler drives; *pipeline.Pipeline satisfies it.
type Stores interface {
	// EnqueueScheduled queues a resupply for a due entry with trigger schedule or catch_up.
	EnqueueScheduled(ctx context.Context, storeID, trigger string) (*model.Job, error)
	// UpdateEntry applies fn to the stored entry under the pipeline's entry lock and saves it.
	UpdateEntry(ctx context.Context, storeID string, fn func(*model.StoreEntry) error) (*model.StoreEntry, error)
}

// ErrUnchanged can be returned from an UpdateEntry callback to skip the write.
var ErrUnchanged = errors.New("unchanged")

// Config wires the scheduler.
type Config struct {
	DB       *store.DB
	Manifest func() *manifest.Snapshot
	Settings func() model.Settings
	Stores   Stores
	// Online reports whether scheduled checks may run (connectivity is online).
	Online func() bool
	// DockOnline reports whether a dock is mounted and writable.
	DockOnline func(id string) bool
	// QueuePaused reports whether the job queue is paused (for the schedule overview).
	QueuePaused func() bool
	Bus         *events.Bus
	Log         *slog.Logger
	Now         func() time.Time
	// Location is the zone check windows are read in (default time.Local).
	Location *time.Location
	// Every is how often the loop wakes (default one minute).
	Every time.Duration
}

// Scheduler wakes every minute and queues entries whose next check has come.
type Scheduler struct {
	cfg   Config
	nudge chan struct{}
}

// New makes a scheduler; zero fields get defaults.
func New(cfg Config) *Scheduler {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	if cfg.Settings == nil {
		cfg.Settings = func() model.Settings { return model.DefaultSettings("") }
	}
	if cfg.Online == nil {
		cfg.Online = func() bool { return true }
	}
	if cfg.DockOnline == nil {
		cfg.DockOnline = func(string) bool { return true }
	}
	if cfg.QueuePaused == nil {
		cfg.QueuePaused = func() bool { return false }
	}
	if cfg.Every <= 0 {
		cfg.Every = time.Minute
	}
	return &Scheduler{cfg: cfg, nudge: make(chan struct{}, 1)}
}

// Nudge makes the loop run a pass now (after connectivity, a dock or the settings change).
func (s *Scheduler) Nudge() {
	select {
	case s.nudge <- struct{}{}:
	default:
	}
}

func (s *Scheduler) item(id string) *manifest.Supply {
	if s.cfg.Manifest == nil {
		return nil
	}
	snap := s.cfg.Manifest()
	if snap == nil {
		return nil
	}
	it, _ := snap.Supply(id)
	return it
}

// Refresh recomputes an entry's effective schedule, next check and freshness for the current manifest and settings,
// keeping a pending retry. Use it after the user changes the schedule override or pauses the entry.
func (s *Scheduler) Refresh(e *model.StoreEntry) {
	now := s.cfg.Now()
	it := s.item(e.SupplyID)
	pending := e.NextCheckAt
	was := e.Schedule
	Reschedule(e, it, s.cfg.Settings(), now, s.cfg.Location, false)
	// A retry already scheduled earlier than the plain next check stays, unless the schedule itself changed.
	if pending != nil && e.NextCheckAt != nil && SameSchedule(was, e.Schedule) && pending.After(now) && pending.Before(*e.NextCheckAt) {
		e.NextCheckAt = pending
	}
	if e.Schedule.Paused && e.WaitingReason != nil && e.CurrentJobID == nil {
		e.WaitingReason = nil
	}
}

// AfterJob reschedules an entry once its job finished; failed asks for a retry after min(interval, MaxRetry).
func (s *Scheduler) AfterJob(e *model.StoreEntry, failed bool) {
	Reschedule(e, s.item(e.SupplyID), s.cfg.Settings(), s.cfg.Now(), s.cfg.Location, failed)
	e.WaitingReason = nil
}

// idle reports whether the scheduler should look at the entry at all.
func idle(e *model.StoreEntry) bool {
	if e.Retired || e.CurrentJobID != nil {
		return false
	}
	switch e.State {
	case model.StorePending, model.StoreStowing, model.StoreRemoving, model.StoreUpdating:
		return false
	}
	return true
}

func strPtr(s string) *string { return &s }

func sameStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// Tick runs one pass over the store list and returns the ids it queued.
func (s *Scheduler) Tick(ctx context.Context) ([]string, error) {
	entries, err := store.List[model.StoreEntry](ctx, s.cfg.DB, store.KindStore, store.Query{})
	if err != nil {
		return nil, err
	}
	now := s.cfg.Now()
	settings := s.cfg.Settings()
	online := s.cfg.Online()
	var queued []string
	for i := range entries {
		e := &entries[i]
		if !idle(e) {
			continue
		}
		var due bool
		var trigger string
		_, err := s.cfg.Stores.UpdateEntry(ctx, e.ID, func(e *model.StoreEntry) error {
			if !idle(e) {
				return ErrUnchanged
			}
			was := *e
			it := s.item(e.SupplyID)
			eff := Effective(e, it, settings)
			iv, ok := Interval(eff)
			if !SameSchedule(eff, e.Schedule) || (ok && e.NextCheckAt == nil) {
				Reschedule(e, it, settings, now, s.cfg.Location, false)
			} else {
				e.Schedule = eff
			}
			e.Freshness = Freshness(e, e.Schedule, now)
			var waiting *string
			switch {
			case !ok || e.Schedule.Paused || e.NextCheckAt == nil || now.Before(*e.NextCheckAt):
			case !s.cfg.DockOnline(e.DockID):
				waiting = strPtr(WaitDockOffline)
			case !online:
				waiting = strPtr(WaitOffline)
			case !InWindow(now.In(s.cfg.Location), e.Schedule.Window):
				waiting = strPtr(WaitWindow)
			default:
				due = true
				trigger = model.TriggerSchedule
				if now.Sub(*e.NextCheckAt) > iv.Approx() {
					trigger = model.TriggerCatchUp
				}
			}
			e.WaitingReason = waiting
			if SameSchedule(was.Schedule, e.Schedule) && was.Schedule.Paused == e.Schedule.Paused &&
				sameTime(was.NextCheckAt, e.NextCheckAt) && was.Freshness == e.Freshness && sameStr(was.WaitingReason, e.WaitingReason) {
				return ErrUnchanged
			}
			return nil
		})
		if err != nil && !errors.Is(err, ErrUnchanged) {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			s.cfg.Log.Warn("scheduler: update entry", "stores", e.ID, "err", err)
			continue
		}
		if !due {
			continue
		}
		if _, err := s.cfg.Stores.EnqueueScheduled(ctx, e.ID, trigger); err != nil {
			s.cfg.Log.Info("scheduler: not queued", "stores", e.ID, "err", err)
			continue
		}
		queued = append(queued, e.ID)
	}
	return queued, nil
}

// Run wakes every minute, on Nudge, and when connectivity, a dock, the manifest or the settings change.
func (s *Scheduler) Run(ctx context.Context) {
	var ch <-chan events.Event
	if s.cfg.Bus != nil {
		c, _, _, cancel := s.cfg.Bus.Subscribe([]string{events.Connectivity, events.DockChanged, events.ManifestUpdated}, 0)
		defer cancel()
		ch = c
	}
	t := time.NewTicker(s.cfg.Every)
	defer t.Stop()
	for {
		if _, err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Log.Warn("scheduler pass failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.nudge:
		case <-ch:
		}
	}
}

// ScheduleOverview is the admin contract's ScheduleOverview.
type ScheduleOverview struct {
	Upcoming           []UpcomingCheck `json:"upcoming"`
	QueuePaused        bool            `json:"queue_paused"`
	WaitingForInternet bool            `json:"waiting_for_internet"`
}

// UpcomingCheck is one entry of ScheduleOverview.upcoming.
type UpcomingCheck struct {
	StoreID     string            `json:"store_id"`
	SupplyID    string            `json:"supply_id"`
	Title       string            `json:"title"`
	NextCheckAt time.Time         `json:"next_check_at"`
	Kind        string            `json:"kind"`
	Window      *model.TimeWindow `json:"window"`
}

// Upcoming lists scheduled checks in the next days days (1-90, default 7), soonest first. Overdue checks come first.
func (s *Scheduler) Upcoming(ctx context.Context, days int) (*ScheduleOverview, error) {
	if days <= 0 {
		days = 7
	}
	if days > 90 {
		days = 90
	}
	entries, err := store.List[model.StoreEntry](ctx, s.cfg.DB, store.KindStore, store.Query{})
	if err != nil {
		return nil, err
	}
	until := s.cfg.Now().Add(time.Duration(days) * 24 * time.Hour)
	out := &ScheduleOverview{Upcoming: []UpcomingCheck{}, QueuePaused: s.cfg.QueuePaused(), WaitingForInternet: !s.cfg.Online()}
	for _, e := range entries {
		if e.Retired || e.Schedule.Paused || e.NextCheckAt == nil || e.NextCheckAt.After(until) ||
			(e.Schedule.Kind != KindOnRelease && e.Schedule.Kind != KindInterval) {
			continue
		}
		out.Upcoming = append(out.Upcoming, UpcomingCheck{StoreID: e.ID, SupplyID: e.SupplyID, Title: e.Title,
			NextCheckAt: e.NextCheckAt.UTC(), Kind: e.Schedule.Kind, Window: e.Schedule.Window})
	}
	sort.SliceStable(out.Upcoming, func(i, j int) bool {
		a, b := out.Upcoming[i], out.Upcoming[j]
		if !a.NextCheckAt.Equal(b.NextCheckAt) {
			return a.NextCheckAt.Before(b.NextCheckAt)
		}
		return a.StoreID < b.StoreID
	})
	return out, nil
}
