// Package manifestsvc runs manifest syncs (on demand and daily while online), reports manifest status and manages the
// user's custom cargo.
package manifestsvc

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/settings"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// SyncInterval is how often the manifest is checked while online.
const SyncInterval = 24 * time.Hour

const syncKey = "manifest_sync"

// Info is the admin ManifestInfo.
type Info struct {
	Version        string         `json:"version"`
	BuiltAt        time.Time      `json:"built_at"`
	Commit         string         `json:"commit,omitempty"`
	Source         string         `json:"source"`
	LastSyncAt     *time.Time     `json:"last_sync_at"`
	LastSyncResult *string        `json:"last_sync_result"`
	LastSyncError  map[string]any `json:"last_sync_error"`
	NextSyncAt     *time.Time     `json:"next_sync_at"`
	ItemCount      int            `json:"item_count"`
	LoadoutCount   int            `json:"loadout_count"`
}

// SyncResult is the admin ManifestSyncResult.
type SyncResult struct {
	Result       string         `json:"result"`
	Manifest     Info           `json:"manifest"`
	Error        map[string]any `json:"error"`
	ChangedItems []string       `json:"changed_items"`
}

type syncState struct {
	At     *time.Time     `json:"at"`
	Result string         `json:"result"`
	Error  map[string]any `json:"error"`
}

// Service wraps the manifest store.
type Service struct {
	Store    *manifest.Store
	db       *store.DB
	bus      *events.Bus
	alerts   *alerts.Manager
	settings *settings.Store
	log      *slog.Logger
	// Online reports whether the internet is reachable (nil means always).
	Online func() bool
	// Changed is called with the ids of items that changed or were removed after a sync that updated the manifest.
	Changed func(ids []string)

	mu     sync.Mutex
	state  syncState
	syncMu sync.Mutex
}

func New(st *manifest.Store, db *store.DB, bus *events.Bus, al *alerts.Manager, set *settings.Store, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{Store: st, db: db, bus: bus, alerts: al, settings: set, log: log}
}

// Load restores the last sync state and the custom cargo.
func (s *Service) Load(ctx context.Context) error {
	var st syncState
	if ok, err := s.db.GetKV(ctx, syncKey, &st); err != nil {
		return err
	} else if ok {
		s.state = st
	}
	return s.reloadCustom(ctx)
}

// Info returns the manifest status.
func (s *Service) Info() Info {
	snap := s.Store.Snapshot()
	s.mu.Lock()
	st := s.state
	s.mu.Unlock()
	in := Info{
		Version: snap.Version(), BuiltAt: snap.File.BuiltAt, Commit: snap.File.Commit, Source: snap.Source,
		LastSyncAt: st.At, LastSyncError: st.Error, LoadoutCount: len(snap.Loadouts()),
	}
	if in.Version == "" {
		in.Version = "00000000T000000Z"
	}
	if st.Result != "" {
		r := st.Result
		in.LastSyncResult = &r
	}
	for _, it := range snap.Supplies() {
		if !it.IsCustom() {
			in.ItemCount++
		}
	}
	if s.settings == nil || s.settings.Get().Manifest.AutoSync {
		next := time.Now().UTC().Truncate(time.Second)
		if st.At != nil {
			next = st.At.Add(SyncInterval)
		}
		in.NextSyncAt = &next
	}
	return in
}

// Sync fetches the manifest now.
func (s *Service) Sync(ctx context.Context) SyncResult {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	url := ""
	if s.settings != nil {
		url = s.settings.Get().Manifest.URL
	}
	result, changed, err := s.Store.Sync(ctx, url)
	now := time.Now().UTC().Truncate(time.Second)
	st := syncState{At: &now, Result: result}
	if err != nil {
		st.Result = "failed"
		p := problem.Unreachable(err.Error())
		var unreachable *manifest.ErrUnreachable
		if !errors.As(err, &unreachable) {
			p = problem.Internal(err.Error())
		}
		st.Error = p.Body()
		s.log.Warn("manifest sync failed", "err", err)
		if s.alerts != nil {
			s.alerts.Raise(ctx, alerts.ManifestSyncFailed, alerts.Warning, "Manifest update failed", err.Error(), model.Subject{})
		}
	} else if s.alerts != nil {
		s.alerts.Resolve(ctx, alerts.ManifestSyncFailed, model.Subject{})
	}
	s.mu.Lock()
	s.state = st
	s.mu.Unlock()
	if err := s.db.PutKV(ctx, syncKey, st); err != nil {
		s.log.Error("manifest: save sync state", "err", err)
	}
	info := s.Info()
	if changed == nil {
		changed = []string{}
	}
	if result == "updated" {
		s.log.Info("manifest updated", "version", info.Version, "changed", len(changed))
		if s.bus != nil {
			s.bus.Publish(events.ManifestUpdated, info)
		}
		if s.Changed != nil && len(changed) > 0 {
			s.Changed(changed)
		}
	}
	return SyncResult{Result: st.Result, Manifest: info, Error: st.Error, ChangedItems: changed}
}

// Run syncs once a day while online and auto sync is on.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		if s.due() {
			s.Sync(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) due() bool {
	if s.settings != nil && !s.settings.Get().Manifest.AutoSync {
		return false
	}
	if s.Online != nil && !s.Online() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.At == nil || time.Since(*s.state.At) >= SyncInterval
}

// CustomInput is the admin CustomCargoInput.
type CustomInput struct {
	Title       string          `json:"title"`
	Summary     string          `json:"summary"`
	Category    string          `json:"category"`
	Adapter     string          `json:"adapter"`
	Config      json.RawMessage `json:"config"`
	Licence     CustomLicence   `json:"licence"`
	Attribution string          `json:"attribution"`
	Schedule    *model.Schedule `json:"schedule"`
	Rights      bool            `json:"rights_confirmed"`
}

type CustomLicence struct {
	SPDX string `json:"spdx"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Custom returns the custom cargo.
func (s *Service) Custom(ctx context.Context) ([]manifest.Supply, error) {
	return store.List[manifest.Supply](ctx, s.db, store.KindCustomCargo, store.Query{})
}

func (s *Service) reloadCustom(ctx context.Context) error {
	items, err := s.Custom(ctx)
	if err != nil {
		return err
	}
	s.Store.SetCustom(items)
	return nil
}

// CreateCustom adds a custom cargo.
func (s *Service) CreateCustom(ctx context.Context, in CustomInput) (*manifest.Supply, error) {
	it, err := buildCustom(in)
	if err != nil {
		return nil, err
	}
	base := it.ID
	snap := s.Store.Snapshot()
	for n := 2; ; n++ {
		if _, taken := snap.Supply(it.ID); !taken {
			break
		}
		it.ID = trimID(base, 60) + "-" + strconv.Itoa(n)
	}
	if err := s.db.Put(ctx, store.KindCustomCargo, it.ID, it); err != nil {
		return nil, err
	}
	return it, s.reloadCustom(ctx)
}

// UpdateCustom replaces a custom cargo, keeping its id.
func (s *Service) UpdateCustom(ctx context.Context, id string, in CustomInput) (*manifest.Supply, error) {
	var old manifest.Supply
	if err := s.db.Get(ctx, store.KindCustomCargo, id, &old); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, problem.NotFound("No such custom cargo.")
		}
		return nil, err
	}
	it, err := buildCustom(in)
	if err != nil {
		return nil, err
	}
	it.ID = id
	if err := s.db.Put(ctx, store.KindCustomCargo, id, it); err != nil {
		return nil, err
	}
	return it, s.reloadCustom(ctx)
}

// DeleteCustom removes a custom cargo. inUse reports whether a store entry still uses it.
func (s *Service) DeleteCustom(ctx context.Context, id string, inUse bool) error {
	var old manifest.Supply
	if err := s.db.Get(ctx, store.KindCustomCargo, id, &old); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return problem.NotFound("No such custom cargo.")
		}
		return err
	}
	if inUse {
		return problem.Conflict("cargo_in_use", "Remove the item from the store list first.")
	}
	if err := s.db.Delete(ctx, store.KindCustomCargo, id); err != nil {
		return err
	}
	return s.reloadCustom(ctx)
}

var categories = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range manifest.Categories {
		m[c.ID] = true
	}
	return m
}()

func buildCustom(in CustomInput) (*manifest.Supply, error) {
	var errs []problem.FieldError
	add := func(p, m string) { errs = append(errs, problem.FieldError{Pointer: p, Message: m}) }
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len(in.Title) > 120 {
		add("/title", "is required (up to 120 characters)")
	}
	if !categories[in.Category] || in.Category == "runtime" {
		add("/category", "is not a category custom cargo can use")
	}
	if !in.Rights {
		add("/rights_confirmed", "must be true")
	}
	if strings.TrimSpace(in.Licence.Name) == "" {
		add("/licence/name", "is required")
	}
	if strings.TrimSpace(in.Attribution) == "" {
		add("/attribution", "is required")
	}
	it := &manifest.Supply{
		SchemaVersion: 1, ID: "custom-" + slug(in.Title), Title: in.Title, Summary: in.Summary, Category: in.Category,
		Phase: "mvp", Source: manifest.Source{Adapter: in.Adapter, Config: in.Config}, DefaultVariant: "default",
		Variants:    []manifest.Variant{{ID: "default", Title: "Default", Tier: "standard"}},
		Attribution: in.Attribution,
		Licence:     manifest.Licence{SPDX: in.Licence.SPDX, Name: in.Licence.Name, URL: in.Licence.URL},
		Serve:       manifest.Serve{Service: "files", Section: "files"},
		Storage:     manifest.Storage{Dir: "files"},
		Schedule:    model.Schedule{Kind: "interval", Every: "P1M"},
	}
	if it.Summary == "" {
		it.Summary = in.Title
	}
	if it.Licence.SPDX == "" {
		it.Licence.SPDX = "LicenseRef-custom"
	}
	sourceURL := ""
	switch in.Adapter {
	case "http-file":
		var c struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(in.Config, &c); err != nil || !strings.HasPrefix(c.URL, "https://") {
			add("/config/url", "must be an https URL")
		}
		sourceURL = c.URL
		it.Size = manifest.Size{Resolver: "http-head", Accuracy: "exact"}
		if strings.HasSuffix(strings.ToLower(c.URL), ".zim") {
			it.Serve = manifest.Serve{Service: "kiwix", Section: "library"}
			it.Storage = manifest.Storage{Dir: "library"}
			it.Requires = []string{"runtime-kiwix-tools"}
		}
	case "http-index":
		var c struct {
			IndexURL  string `json:"index_url"`
			Format    string `json:"format"`
			SizeField string `json:"size_field"`
		}
		if err := json.Unmarshal(in.Config, &c); err != nil || !strings.HasPrefix(c.IndexURL, "https://") {
			add("/config/index_url", "must be an https URL")
		}
		if c.Format != "html" && c.Format != "json" {
			add("/config/format", "must be html or json")
		}
		sourceURL = c.IndexURL
		it.Size = manifest.Size{Resolver: "http-head", Accuracy: "exact"}
		if c.SizeField != "" {
			it.Size.Resolver = "index-field"
		}
	case "kiwix-opds":
		var c struct {
			ManifestURL string `json:"manifest_url"`
			Books       []struct {
				Name string `json:"name"`
			} `json:"books"`
		}
		if err := json.Unmarshal(in.Config, &c); err != nil || len(c.Books) == 0 {
			add("/config/books", "lists at least one book")
		}
		sourceURL = c.ManifestURL
		if sourceURL == "" {
			sourceURL = "https://library.kiwix.org/"
		}
		it.Size = manifest.Size{Resolver: "kiwix-length", Accuracy: "exact"}
		it.Serve = manifest.Serve{Service: "kiwix", Section: "library"}
		it.Storage = manifest.Storage{Dir: "library"}
		it.Requires = []string{"runtime-kiwix-tools"}
		it.Schedule = model.Schedule{Kind: "on_release", CheckEvery: "P1W"}
	default:
		add("/adapter", "must be http-file, http-index or kiwix-opds")
	}
	if it.Licence.URL == "" {
		it.Licence.URL = sourceURL
	}
	if in.Schedule != nil {
		it.Schedule = *in.Schedule
		switch {
		case it.Schedule.Kind == "on_release" && it.Schedule.CheckEvery == "",
			it.Schedule.Kind == "interval" && it.Schedule.Every == "",
			it.Schedule.Kind != "on_release" && it.Schedule.Kind != "interval" && it.Schedule.Kind != "manual":
			add("/schedule", "is not a valid schedule")
		}
	}
	if len(errs) > 0 {
		return nil, problem.InvalidParams("The custom cargo is not valid.", errs...)
	}
	return it, nil
}

func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.TrimSuffix(b.String(), "-")
	if out == "" {
		out = "item"
	}
	return trimID(out, 56)
}

func trimID(s string, n int) string {
	if len(s) > n {
		s = strings.TrimSuffix(s[:n], "-")
	}
	return s
}
