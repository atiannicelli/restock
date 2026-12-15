// Package alerts raises, deduplicates, acknowledges and resolves admin alerts.
package alerts

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// Alert codes (api/admin.openapi.yaml Alert.code).
const (
	ResupplyFailed       = "resupply_failed"
	ResupplySkippedSpace = "resupply_skipped_space"
	ServiceFailed        = "service_failed"
	DockOffline          = "dock_offline"
	DockLowSpace         = "dock_low_space"
	InternetLost         = "internet_lost"
	InternetRestored     = "internet_restored"
	SharingAutoEnabled   = "sharing_auto_enabled"
	ManifestSyncFailed   = "manifest_sync_failed"
	ItemRetired          = "item_retired"
	CredentialsNeeded    = "credentials_needed"
	SeaworthyFailed      = "seaworthy_failed"
	MediaUpgradeWaiting  = "media_upgrade_waiting"
	MediaNotBackedUp     = "media_not_backed_up"
	MediaSetupFailed     = "media_setup_failed"

	Info     = "info"
	Warning  = "warning"
	Critical = "critical"

	Open         = "open"
	Acknowledged = "acknowledged"
	Resolved     = "resolved"
)

// Raiser is what other packages need to raise and clear alerts.
type Raiser interface {
	Raise(ctx context.Context, code, severity, title, message string, subject model.Subject) *model.Alert
	Resolve(ctx context.Context, code string, subject model.Subject)
}

// Manager stores alerts. Raising an alert with the same code and subject as an unresolved one updates it (count,
// last_seen_at) instead of creating another.
type Manager struct {
	db  *store.DB
	bus *events.Bus
	log *slog.Logger
	mu  sync.Mutex
	now func() time.Time
}

func New(db *store.DB, bus *events.Bus, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	return &Manager{db: db, bus: bus, log: log, now: func() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }}
}

func (m *Manager) findActive(ctx context.Context, code string, subject model.Subject) (*model.Alert, error) {
	all, err := store.List[model.Alert](ctx, m.db, store.KindAlert, store.Query{
		Where: "json_extract(data,'$.code') = ? AND json_extract(data,'$.state') != 'resolved'",
		Args:  []any{code},
		Desc:  true,
	})
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Subject == subject {
			return &all[i], nil
		}
	}
	return nil, nil
}

func (m *Manager) publish(a *model.Alert) {
	if m.bus != nil {
		m.bus.Publish(events.AlertRaised, a)
	}
}

func (m *Manager) Raise(ctx context.Context, code, severity, title, message string, subject model.Subject) *model.Alert {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	a, err := m.findActive(ctx, code, subject)
	if err != nil {
		m.log.Error("alerts: lookup", "err", err)
	}
	if a != nil {
		a.LastSeenAt = now
		a.Count++
		a.Severity, a.Title, a.Message = severity, title, message
	} else {
		a = &model.Alert{ID: ids.New(ids.Alert), Code: code, Severity: severity, Title: title, Message: message,
			State: Open, CreatedAt: now, LastSeenAt: now, Count: 1, Subject: subject}
	}
	if err := m.db.Put(ctx, store.KindAlert, a.ID, a); err != nil {
		m.log.Error("alerts: save", "err", err)
	}
	m.log.Warn("alert", "code", code, "title", title, "message", message)
	m.publish(a)
	return a
}

func (m *Manager) Resolve(ctx context.Context, code string, subject model.Subject) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, err := m.findActive(ctx, code, subject)
	if err != nil || a == nil {
		return
	}
	now := m.now()
	a.State = Resolved
	a.ResolvedAt = &now
	if err := m.db.Put(ctx, store.KindAlert, a.ID, a); err != nil {
		m.log.Error("alerts: save", "err", err)
	}
	m.publish(a)
}

// Acknowledge marks an open alert as seen. Other states are returned unchanged.
func (m *Manager) Acknowledge(ctx context.Context, id string) (*model.Alert, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var a model.Alert
	if err := m.db.Get(ctx, store.KindAlert, id, &a); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, problem.NotFound("No such alert.")
		}
		return nil, err
	}
	if a.State == Open {
		now := m.now()
		a.State = Acknowledged
		a.AcknowledgedAt = &now
		if err := m.db.Put(ctx, store.KindAlert, a.ID, &a); err != nil {
			return nil, err
		}
		m.publish(&a)
	}
	return &a, nil
}

// List returns alerts in a state ("open", "acknowledged", "resolved" or "all"), newest first.
func (m *Manager) List(ctx context.Context, state string, limit int, cursor string) ([]model.Alert, *string, error) {
	q := store.Query{Desc: true, Limit: limit, After: cursor}
	if state != "" && state != "all" {
		q.Where = "json_extract(data,'$.state') = ?"
		q.Args = []any{state}
	}
	return store.Page(ctx, m.db, store.KindAlert, q, func(a model.Alert) string { return a.ID })
}

// OpenCount is the number of open alerts.
func (m *Manager) OpenCount(ctx context.Context) int {
	n, _ := m.db.Count(ctx, store.KindAlert, "json_extract(data,'$.state') = ?", Open)
	return n
}

var _ Raiser = (*Manager)(nil)
