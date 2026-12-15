package migrate

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestRunMigratesStateDBAndVolumeRoot(t *testing.T) {
	root := t.TempDir()
	oldState := filepath.Join(root, "oldstate")
	newState := filepath.Join(root, "newstate")
	oldLog := filepath.Join(root, "oldlog")
	newLog := filepath.Join(root, "newlog")
	mount := filepath.Join(root, "mnt")
	oldVol := filepath.Join(mount, "Restock")
	newVol := filepath.Join(mount, "SnugHarbor")
	if err := os.MkdirAll(oldState, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(oldLog, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(oldVol, "Media", "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldVol, "Media", "Movies", "movie.mkv"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldLog, "restockd.log"), []byte("log"), 0o644); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(oldState, "restockd.db")
	db, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);`,
		`CREATE TABLE docs (kind TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY(kind,id));`,
		`INSERT INTO kv(key,value,updated_at) VALUES('settings','{"state_dir":"/Library/Application Support/Restock","portal":"http://restock.local"}','now');`,
		`INSERT INTO docs(kind,id,data,created_at,updated_at) VALUES('stock','stk_1','{"id":"stk_1","root":"/Volumes/Disko/Restock/Media/Movies","owner":"_restock"}','now','now');`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	report, err := Run(context.Background(), Options{
		OldStateDir: oldState, NewStateDir: newState, OldLogDir: oldLog, NewLogDir: newLog,
		OldDBName: "restockd.db", NewDBName: "harbor.db",
		AdoptOldVolumes: true, VolumeRoots: []string{mount}, SkipLaunchd: true, SkipChown: true,
		VolumesDir: filepath.Join(root, "volumes"), OldInternalRoot: filepath.Join(root, "shared", "Restock"), NewInternalRoot: filepath.Join(root, "shared", "SnugHarbor"),
	})
	if err != nil {
		t.Fatalf("run: %v\nreport: %+v", err, report)
	}

	if _, err := os.Stat(filepath.Join(newState, "harbor.db")); err != nil {
		t.Fatalf("new db missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(newLog, "restockd.log")); err != nil {
		t.Fatalf("log missing: %v", err)
	}
	if _, err := os.Stat(oldVol); !os.IsNotExist(err) {
		t.Fatalf("old volume root should be renamed, stat err=%v", err)
	}
	b, err := os.ReadFile(filepath.Join(newVol, "Media", "Movies", "movie.mkv"))
	if err != nil || string(b) != "hello" {
		t.Fatalf("media missing or changed: %v %q", err, string(b))
	}

	db2, err := sql.Open("sqlite3", "file:"+filepath.Join(newState, "harbor.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var v string
	if err := db2.QueryRow(`SELECT value FROM kv WHERE key='settings'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if want := "SnugHarbor"; !contains(v, want) {
		t.Fatalf("kv not rewritten: %s", v)
	}
	if contains(v, "/Library/Application Support/Restock") {
		t.Fatalf("old path still present: %s", v)
	}
	var doc string
	if err := db2.QueryRow(`SELECT data FROM docs WHERE kind='stores' AND id='stk_1'`).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	if !contains(doc, "/Volumes/Disko/SnugHarbor/Media/Movies") || !contains(doc, "_harbor") {
		t.Fatalf("doc not rewritten: %s", doc)
	}
}

func contains(s, sub string) bool { return len(s) >= len(sub) && (index(s, sub) >= 0) }
func index(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
