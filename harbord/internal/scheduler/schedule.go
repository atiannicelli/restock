// Package scheduler decides when each store entry is next checked and queues due entries.
//
// The pure functions here (Effective, Next, Reschedule, Freshness, InWindow, NextWindowStart, Jitter) take plain
// inputs so the pipeline and the admin API can reuse them; Scheduler runs the per-minute loop.
package scheduler

import (
	"fmt"
	"hash/fnv"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/duration"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Schedule kinds, sources and freshness values from the admin contract.
const (
	KindOnRelease = "on_release"
	KindInterval  = "interval"
	KindManual    = "manual"

	SourceManifest = "manifest"
	SourceUser     = "user"

	Fresh   = "fresh"
	Due     = "due"
	Overdue = "overdue"
	Unknown = "unknown"

	// Waiting reasons the scheduler sets on due entries it holds back.
	WaitOffline     = "offline"
	WaitWindow      = "window"
	WaitDockOffline = "dock_offline"
)

// MaxRetry caps how long a failed check waits before the next attempt.
const MaxRetry = 6 * time.Hour

// JitterFraction is the share of the interval checks are spread over.
const JitterFraction = 0.1

// Effective is the schedule that applies to e: the user's override, else the manifest default (else what the entry
// already had, for entries whose item left the manifest). Entries without a window of their own get the settings'
// default window. Paused carries over from the entry.
func Effective(e *model.StoreEntry, it *manifest.Supply, s model.Settings) model.EffectiveSchedule {
	var sc model.Schedule
	src := SourceManifest
	switch {
	case e.Internal.UserSchedule != nil:
		sc, src = *e.Internal.UserSchedule, SourceUser
	case it != nil:
		sc = it.Schedule
	default:
		sc = model.Schedule{Kind: e.Schedule.Kind, CheckEvery: e.Schedule.CheckEvery, Every: e.Schedule.Every, Window: e.Schedule.Window}
		if e.Schedule.Source != "" {
			src = e.Schedule.Source
		}
	}
	if sc.Kind == "" {
		sc.Kind = KindManual
	}
	eff := model.EffectiveSchedule{Kind: sc.Kind, Window: sc.Window, Source: src, Paused: e.Schedule.Paused}
	switch sc.Kind {
	case KindOnRelease:
		eff.CheckEvery = sc.CheckEvery
	case KindInterval:
		eff.Every = sc.Every
	}
	if eff.Window == nil && sc.Kind != KindManual && s.Downloads.DefaultWindow != nil {
		w := *s.Downloads.DefaultWindow
		eff.Window = &w
	}
	return eff
}

// Interval is how often the schedule checks; ok is false for manual or unparseable schedules.
func Interval(eff model.EffectiveSchedule) (duration.Duration, bool) {
	var s string
	switch eff.Kind {
	case KindOnRelease:
		s = eff.CheckEvery
	case KindInterval:
		s = eff.Every
	default:
		return duration.Duration{}, false
	}
	d, err := duration.Parse(s)
	if err != nil || d.Approx() <= 0 {
		return duration.Duration{}, false
	}
	return d, true
}

// spread is a stable fraction in [0, 1) for a store entry, so the same entry always lands at the same offset.
func spread(storeID string) float64 {
	h := fnv.New64a()
	h.Write([]byte(storeID))
	return float64(h.Sum64()%10000) / 10000
}

// Jitter is the entry's fixed offset: up to JitterFraction of the interval.
func Jitter(storeID string, interval time.Duration) time.Duration {
	return time.Duration(spread(storeID) * JitterFraction * float64(interval))
}

func clock(s string) (int, error) {
	var h, m int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || len(s) != 5 || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("%q is not HH:MM", s)
	}
	return h*60 + m, nil
}

func bounds(w *model.TimeWindow) (start, end int, ok bool) {
	if w == nil {
		return 0, 0, false
	}
	s, err1 := clock(w.Start)
	e, err2 := clock(w.End)
	if err1 != nil || err2 != nil || s == e {
		return 0, 0, false
	}
	return s, e, true
}

// InWindow reports whether t (in its own location) is inside w. A nil, invalid or zero-length window is always open.
func InWindow(t time.Time, w *model.TimeWindow) bool {
	s, e, ok := bounds(w)
	if !ok {
		return true
	}
	m := t.Hour()*60 + t.Minute()
	if s < e {
		return m >= s && m < e
	}
	return m >= s || m < e
}

// NextWindowStart is t when t is inside w, else the next time w opens.
func NextWindowStart(t time.Time, w *model.TimeWindow) time.Time {
	if InWindow(t, w) {
		return t
	}
	s, _, _ := bounds(w)
	c := time.Date(t.Year(), t.Month(), t.Day(), s/60, s%60, 0, 0, t.Location())
	if !c.After(t) {
		c = time.Date(t.Year(), t.Month(), t.Day()+1, s/60, s%60, 0, 0, t.Location())
	}
	return c
}

// windowLength is how long w stays open.
func windowLength(w *model.TimeWindow) time.Duration {
	s, e, ok := bounds(w)
	if !ok {
		return 24 * time.Hour
	}
	if e < s {
		e += 24 * 60
	}
	return time.Duration(e-s) * time.Minute
}

// Align moves t into w: unchanged when t is inside, else to the window's next opening plus the entry's spread over
// the first half of the window (so entries sharing a window don't all start on the minute).
func Align(storeID string, t time.Time, w *model.TimeWindow, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	lt := t.In(loc)
	if InWindow(lt, w) {
		return t
	}
	start := NextWindowStart(lt, w)
	return start.Add(time.Duration(spread(storeID) * float64(windowLength(w)) / 2))
}

// Next is when an entry last checked at from is next due: from plus the interval and the entry's jitter, aligned
// into its window. ok is false for manual schedules.
func Next(storeID string, eff model.EffectiveSchedule, from time.Time, loc *time.Location) (time.Time, bool) {
	iv, ok := Interval(eff)
	if !ok {
		return time.Time{}, false
	}
	t := iv.AddTo(from).Add(Jitter(storeID, iv.Approx()))
	return Align(storeID, t, eff.Window, loc).UTC().Truncate(time.Second), true
}

// Freshness classifies an entry for the store list.
func Freshness(e *model.StoreEntry, eff model.EffectiveSchedule, now time.Time) string {
	iv, ok := Interval(eff)
	if !ok || e.LastCheckedAt == nil {
		return Unknown
	}
	if now.Sub(*e.LastCheckedAt) > 2*iv.Approx() {
		return Overdue
	}
	if e.NextCheckAt != nil && !now.Before(*e.NextCheckAt) {
		return Due
	}
	return Fresh
}

// Reschedule recomputes e.Schedule, e.NextCheckAt and e.Freshness at now. With retry (the last check or resupply
// failed) the next attempt comes after min(interval, MaxRetry); otherwise it follows the last successful check
// (or now, for an entry never checked).
func Reschedule(e *model.StoreEntry, it *manifest.Supply, s model.Settings, now time.Time, loc *time.Location, retry bool) {
	eff := Effective(e, it, s)
	e.Schedule = eff
	iv, ok := Interval(eff)
	if !ok {
		e.NextCheckAt = nil
		e.Freshness = Unknown
		return
	}
	var next time.Time
	if retry {
		wait := iv.Approx()
		if wait > MaxRetry {
			wait = MaxRetry
		}
		next = Align(e.ID, now.Add(wait), eff.Window, loc).UTC().Truncate(time.Second)
	} else {
		base := now
		if e.LastCheckedAt != nil {
			base = *e.LastCheckedAt
		}
		next, _ = Next(e.ID, eff, base, loc)
	}
	e.NextCheckAt = &next
	e.Freshness = Freshness(e, eff, now)
}

// SameSchedule reports whether two effective schedules check at the same times.
func SameSchedule(a, b model.EffectiveSchedule) bool {
	wa, wb := model.TimeWindow{}, model.TimeWindow{}
	if a.Window != nil {
		wa = *a.Window
	}
	if b.Window != nil {
		wb = *b.Window
	}
	return a.Kind == b.Kind && a.CheckEvery == b.CheckEvery && a.Every == b.Every && wa == wb && a.Source == b.Source
}

// Validate checks a user's schedule override; pointer prefixes the field pointers (for example "/schedule").
func Validate(sc model.Schedule, pointer string) []problem.FieldError {
	var errs []problem.FieldError
	add := func(f, msg string) { errs = append(errs, problem.FieldError{Pointer: pointer + f, Message: msg}) }
	dur := func(f, v string) {
		if v == "" {
			add(f, "is required for kind "+sc.Kind)
			return
		}
		d, err := duration.Parse(v)
		if err != nil {
			add(f, "must be an ISO 8601 duration such as P1W")
			return
		}
		if d.Approx() < time.Hour {
			add(f, "must be at least one hour")
		}
	}
	switch sc.Kind {
	case KindOnRelease:
		dur("/check_every", sc.CheckEvery)
		if sc.Every != "" {
			add("/every", "only applies to kind interval")
		}
	case KindInterval:
		dur("/every", sc.Every)
		if sc.CheckEvery != "" {
			add("/check_every", "only applies to kind on_release")
		}
	case KindManual:
	default:
		add("/kind", "must be on_release, interval or manual")
	}
	if sc.Window != nil {
		if _, err := clock(sc.Window.Start); err != nil {
			add("/window/start", "must be HH:MM")
		}
		if _, err := clock(sc.Window.End); err != nil {
			add("/window/end", "must be HH:MM")
		}
	}
	return errs
}
