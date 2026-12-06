package core

import (
	"context"

	"github.com/atiannicelli/restock/restockd/internal/catalog"
	"github.com/atiannicelli/restock/restockd/internal/model"
)

// Served is a stock entry as the serving layer sees it.
type Served struct {
	Entry *model.StockEntry
	Item  *catalog.Item
	// Dir is the absolute path of the active version folder, or "" for items kept in an external store (Ollama).
	Dir string
	// Files are the active version's files, relative to Dir.
	Files []string
}

// Service is one serving backend (kiwix, maps, search, ollama, files). The pipeline calls Activate after a new
// version is in place, then Health; on a failed health check it calls Activate again with the previous version.
// Implementations must make Activate idempotent and hot (no restart of other entries' serving where avoidable).
type Service interface {
	// ID is the catalog serve.service name.
	ID() string
	Activate(ctx context.Context, s Served) error
	Deactivate(ctx context.Context, s Served) error
	Health(ctx context.Context, s Served) error
}

// ServiceSet dispatches to the Service named by each item's serve.service.
type ServiceSet map[string]Service

func (m ServiceSet) For(item *catalog.Item) Service {
	if item == nil {
		return nil
	}
	return m[item.Serve.Service]
}
