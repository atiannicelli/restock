package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

func seedOldDomain(t *testing.T, e env) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(e.oldState, "restockd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range []string{
		`CREATE TABLE logs (seq INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT NOT NULL, id TEXT NOT NULL, at TEXT NOT NULL, level TEXT NOT NULL, message TEXT NOT NULL)`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	doc := func(kind, id, data string) {
		if _, err := db.Exec(`INSERT INTO docs(kind,id,data,created_at,updated_at) VALUES(?,?,?,'t','t')`, kind, id, data); err != nil {
			t.Fatal(err)
		}
	}
	kv := func(k, v string) {
		if _, err := db.Exec(`INSERT INTO kv(key,value,updated_at) VALUES(?,?,'t')`, k, v); err != nil {
			t.Fatal(err)
		}
	}
	doc("stock", "stk_1", `{"id":"stk_1","item_id":"wiki","volume_id":"vol-1","state":"stocking","last_restocked_at":"2026-01-01T00:00:00Z",`+
		`"schedule":{"kind":"interval","source":"catalog"},"_internal":{"catalog_version":"v1","plan_id":"pln_1","meta":{"revision":"r1"}}}`)
	doc("job", "job_1", `{"id":"job_1","stock_id":"stk_1","item_id":"wiki","kind":"restock","trigger":"plan","phase":"preflight",`+
		`"phases":[{"phase":"preflight","state":"done"},{"phase":"download","state":"running"}],"result_message":"Restocked 3 files for the stock list",`+
		`"error":{"code":"volume_offline","type":"urn:restock:problem:volume_offline","title":"Volume offline"}}`)
	doc("job", "job_2", `{"id":"job_2","kind":"stock","trigger":"manual","state":"stocking"}`)
	doc("plan", "pln_1", `{"id":"pln_1","volumes":[{"volume_id":"vol-1"}],"changes":[{"added_by":"kit","item_id":"wiki","change":{"op":"add","kit_id":"k1"}}],`+
		`"suggestions":[{"kind":"move_volume"}]}`)
	doc("history", "stk_1/job_1", `{"stock_id":"stk_1","kind":"restock"}`)
	doc("volume", "vol-1", `{"id":"vol-1","name":"Disko"}`)
	doc("custom_item", "custom-x", `{"id":"custom-x"}`)
	doc("readiness", "rdy_1", `{"id":"rdy_1","level":"full"}`)
	doc("alert", "alr_1", `{"id":"alr_1","code":"restock_failed","subject":{"stock_id":"stk_1","item_id":"wiki"}}`)
	doc("alert", "alr_2", `{"id":"alr_2","code":"volume_low_space","subject":{"volume_id":"vol-1"}}`)
	doc("ask_session", "ses_1", `{"id":"ses_1","title":"What is the plan?","history":"kept"}`)
	kv("settings", `{"catalog":{"url":"https://x/","auto_sync":true},"storage":{"reserve_percent":10}}`)
	kv("catalog_sync", `{"last_at":"t"}`)
	kv("immich", `{"pending":{"stock_id":"stk_1","from":"1","to":"2"},"backup":{"volume":"pg.img","dump":"d"}}`)
}

func jsonOf(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%v in %s", err, s)
	}
	return v
}

func TestDomainVocabularyIsRenamedInTheDatabase(t *testing.T) {
	e := newEnv(t)
	seedOldDomain(t, e)
	for i := 0; i < 2; i++ { // the second run must change nothing
		o := e.opts()
		if i == 1 {
			o.OldStateDir, o.NewStateDir = e.newState, e.newState
			// the first run left a marker, so a second Run is a no-op; run the step directly to prove idempotence
			db, err := sql.Open("sqlite3", "file:"+filepath.Join(e.newState, "harbor.db"))
			if err != nil {
				t.Fatal(err)
			}
			r := &Report{}
			if err := migrateDomain(context.Background(), db, r); err != nil {
				t.Fatal(err)
			}
			db.Close()
			if !strings.Contains(r.Steps[0], "0 documents (0 with a new kind), 0 settings") {
				t.Errorf("second pass changed something: %v", r.Steps)
			}
			continue
		}
		if r, err := Run(context.Background(), o); err != nil {
			t.Fatalf("%v\n%+v", err, r)
		}
	}
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(e.newState, "harbor.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	get := func(kind, id string) any {
		var d string
		if err := db.QueryRow(`SELECT data FROM docs WHERE kind=? AND id=?`, kind, id).Scan(&d); err != nil {
			t.Fatalf("%s/%s: %v", kind, id, err)
		}
		return jsonOf(t, d)
	}
	eq := func(name string, got any, want string) {
		t.Helper()
		if !reflect.DeepEqual(got, jsonOf(t, want)) {
			g, _ := json.Marshal(got)
			t.Errorf("%s:\n got  %s\n want %s", name, g, want)
		}
	}
	eq("store entry", get("stores", "stk_1"), `{"id":"stk_1","supply_id":"wiki","dock_id":"vol-1","state":"stowing","last_resupplied_at":"2026-01-01T00:00:00Z",`+
		`"schedule":{"kind":"interval","source":"manifest"},"_internal":{"manifest_version":"v1","stow_plan_id":"pln_1","meta":{"revision":"r1"}}}`)
	eq("job", get("job", "job_1"), `{"id":"job_1","store_id":"stk_1","supply_id":"wiki","kind":"resupply","trigger":"stow_plan","phase":"stow_plan",`+
		`"phases":[{"phase":"stow_plan","state":"done"},{"phase":"download","state":"running"}],"result_message":"Restocked 3 files for the stock list",`+
		`"error":{"code":"dock_offline","type":"urn:snug-harbor:problem:dock_offline","title":"Volume offline"}}`)
	eq("stow job", get("job", "job_2"), `{"id":"job_2","kind":"stow","trigger":"manual","state":"stowing"}`)
	eq("stow plan", get("stow_plan", "pln_1"), `{"id":"pln_1","docks":[{"dock_id":"vol-1"}],"changes":[{"added_by":"loadout","supply_id":"wiki","change":{"op":"add","loadout_id":"k1"}}],`+
		`"suggestions":[{"kind":"move_dock"}]}`)
	eq("logbook", get("logbook", "stk_1/job_1"), `{"store_id":"stk_1","kind":"resupply"}`)
	eq("dock", get("dock", "vol-1"), `{"id":"vol-1","name":"Disko"}`)
	eq("custom cargo", get("custom_cargo", "custom-x"), `{"id":"custom-x"}`)
	eq("seaworthy", get("seaworthy", "rdy_1"), `{"id":"rdy_1","level":"full"}`)
	eq("alert", get("alert", "alr_1"), `{"id":"alr_1","code":"resupply_failed","subject":{"store_id":"stk_1","supply_id":"wiki"}}`)
	eq("alert 2", get("alert", "alr_2"), `{"id":"alr_2","code":"dock_low_space","subject":{"dock_id":"vol-1"}}`)
	// Ask is untouched, including a field that happens to be called history and a title that says plan.
	eq("ask", get("ask_session", "ses_1"), `{"id":"ses_1","title":"What is the plan?","history":"kept"}`)

	val := func(key string) any {
		var v string
		if err := db.QueryRow(`SELECT value FROM kv WHERE key=?`, key).Scan(&v); err != nil {
			t.Fatalf("kv %s: %v", key, err)
		}
		return jsonOf(t, v)
	}
	eq("settings", val("settings"), `{"manifest":{"url":"https://x/","auto_sync":true},"storage":{"reserve_percent":10}}`)
	eq("manifest sync", val("manifest_sync"), `{"last_at":"t"}`)
	// Immich's backup record keeps "volume": it is the Postgres volume, not a dock.
	eq("immich", val("immich"), `{"pending":{"store_id":"stk_1","from":"1","to":"2"},"backup":{"volume":"pg.img","dump":"d"}}`)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM kv WHERE key='catalog_sync'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("old kv key remains: %d %v", n, err)
	}
	for _, old := range []string{"stock", "plan", "history", "volume", "custom_item", "readiness"} {
		if err := db.QueryRow(`SELECT count(*) FROM docs WHERE kind=?`, old).Scan(&n); err != nil || n != 0 {
			t.Errorf("kind %s remains: %d %v", old, n, err)
		}
	}
}

func TestInventoryFileIsRenamedAndRekeyed(t *testing.T) {
	e := newEnv(t)
	d := filepath.Join(e.volumes, "Disko")
	old := `{"schema_version":1,"volume_id":"vol-1","entries":{"stk_1":{"stock_id":"stk_1","item_id":"wiki","path":"library/stk_1/2026-01","files":[{"name":"a.zim","bytes":5}]}}}`
	write(t, filepath.Join(d, "Restock", "stockpile.json"), old)
	write(t, filepath.Join(d, "Restock", "library", "stk_1", "2026-01", "a.zim"), "12345")
	if r, err := Run(context.Background(), e.opts()); err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	root := filepath.Join(d, "SnugHarbor")
	b, err := os.ReadFile(filepath.Join(root, "stores.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got any
	json.Unmarshal(b, &got)
	want := jsonOf(t, `{"schema_version":1,"dock_id":"vol-1","entries":{"stk_1":{"store_id":"stk_1","supply_id":"wiki","path":"library/stk_1/2026-01","files":[{"name":"a.zim","bytes":5}]}}}`)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stores.json = %s", b)
	}
	if exists(filepath.Join(root, "stockpile.json")) {
		t.Error("stockpile.json should be gone")
	}
	if kept, _ := os.ReadFile(filepath.Join(root, "stockpile.json.pre-snugharbor")); string(kept) != old {
		t.Errorf("backup = %s", kept)
	}
	if b, err := os.ReadFile(filepath.Join(root, "library", "stk_1", "2026-01", "a.zim")); err != nil || string(b) != "12345" {
		t.Errorf("content moved or changed: %v %q", err, b)
	}
}

// The migrated database must decode into the types the daemon now uses, not just look right.
func TestMigratedDatabaseDecodesIntoTheNewTypes(t *testing.T) {
	e := newEnv(t)
	seedOldDomain(t, e)
	if r, err := Run(context.Background(), e.opts()); err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	db, err := store.Open(filepath.Join(e.newState, "harbor.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	entries, err := store.List[model.StoreEntry](ctx, db, store.KindStore, store.Query{})
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries %v %v", entries, err)
	}
	en := entries[0]
	if en.SupplyID != "wiki" || en.DockID != "vol-1" || en.State != model.StoreStowing || en.LastResuppliedAt == nil ||
		en.Internal.ManifestVersion != "v1" || en.Schedule.Source != "manifest" {
		t.Errorf("entry decoded wrong: %+v", en)
	}
	alerts, err := store.List[model.Alert](ctx, db, store.KindAlert, store.Query{})
	if err != nil || len(alerts) != 2 {
		t.Fatalf("alerts %v %v", alerts, err)
	}
	codes := map[string]bool{}
	for _, a := range alerts {
		codes[a.Code] = true
	}
	if !codes["resupply_failed"] || !codes["dock_low_space"] {
		t.Errorf("alert codes %v", codes)
	}
	var s model.Settings
	if ok, err := db.GetKV(ctx, "settings", &s); err != nil || !ok || s.Manifest.URL != "https://x/" || !s.Manifest.AutoSync {
		t.Errorf("settings %+v %v %v", s, ok, err)
	}
}

func TestSavedCatalogURLMovesToTheNewPagesAddress(t *testing.T) {
	e := newEnv(t)
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(e.oldState, "restockd.db"))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"settings":  `{"catalog":{"url":"https://atiannicelli.github.io/restock/catalog/v1/","auto_sync":true}}`,
		"settings2": `{"catalog":{"url":"https://example.org/my/catalog/v1/","auto_sync":true}}`, // a custom one stays
	} {
		if _, err := db.Exec(`INSERT INTO kv(key,value,updated_at) VALUES(?, ?, 't')`, k, v); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if r, err := Run(context.Background(), e.opts()); err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	db2, err := sql.Open("sqlite3", "file:"+filepath.Join(e.newState, "harbor.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var got []string
	rows, _ := db2.Query(`SELECT value FROM kv ORDER BY key`)
	for rows.Next() {
		var v string
		rows.Scan(&v)
		got = append(got, v)
	}
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, `"url":"https://atiannicelli.github.io/snug-harbor/catalog/v1/"`) || strings.Contains(joined, "github.io/restock/") {
		t.Errorf("the default URL was not moved: %s", joined)
	}
	if !strings.Contains(joined, `"url":"https://example.org/my/catalog/v1/"`) {
		t.Errorf("a custom URL must not change: %s", joined)
	}
}
