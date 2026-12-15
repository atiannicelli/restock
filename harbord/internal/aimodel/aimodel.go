// Package aimodel lists the stocked Ollama models from the stock list and the catalog.
package aimodel

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// Stocked is a stocked model with an active version.
type Stocked struct {
	Entry model.StockEntry
	Item  *catalog.Item
	// Name is the Ollama model name, for example "qwen3:8b".
	Name     string
	RAMBytes int64
}

// OllamaName is the Ollama name the item's variant pulls.
func OllamaName(it *catalog.Item, variant string) string {
	raw, err := it.ResolvedSource(variant)
	if err != nil {
		return ""
	}
	var c struct {
		Model string `json:"model"`
		Tag   string `json:"tag"`
	}
	if json.Unmarshal(raw, &c) != nil || c.Model == "" {
		return ""
	}
	if c.Tag == "" {
		c.Tag = "latest"
	}
	return c.Model + ":" + c.Tag
}

// List returns the stocked models that have an active version, largest first.
func List(ctx context.Context, db *store.DB, snap *catalog.Snapshot) ([]Stocked, error) {
	entries, err := store.List[model.StockEntry](ctx, db, store.KindStock, store.Query{})
	if err != nil {
		return nil, err
	}
	var out []Stocked
	for _, e := range entries {
		if e.Version == nil || e.State == model.StockRemoving {
			continue
		}
		it, ok := snap.Item(e.ItemID)
		if !ok || it.Model == nil {
			continue
		}
		name := e.Internal.Meta["ollama_name"]
		if name == "" {
			name = OllamaName(it, e.Variant)
		}
		if name == "" {
			continue
		}
		s := Stocked{Entry: e, Item: it, Name: name}
		if v, err := it.Variant(e.Variant); err == nil {
			s.RAMBytes = v.RAMBytes
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].RAMBytes != out[j].RAMBytes {
			return out[i].RAMBytes > out[j].RAMBytes
		}
		return out[i].Entry.ID < out[j].Entry.ID
	})
	return out, nil
}
