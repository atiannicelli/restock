package core

import (
	"context"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Served is a store entry as the serving layer sees it.
type Served struct {
	Entry *model.StoreEntry
	Item  *manifest.Supply
	// Dir is the absolute path of the active version folder, or "" for items kept in an external store (Ollama).
	Dir string
	// Files are the active version's files, relative to Dir.
	Files []string
}

// Service is one serving backend (kiwix, maps, search, ollama, files). The pipeline calls Activate after a new
// version is in place, then Health; on a failed health check it calls Activate again with the previous version.
// Implementations must make Activate idempotent and hot (no restart of other entries' serving where avoidable).
type Service interface {
	// ID is the manifest serve.service name.
	ID() string
	Activate(ctx context.Context, s Served) error
	Deactivate(ctx context.Context, s Served) error
	Health(ctx context.Context, s Served) error
}

// ServiceSet dispatches to the Service named by each item's serve.service.
type ServiceSet map[string]Service

func (m ServiceSet) For(item *manifest.Supply) Service {
	if item == nil {
		return nil
	}
	return m[item.Serve.Service]
}

// UpgradeGate is implemented by services whose version changes need care, such as Jellyfin, whose database a new
// major version rewrites. When a resupply finds a new version of an entry that already has one, the pipeline asks it
// before downloading; a non-empty answer skips the resupply with that message.
type UpgradeGate interface {
	// HoldUpgrade returns why the change from active to next must wait for the admin, or "" to go ahead. It must not
	// block or call into the pipeline.
	HoldUpgrade(s Served, active, next string) string
}

// SlowHealth is implemented by services that take longer than the pipeline's default to pass a health check after
// activation, for example while migrating their database.
type SlowHealth interface {
	HealthTimeout() time.Duration
}
