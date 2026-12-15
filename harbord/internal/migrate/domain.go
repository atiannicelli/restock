package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The domain rename (#21) changes names that are stored: document kinds, JSON keys and a few enum values in the
// state database, a KV key, and the per-dock inventory file. These tables hold the old names on purpose, so this is
// one of the places where the old vocabulary lives. Every step is idempotent: a second run finds nothing to change.

// docKinds renames docs.kind.
var docKinds = map[string]string{
	"stock":       "stores",
	"plan":        "stow_plan",
	"history":     "logbook",
	"volume":      "dock",
	"custom_item": "custom_cargo",
	"readiness":   "seaworthy",
}

// kvKeys renames kv.key.
var kvKeys = map[string]string{"catalog_sync": "manifest_sync"}

// jsonKeys renames object keys anywhere in a stored document.
var jsonKeys = map[string]string{
	"stock_id":           "store_id",
	"stock_ids":          "store_ids",
	"item_id":            "supply_id",
	"volume_id":          "dock_id",
	"from_volume_id":     "from_dock_id",
	"plan_id":            "stow_plan_id",
	"kit_id":             "loadout_id",
	"kit":                "loadout",
	"kit_count":          "loadout_count",
	"last_restocked_at":  "last_resupplied_at",
	"restock_used_bytes": "stores_used_bytes",
	"catalog":            "manifest",
	"catalog_url":        "manifest_url",
	"catalog_version":    "manifest_version",
	"stock":              "stores",
	"stocked":            "stowed",
	"volumes":            "docks",
}

// jsonValues renames string values, but only under the key they belong to, so free text is never touched.
var jsonValues = map[string]map[string]string{
	"state":    {"stocking": "stowing"},
	"kind":     {"stock": "stow", "restock": "resupply", "move_volume": "move_dock"},
	"trigger":  {"plan": "stow_plan"},
	"phase":    {"preflight": "stow_plan"},
	"source":   {"catalog": "manifest"},
	"added_by": {"kit": "loadout"},
}

// codePrefixes rename alert and problem codes (and the URN that ends in one).
var codePrefixes = []struct{ old, new string }{
	{"volume_", "dock_"}, {"slow_volume", "slow_dock"}, {"restock_", "resupply_"}, {"readiness_", "seaworthy_"},
	{"catalog_", "manifest_"}, {"plan_", "stow_plan_"}, {"item_in_use", "cargo_in_use"},
	{"media_not_stocked", "media_not_stowed"},
}

func renameCode(code string) string {
	for _, p := range codePrefixes {
		if strings.HasPrefix(code, p.old) {
			return p.new + strings.TrimPrefix(code, p.old)
		}
	}
	return code
}

// transformJSON applies the key and value renames to a JSON document. It reports whether anything changed.
func transformJSON(b []byte) ([]byte, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false, err
	}
	nv, changed := walk(v, "")
	if !changed {
		return b, false, nil
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(nv); err != nil {
		return nil, false, err
	}
	return bytes.TrimRight(out.Bytes(), "\n"), true, nil
}

func walk(v any, key string) (any, bool) {
	changed := false
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			nk := k
			if r, ok := jsonKeys[k]; ok {
				nk, changed = r, true
			}
			nval, c := walk(val, nk)
			changed = changed || c
			out[nk] = nval
		}
		return out, changed
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			var c bool
			out[i], c = walk(val, key)
			changed = changed || c
		}
		return out, changed
	case string:
		if m, ok := jsonValues[key]; ok {
			if r, ok := m[x]; ok {
				return r, true
			}
		}
		if key == "code" {
			if r := renameCode(x); r != x {
				return r, true
			}
		}
		if key == "type" && strings.HasPrefix(x, "urn:restock:problem:") {
			return "urn:snug-harbor:problem:" + renameCode(strings.TrimPrefix(x, "urn:restock:problem:")), true
		}
		if key == "type" && strings.HasPrefix(x, "urn:snug-harbor:problem:") {
			code := strings.TrimPrefix(x, "urn:snug-harbor:problem:")
			if r := renameCode(code); r != code {
				return "urn:snug-harbor:problem:" + r, true
			}
		}
	}
	return v, false
}

// migrateDomain renames the stored domain vocabulary in the open state database, in one transaction.
func migrateDomain(ctx context.Context, db *sql.DB, r *Report) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	type docRow struct{ kind, id, data string }
	rows, err := tx.QueryContext(ctx, `SELECT kind, id, data FROM docs`)
	if err != nil {
		return err
	}
	var docs []docRow
	for rows.Next() {
		var d docRow
		if err := rows.Scan(&d.kind, &d.id, &d.data); err != nil {
			rows.Close()
			return err
		}
		docs = append(docs, d)
	}
	rows.Close()
	var nDocs, nKinds int
	for _, d := range docs {
		nk := d.kind
		if r, ok := docKinds[d.kind]; ok {
			nk = r
		}
		nd, changed, err := transformJSON([]byte(d.data))
		if err != nil {
			r.warnf("doc %s/%s is not JSON, left as it is: %v", d.kind, d.id, err)
			nd, changed = []byte(d.data), false
		}
		if nk == d.kind && !changed {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE docs SET kind=?, data=?, updated_at=? WHERE kind=? AND id=?`,
			nk, string(nd), now, d.kind, d.id); err != nil {
			return fmt.Errorf("rename doc %s/%s: %w", d.kind, d.id, err)
		}
		if nk != d.kind {
			nKinds++
		}
		nDocs++
	}

	type kvRow struct{ key, value string }
	krows, err := tx.QueryContext(ctx, `SELECT key, value FROM kv`)
	if err != nil {
		return err
	}
	var kvs []kvRow
	for krows.Next() {
		var k kvRow
		if err := krows.Scan(&k.key, &k.value); err != nil {
			krows.Close()
			return err
		}
		kvs = append(kvs, k)
	}
	krows.Close()
	var nKV int
	for _, k := range kvs {
		nk := k.key
		if r, ok := kvKeys[k.key]; ok {
			nk = r
		}
		nv, changed, err := transformJSON([]byte(k.value))
		if err != nil {
			nv, changed = []byte(k.value), false
		}
		if nk == k.key && !changed {
			continue
		}
		if nk != k.key {
			var exists int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM kv WHERE key=?`, nk).Scan(&exists); err != nil {
				return err
			}
			if exists > 0 { // the new name is already there: keep it and drop the stale one
				if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE key=?`, k.key); err != nil {
					return err
				}
				nKV++
				continue
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE kv SET key=?, value=?, updated_at=? WHERE key=?`, nk, string(nv), now, k.key); err != nil {
			return fmt.Errorf("rename kv %s: %w", k.key, err)
		}
		nKV++
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.stepf("renamed the domain vocabulary in the state database: %d documents (%d with a new kind), %d settings values", nDocs, nKinds, nKV)
	return nil
}
