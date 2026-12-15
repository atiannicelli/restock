// Package catalogsvc runs catalog syncs (on demand and daily while online), reports catalog status and manages the
// user's custom items.
package catalogsvc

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
	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/settings"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// SyncInterval is how often the catalog is checked while online.
const SyncInterval = 24 * time.Hour

const syncKey = "catalog_sync"

// Info is the admin CatalogInfo.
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
	KitCount       int            `json:"kit_count"`
}

// SyncResult is the admin CatalogSyncResult.
type SyncResult struct {
	Result       string         `json:"result"`
	Catalog      Info           `json:"catalog"`
	Error        map[string]any `json:"error"`
	ChangedItems []string       `json:"changed_items"`
}

type syncState struct {
	At     *time.Time     `json:"at"`
	Result string         `json:"result"`
	Error  map[string]any `json:"error"`
}

// Service wraps the catalog store.
type Service struct {
	Store    *catalog.Store
	db       *store.DB
	bus      *events.Bus
	alerts   *alerts.Manager
	settings *settings.Store
	log      *slog.Logger
	// Online reports whether the internet is reachable (nil means always).
	Online func() bool
	// Changed is called with the ids of items that changed or were removed after a sync that updated the catalog.
	Changed func(ids []string)

	mu     sync.Mutex
	state  syncState
	syncMu sync.Mutex
}

func New(st *catalog.Store, db *store.DB, bus *events.Bus, al *alerts.Manager, set *settings.Store, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{Store: st, db: db, bus: bus, alerts: al, settings: set, log: log}
}

// Load restores the last sync state and the custom items.
func (s *Service) Load(ctx context.Context) error {
	var st syncState
	if ok, err := s.db.GetKV(ctx, syncKey, &st); err != nil {
		return err
	} else if ok {
		s.state = st
	}
	return s.reloadCustom(ctx)
}

// Info returns the catalog status.
func (s *Service) Info() Info {
	snap := s.Store.Snapshot()
	s.mu.Lock()
	st := s.state
	s.mu.Unlock()
	in := Info{
		Version: snap.Version(), BuiltAt: snap.File.BuiltAt, Commit: snap.File.Commit, Source: snap.Source,
		LastSyncAt: st.At, LastSyncError: st.Error, KitCount: len(snap.Kits()),
	}
	if in.Version == "" {
		in.Version = "00000000T000000Z"
	}
	if st.Result != "" {
		r := st.Result
		in.LastSyncResult = &r
	}
	for _, it := range snap.Items() {
		if !it.IsCustom() {
			in.ItemCount++
		}
	}
	if s.settings == nil || s.settings.Get().Catalog.AutoSync {
		next := time.Now().UTC().Truncate(time.Second)
		if st.At != nil {
			next = st.At.Add(SyncInterval)
		}
		in.NextSyncAt = &next
	}
	return in
}

// Sync fetches the catalog now.
func (s *Service) Sync(ctx context.Context) SyncResult {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	url := ""
	if s.settings != nil {
		url = s.settings.Get().Catalog.URL
	}
	result, changed, err := s.Store.Sync(ctx, url)
	now := time.Now().UTC().Truncate(time.Second)
	st := syncState{At: &now, Result: result}
	if err != nil {
		st.Result = "failed"
		p := problem.Unreachable(err.Error())
		var unreachable *catalog.ErrUnreachable
		if !errors.As(err, &unreachable) {
			p = problem.Internal(err.Error())
		}
		st.Error = p.Body()
		s.log.Warn("catalog sync failed", "err", err)
		if s.alerts != nil {
			s.alerts.Raise(ctx, alerts.CatalogSyncFailed, alerts.Warning, "Catalog update failed", err.Error(), model.Subject{})
		}
	} else if s.alerts != nil {
		s.alerts.Resolve(ctx, alerts.CatalogSyncFailed, model.Subject{})
	}
	s.mu.Lock()
	s.state = st
	s.mu.Unlock()
	if err := s.db.PutKV(ctx, syncKey, st); err != nil {
		s.log.Error("catalog: save sync state", "err", err)
	}
	info := s.Info()
	if changed == nil {
		changed = []string{}
	}
	if result == "updated" {
		s.log.Info("catalog updated", "version", info.Version, "changed", len(changed))
		if s.bus != nil {
			s.bus.Publish(events.CatalogUpdated, info)
		}
		if s.Changed != nil && len(changed) > 0 {
			s.Changed(changed)
		}
	}
	return SyncResult{Result: st.Result, Catalog: info, Error: st.Error, ChangedItems: changed}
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
	if s.settings != nil && !s.settings.Get().Catalog.AutoSync {
		return false
	}
	if s.Online != nil && !s.Online() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.At == nil || time.Since(*s.state.At) >= SyncInterval
}

// CustomInput is the admin CustomItemInput.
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

// Custom returns the custom items.
func (s *Service) Custom(ctx context.Context) ([]catalog.Item, error) {
	return store.List[catalog.Item](ctx, s.db, store.KindCustomItem, store.Query{})
}

func (s *Service) reloadCustom(ctx context.Context) error {
	items, err := s.Custom(ctx)
	if err != nil {
		return err
	}
	s.Store.SetCustom(items)
	return nil
}

// CreateCustom adds a custom item.
func (s *Service) CreateCustom(ctx context.Context, in CustomInput) (*catalog.Item, error) {
	it, err := buildCustom(in)
	if err != nil {
		return nil, err
	}
	base := it.ID
	snap := s.Store.Snapshot()
	for n := 2; ; n++ {
		if _, taken := snap.Item(it.ID); !taken {
			break
		}
		it.ID = trimID(base, 60) + "-" + strconv.Itoa(n)
	}
	if err := s.db.Put(ctx, store.KindCustomItem, it.ID, it); err != nil {
		return nil, err
	}
	return it, s.reloadCustom(ctx)
}

// UpdateCustom replaces a custom item, keeping its id.
func (s *Service) UpdateCustom(ctx context.Context, id string, in CustomInput) (*catalog.Item, error) {
	var old catalog.Item
	if err := s.db.Get(ctx, store.KindCustomItem, id, &old); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, problem.NotFound("No such custom item.")
		}
		return nil, err
	}
	it, err := buildCustom(in)
	if err != nil {
		return nil, err
	}
	it.ID = id
	if err := s.db.Put(ctx, store.KindCustomItem, id, it); err != nil {
		return nil, err
	}
	return it, s.reloadCustom(ctx)
}

// DeleteCustom removes a custom item. inUse reports whether a stock entry still uses it.
func (s *Service) DeleteCustom(ctx context.Context, id string, inUse bool) error {
	var old catalog.Item
	if err := s.db.Get(ctx, store.KindCustomItem, id, &old); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return problem.NotFound("No such custom item.")
		}
		return err
	}
	if inUse {
		return problem.Conflict("item_in_use", "Remove the item from the stock list first.")
	}
	if err := s.db.Delete(ctx, store.KindCustomItem, id); err != nil {
		return err
	}
	return s.reloadCustom(ctx)
}

var categories = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range catalog.Categories {
		m[c.ID] = true
	}
	return m
}()

func buildCustom(in CustomInput) (*catalog.Item, error) {
	var errs []problem.FieldError
	add := func(p, m string) { errs = append(errs, problem.FieldError{Pointer: p, Message: m}) }
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len(in.Title) > 120 {
		add("/title", "is required (up to 120 characters)")
	}
	if !categories[in.Category] || in.Category == "runtime" {
		add("/category", "is not a category custom items can use")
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
	it := &catalog.Item{
		SchemaVersion: 1, ID: "custom-" + slug(in.Title), Title: in.Title, Summary: in.Summary, Category: in.Category,
		Phase: "mvp", Source: catalog.Source{Adapter: in.Adapter, Config: in.Config}, DefaultVariant: "default",
		Variants:    []catalog.Variant{{ID: "default", Title: "Default", Tier: "standard"}},
		Attribution: in.Attribution,
		Licence:     catalog.Licence{SPDX: in.Licence.SPDX, Name: in.Licence.Name, URL: in.Licence.URL},
		Serve:       catalog.Serve{Service: "files", Section: "files"},
		Storage:     catalog.Storage{Dir: "files"},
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
		it.Size = catalog.Size{Resolver: "http-head", Accuracy: "exact"}
		if strings.HasSuffix(strings.ToLower(c.URL), ".zim") {
			it.Serve = catalog.Serve{Service: "kiwix", Section: "library"}
			it.Storage = catalog.Storage{Dir: "library"}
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
		it.Size = catalog.Size{Resolver: "http-head", Accuracy: "exact"}
		if c.SizeField != "" {
			it.Size.Resolver = "index-field"
		}
	case "kiwix-opds":
		var c struct {
			CatalogURL string `json:"catalog_url"`
			Books      []struct {
				Name string `json:"name"`
			} `json:"books"`
		}
		if err := json.Unmarshal(in.Config, &c); err != nil || len(c.Books) == 0 {
			add("/config/books", "lists at least one book")
		}
		sourceURL = c.CatalogURL
		if sourceURL == "" {
			sourceURL = "https://library.kiwix.org/"
		}
		it.Size = catalog.Size{Resolver: "kiwix-length", Accuracy: "exact"}
		it.Serve = catalog.Serve{Service: "kiwix", Section: "library"}
		it.Storage = catalog.Storage{Dir: "library"}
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
		return nil, problem.InvalidParams("The custom item is not valid.", errs...)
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
