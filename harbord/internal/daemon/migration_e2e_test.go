package daemon_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/migrate"
)

// The old vocabulary, written out here on purpose and separately from internal/migrate's tables: the test downgrades
// real state with these, migrates it, and requires the result to equal what the daemon wrote in the first place.
var (
	oldKinds = map[string]string{"stores": "stock", "stow_plan": "plan", "logbook": "history", "dock": "volume",
		"custom_cargo": "custom_item", "seaworthy": "readiness"}
	oldKeys = map[string]string{"store_id": "stock_id", "store_ids": "stock_ids", "supply_id": "item_id", "dock_id": "volume_id",
		"from_dock_id": "from_volume_id", "stow_plan_id": "plan_id", "loadout_id": "kit_id", "loadout": "kit",
		"loadout_count": "kit_count", "last_resupplied_at": "last_restocked_at", "stores_used_bytes": "restock_used_bytes",
		"manifest": "catalog", "manifest_url": "catalog_url", "manifest_version": "catalog_version", "stores": "stock",
		"stowed": "stocked", "docks": "volumes"}
	oldValues = map[string]map[string]string{
		"state":    {"stowing": "stocking"},
		"kind":     {"stow": "stock", "resupply": "restock", "move_dock": "move_volume"},
		"trigger":  {"stow_plan": "plan"},
		"phase":    {"stow_plan": "preflight"},
		"source":   {"manifest": "catalog"},
		"added_by": {"loadout": "kit"},
	}
	oldCodePrefixes = [][2]string{{"dock_", "volume_"}, {"resupply_", "restock_"}, {"seaworthy_", "readiness_"},
		{"manifest_", "catalog_"}, {"stow_plan_", "plan_"}}
)

func downgrade(v any, key string) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			if o, ok := oldKeys[k]; ok {
				k = o
			}
			out[k] = downgrade(val, k)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = downgrade(val, key)
		}
		return out
	case string:
		if strings.HasPrefix(x, "/") { // an absolute path: the dock folder was called Restock
			x = strings.ReplaceAll(x, "/SnugHarbor", "/Restock")
		}
		if m, ok := oldValues[key]; ok {
			if o, ok := m[x]; ok {
				return o
			}
		}
		if key == "code" {
			for _, p := range oldCodePrefixes {
				if strings.HasPrefix(x, p[0]) {
					return p[1] + strings.TrimPrefix(x, p[0])
				}
			}
		}
		if key == "type" && strings.HasPrefix(x, "urn:snug-harbor:problem:") {
			return "urn:restock:problem:" + downgrade(strings.TrimPrefix(x, "urn:snug-harbor:problem:"), "code").(string)
		}
		return x
	}
	return v
}

func downgradeJSON(t *testing.T, s string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%v in %s", err, s)
	}
	b, err := json.Marshal(downgrade(v, ""))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hashTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		rel, _ := filepath.Rel(root, p)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type row struct{ kind, id, data string }

func readDocs(t *testing.T, path string) (docs map[[2]string]any, kvs map[string]any) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	docs, kvs = map[[2]string]any{}, map[string]any{}
	rows, err := db.Query(`SELECT kind, id, data FROM docs`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k, id, d string
		if err := rows.Scan(&k, &id, &d); err != nil {
			t.Fatal(err)
		}
		var v any
		if err := json.Unmarshal([]byte(d), &v); err != nil {
			t.Fatalf("%s/%s: %v", k, id, err)
		}
		docs[[2]string{k, id}] = v
	}
	rows.Close()
	krows, err := db.Query(`SELECT key, value FROM kv`)
	if err != nil {
		t.Fatal(err)
	}
	for krows.Next() {
		var k, d string
		if err := krows.Scan(&k, &d); err != nil {
			t.Fatal(err)
		}
		var v any
		if err := json.Unmarshal([]byte(d), &v); err != nil {
			t.Fatalf("kv %s: %v", k, err)
		}
		kvs[k] = v
	}
	krows.Close()
	return
}

func devConfigDock(t *testing.T, state, manifestDir string, o *origin, dock string, offline bool) *config.Config {
	args := []string{"--dev", "--state-dir", state, "--dock", dock, "--local-manifest", manifestDir,
		"--bundled-manifest", filepath.Join(state, "no-bundle"),
		"--manifest-url", o.srv.URL + "/catalog/", "--probe-url", o.srv.URL + "/probe",
		"--gateway-port", fmt.Sprint(freePort(t)), "--gateway-fallback-port", fmt.Sprint(freePort(t)),
		"--kiwix-port", fmt.Sprint(freePort(t)), "--ollama-port", fmt.Sprint(freePort(t)),
		"--jellyfin-port", fmt.Sprint(freePort(t))}
	if offline {
		args = append(args, "--offline")
	}
	cfg, err := config.Parse(args)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func listOf(m map[string]any, key string) []any {
	l, _ := m[key].([]any)
	return l
}

// TestMigratedRestockInstallIsServedWithoutDownloading is the no-redownload, no-data-loss proof for the Restock to
// Snug Harbor migration: stow real content, turn the state back into what a Restock install wrote, migrate it, and
// require that the new daemon finds everything where it was, serves the same bytes, and queues nothing.
func TestMigratedRestockInstallIsServedWithoutDownloading(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end")
	}
	o := newOrigin(t)
	root, err := os.MkdirTemp("/tmp", "rsd-mig-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	state := filepath.Join(root, "state")
	mnt := filepath.Join(root, "mnt")
	dock := filepath.Join(mnt, "Disko", "SnugHarbor")
	manifestDir := filepath.Join(root, "manifest-src")
	writeManifest(t, manifestDir, o.srv.URL)
	for _, d := range []string{state, dock} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. A working install: stow the item with the real daemon.
	d := startDaemon(t, devConfigDock(t, state, manifestDir, o, dock, false))
	code, stowPlan := admin(t, d, http.MethodPost, "/stow_plans?wait=30", map[string]any{
		"changes": []any{map[string]any{"op": "add", "supply_id": "e2e-water"}}})
	if code != http.StatusCreated && code != http.StatusOK || stowPlan["status"] != "ready" {
		t.Fatalf("stow plan: %d %v", code, stowPlan)
	}
	code, applied := admin(t, d, http.MethodPost, "/stow_plans/"+stowPlan["id"].(string)+"/apply", map[string]any{})
	jobs := listOf(applied, "jobs")
	if code != http.StatusAccepted || len(jobs) != 1 {
		t.Fatalf("apply: %d %v", code, applied)
	}
	storeID := jobs[0].(map[string]any)["store_id"].(string)
	deadline := time.Now().Add(60 * time.Second)
	var before map[string]any
	for {
		_, before = admin(t, d, http.MethodGet, "/stores/"+storeID, nil)
		if before["state"] == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("entry never became ready: %v", before)
		}
		time.Sleep(100 * time.Millisecond)
	}
	_, jobsBefore := admin(t, d, http.MethodGet, "/jobs", nil)
	d.Stop()

	docsBefore, kvBefore := readDocs(t, filepath.Join(state, "harbor.db"))
	treeBefore := hashTree(t, dock)
	var content string
	for p := range treeBefore {
		if strings.HasSuffix(p, "water.txt") {
			content = filepath.Join(dock, p)
		}
	}
	if content == "" {
		t.Fatalf("no stowed content under %s: %v", dock, treeBefore)
	}
	contentInfo, err := os.Stat(content)
	if err != nil {
		t.Fatal(err)
	}
	invBefore, err := os.ReadFile(filepath.Join(dock, "stores.json"))
	if err != nil {
		t.Fatalf("no inventory file: %v", err)
	}

	// 2. Turn it into what a Restock install left behind: old database name and vocabulary, old dock folder, old
	// inventory file.
	oldState := filepath.Join(root, "old-state")
	if err := os.Rename(state, oldState); err != nil {
		t.Fatal(err)
	}
	oldDB := filepath.Join(oldState, "restockd.db")
	src, err := sql.Open("sqlite3", "file:"+filepath.Join(oldState, "harbor.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec(`VACUUM INTO ?`, oldDB); err != nil {
		t.Fatal(err)
	}
	src.Close()
	for _, f := range []string{"harbor.db", "harbor.db-wal", "harbor.db-shm"} {
		os.Remove(filepath.Join(oldState, f))
	}
	db, err := sql.Open("sqlite3", "file:"+oldDB)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT kind, id, data FROM docs`)
	if err != nil {
		t.Fatal(err)
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.kind, &r.id, &r.data); err != nil {
			t.Fatal(err)
		}
		all = append(all, r)
	}
	rows.Close()
	for _, r := range all {
		k := r.kind
		if o, ok := oldKinds[k]; ok {
			k = o
		}
		data := downgradeJSON(t, r.data)
		if _, err := db.Exec(`UPDATE docs SET kind=?, data=? WHERE kind=? AND id=?`, k, data, r.kind, r.id); err != nil {
			t.Fatal(err)
		}
	}
	krows, err := db.Query(`SELECT key, value FROM kv`)
	if err != nil {
		t.Fatal(err)
	}
	var kvs []row
	for krows.Next() {
		var r row
		if err := krows.Scan(&r.id, &r.data); err != nil {
			t.Fatal(err)
		}
		kvs = append(kvs, r)
	}
	krows.Close()
	for _, r := range kvs {
		key := r.id
		if key == "manifest_sync" {
			key = "catalog_sync"
		}
		data := downgradeJSON(t, r.data)
		if _, err := db.Exec(`UPDATE kv SET key=?, value=? WHERE key=?`, key, data, r.id); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	oldDock := filepath.Join(mnt, "Disko", "Restock")
	if err := os.Rename(dock, oldDock); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDock, "stockpile.json"), []byte(downgradeJSON(t, string(invBefore))), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(oldDock, "stores.json")); err != nil {
		t.Fatal(err)
	}

	// 3. Migrate. The old state is renamed to where the new daemon looks.
	rep, err := migrate.Run(context.Background(), migrate.Options{
		OldStateDir: oldState, NewStateDir: state, OldLogDir: filepath.Join(root, "old-log"), NewLogDir: filepath.Join(root, "log"),
		AdoptOldVolumes: true, VolumeRoots: []string{filepath.Join(mnt, "Disko")}, VolumesDir: mnt,
		OldInternalRoot: filepath.Join(root, "shared", "Restock"), NewInternalRoot: filepath.Join(root, "shared", "SnugHarbor"),
		SkipLaunchd: true, SkipChown: true,
	})
	if err != nil {
		t.Fatalf("migrate: %v\n%+v", err, rep)
	}
	if len(rep.VolumeRoots) != 1 {
		t.Fatalf("want one dock renamed, got %+v", rep.VolumeRoots)
	}

	// 4. Exactly what the daemon wrote before is back: every document and setting, and every byte of content.
	docsAfter, kvAfter := readDocs(t, filepath.Join(state, "harbor.db"))
	if !reflect.DeepEqual(docsBefore, docsAfter) {
		for k, v := range docsBefore {
			if !reflect.DeepEqual(v, docsAfter[k]) {
				a, _ := json.Marshal(v)
				b, _ := json.Marshal(docsAfter[k])
				t.Errorf("document %v differs after the round trip:\n before %s\n after  %s", k, a, b)
			}
		}
		for k := range docsAfter {
			if _, ok := docsBefore[k]; !ok {
				t.Errorf("document %v appeared", k)
			}
		}
	}
	if !reflect.DeepEqual(kvBefore, kvAfter) {
		t.Errorf("settings differ after the round trip:\n before %v\n after  %v", kvBefore, kvAfter)
	}
	treeAfter := hashTree(t, dock)
	for p, h := range treeBefore {
		if p == "stores.json" {
			continue
		}
		if treeAfter[p] != h {
			t.Errorf("%s changed or vanished (before %s after %s)", p, h, treeAfter[p])
		}
	}
	var invWant, invGot any
	json.Unmarshal(invBefore, &invWant)
	b, err := os.ReadFile(filepath.Join(dock, "stores.json"))
	if err != nil {
		t.Fatalf("no stores.json after the migration: %v", err)
	}
	json.Unmarshal(b, &invGot)
	if !reflect.DeepEqual(invWant, invGot) {
		t.Errorf("inventory differs after the round trip:\n before %s\n after  %s", invBefore, b)
	}
	if after, err := os.Stat(content); err != nil || !os.SameFile(contentInfo, after) {
		t.Errorf("the content file is not the same file (copied?): %v", err)
	}

	// 5. The new daemon, offline with the origin gone, finds the entry ready and serves it. Nothing is queued.
	hitsBefore := o.hits.Load()
	d2 := startDaemon(t, devConfigDock(t, state, manifestDir, o, dock, true))
	defer d2.Stop()
	deadline = time.Now().Add(30 * time.Second)
	var entry map[string]any
	for {
		_, entry = admin(t, d2, http.MethodGet, "/stores/"+storeID, nil)
		code, _, _ := get(t, d2.GatewayURL()+"/files/"+storeID+"/water.txt")
		if entry["state"] == "ready" && code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("entry %v (file %d): not ready and served after the migration", entry["state"], code)
		}
		time.Sleep(100 * time.Millisecond)
	}
	checkServed(t, d2.GatewayURL(), storeID)
	for _, f := range []string{"supply_id", "dock_id", "version", "bytes", "variant", "category"} {
		if !reflect.DeepEqual(before[f], entry[f]) {
			t.Errorf("entry %s = %v after the migration, was %v", f, entry[f], before[f])
		}
	}
	_, jobsAfter := admin(t, d2, http.MethodGet, "/jobs", nil)
	if len(listOf(jobsAfter, "jobs")) != len(listOf(jobsBefore, "jobs")) {
		t.Errorf("jobs after the migration = %d, before = %d: something was queued", len(listOf(jobsAfter, "jobs")), len(listOf(jobsBefore, "jobs")))
	}
	for _, j := range listOf(jobsAfter, "jobs") {
		if s := j.(map[string]any)["state"]; s != "succeeded" {
			t.Errorf("job %v is %v, want only the finished one", j.(map[string]any)["id"], s)
		}
	}
	if _, lb := admin(t, d2, http.MethodGet, "/stores/"+storeID+"/logbook", nil); len(listOf(lb, "logbook")) == 0 {
		t.Errorf("the logbook lost its history: %v", lb)
	}
	if n := o.hits.Load() - hitsBefore; n != 0 {
		t.Errorf("the migrated daemon made %d requests to the origin: %v", n, o.requests())
	}
	if ext := d2.Guard().External(); len(ext) != 0 {
		t.Errorf("the migrated daemon reached the internet: %v", ext)
	}
}
