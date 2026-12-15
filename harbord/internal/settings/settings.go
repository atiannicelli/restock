// Package settings persists the daemon-wide settings and notifies listeners when they change.
package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"sync"

	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

const kvKey = "settings"

type Store struct {
	db *store.DB

	mu        sync.RWMutex
	cur       model.Settings
	listeners []func(model.Settings)
}

// Open loads the stored settings, falling back to the defaults.
func Open(ctx context.Context, db *store.DB, defaultManifestURL string) (*Store, error) {
	s := &Store{db: db, cur: model.DefaultSettings(defaultManifestURL)}
	var raw json.RawMessage
	ok, err := db.GetKV(ctx, kvKey, &raw)
	if err != nil {
		return nil, err
	}
	if ok {
		merged, err := manifest.MergePatch(mustJSON(s.cur), raw)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(merged, &s.cur); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// Get returns the current settings.
func (s *Store) Get() model.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cur
}

// OnChange registers a listener called after every successful change.
func (s *Store) OnChange(fn func(model.Settings)) {
	s.mu.Lock()
	s.listeners = append(s.listeners, fn)
	s.mu.Unlock()
}

// Reserve returns the reserve percent and minimum bytes.
func (s *Store) Reserve() (float64, int64) {
	c := s.Get()
	return c.Storage.ReservePercent, c.Storage.ReserveMinBytes
}

var hhmm = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// Patch applies a JSON merge patch (SettingsPatch) and returns the new settings.
func (s *Store) Patch(ctx context.Context, patch json.RawMessage) (model.Settings, error) {
	var shape struct {
		Downloads *struct {
			BandwidthLimitBps *json.RawMessage `json:"bandwidth_limit_bps"`
			DefaultWindow     *json.RawMessage `json:"default_window"`
			MaxSmallDownloads *int             `json:"max_small_downloads"`
		} `json:"downloads"`
		Storage *struct {
			ReservePercent  *float64 `json:"reserve_percent"`
			ReserveMinBytes *int64   `json:"reserve_min_bytes"`
		} `json:"storage"`
		Manifest *struct {
			URL      *string `json:"url"`
			AutoSync *bool   `json:"auto_sync"`
		} `json:"manifest"`
		SetupCompletedAt *json.RawMessage `json:"setup_completed_at"`
	}
	dec := json.NewDecoder(bytes.NewReader(patch))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&shape); err != nil {
		return model.Settings{}, problem.InvalidParams(err.Error())
	}
	s.mu.Lock()
	merged, err := manifest.MergePatch(mustJSON(s.cur), patch)
	if err != nil {
		s.mu.Unlock()
		return model.Settings{}, problem.InvalidParams(err.Error())
	}
	var next model.Settings
	if err := json.Unmarshal(merged, &next); err != nil {
		s.mu.Unlock()
		return model.Settings{}, problem.InvalidParams(err.Error())
	}
	if errs := validate(next); len(errs) > 0 {
		s.mu.Unlock()
		return model.Settings{}, problem.InvalidParams("Invalid settings.", errs...)
	}
	if err := s.db.PutKV(ctx, kvKey, next); err != nil {
		s.mu.Unlock()
		return model.Settings{}, err
	}
	s.cur = next
	ls := append([]func(model.Settings){}, s.listeners...)
	s.mu.Unlock()
	for _, fn := range ls {
		fn(next)
	}
	return next, nil
}

func validate(v model.Settings) []problem.FieldError {
	var errs []problem.FieldError
	add := func(p, m string) { errs = append(errs, problem.FieldError{Pointer: p, Message: m}) }
	if b := v.Downloads.BandwidthLimitBps; b != nil && *b < 100000 {
		add("/downloads/bandwidth_limit_bps", "must be at least 100000 or null")
	}
	if w := v.Downloads.DefaultWindow; w != nil && (!hhmm.MatchString(w.Start) || !hhmm.MatchString(w.End)) {
		add("/downloads/default_window", "start and end must be HH:MM")
	}
	if n := v.Downloads.MaxSmallDownloads; n < 0 || n > 3 {
		add("/downloads/max_small_downloads", "must be 0 to 3")
	}
	if p := v.Storage.ReservePercent; p < 0 || p > 50 {
		add("/storage/reserve_percent", "must be 0 to 50")
	}
	if v.Storage.ReserveMinBytes < 0 {
		add("/storage/reserve_min_bytes", "must not be negative")
	}
	if u, err := url.Parse(v.Manifest.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		add("/catalog/url", "must be an http(s) URL")
	}
	return errs
}
