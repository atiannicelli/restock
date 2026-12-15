// Package aimodel lists the stowed Ollama models from the store list and the manifest.
package aimodel

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// Stowed is a stowed model with an active version.
type Stowed struct {
	Entry model.StoreEntry
	Item  *manifest.Supply
	// Name is the Ollama model name, for example "qwen3:8b".
	Name     string
	RAMBytes int64
}

// OllamaName is the Ollama name the item's variant pulls.
func OllamaName(it *manifest.Supply, variant string) string {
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

// List returns the stowed models that have an active version, largest first.
func List(ctx context.Context, db *store.DB, snap *manifest.Snapshot) ([]Stowed, error) {
	entries, err := store.List[model.StoreEntry](ctx, db, store.KindStore, store.Query{})
	if err != nil {
		return nil, err
	}
	var out []Stowed
	for _, e := range entries {
		if e.Version == nil || e.State == model.StoreRemoving {
			continue
		}
		it, ok := snap.Supply(e.SupplyID)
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
		s := Stowed{Entry: e, Item: it, Name: name}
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
