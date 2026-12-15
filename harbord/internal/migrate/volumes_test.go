package migrate

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type env struct {
	root, oldState, newState, volumes, shared string
}

func newEnv(t *testing.T) env {
	t.Helper()
	root := t.TempDir()
	e := env{root: root, oldState: filepath.Join(root, "oldstate"), newState: filepath.Join(root, "newstate"),
		volumes: filepath.Join(root, "volumes"), shared: filepath.Join(root, "shared")}
	for _, d := range []string{e.oldState, e.volumes, e.shared} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(e.oldState, "restockd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range []string{
		`CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE TABLE docs (kind TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY(kind,id))`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e env) opts() Options {
	return Options{OldStateDir: e.oldState, NewStateDir: e.newState, OldLogDir: filepath.Join(e.root, "oldlog"),
		NewLogDir: filepath.Join(e.root, "newlog"), AdoptOldVolumes: true, SkipLaunchd: true, SkipChown: true,
		VolumesDir: e.volumes, OldInternalRoot: filepath.Join(e.shared, "Restock"), NewInternalRoot: filepath.Join(e.shared, "SnugHarbor")}
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestVolumeRootsDiscoveredAndCountsPreserved(t *testing.T) {
	e := newEnv(t)
	disko := filepath.Join(e.volumes, "Disko")
	write(t, filepath.Join(disko, "Restock", "Media", "Movies", "a.mkv"), "12345")
	write(t, filepath.Join(disko, "Restock", "Media", "Movies", "b.mkv"), "678")
	write(t, filepath.Join(disko, "Restock", "stockpile.json"), `{"entries":{}}`)
	write(t, filepath.Join(e.shared, "Restock", "Media", "Photos", "p.jpg"), "xx")
	// A volume with no Restock/ folder, and a file that isn't a root, are left alone.
	write(t, filepath.Join(e.volumes, "Other", "note.txt"), "n")

	in, err := os.Stat(filepath.Join(disko, "Restock"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Run(context.Background(), e.opts())
	if err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	if len(r.VolumeRoots) != 2 {
		t.Fatalf("want 2 roots migrated, got %+v", r.VolumeRoots)
	}
	for _, vr := range r.VolumeRoots {
		if strings.HasSuffix(vr.New, "Disko/SnugHarbor") && (vr.Files != 3 || vr.Bytes != 5+3+14) {
			t.Errorf("Disko counts = %d files, %d bytes", vr.Files, vr.Bytes)
		}
	}
	out, err := os.Stat(filepath.Join(disko, "SnugHarbor"))
	if err != nil || !os.SameFile(in, out) {
		t.Fatalf("not the same directory after rename: %v", err)
	}
	if _, err := os.Stat(filepath.Join(disko, "Restock")); !os.IsNotExist(err) {
		t.Error("old root still present")
	}
	if _, err := os.Stat(filepath.Join(disko, "SnugHarbor", "stockpile.json.pre-snugharbor")); err != nil {
		t.Errorf("manifest backup missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.shared, "SnugHarbor", "Media", "Photos", "p.jpg")); err != nil {
		t.Errorf("internal photo missing: %v", err)
	}
}

func TestBothRootsExistRefuses(t *testing.T) {
	e := newEnv(t)
	d := filepath.Join(e.volumes, "Disko")
	write(t, filepath.Join(d, "Restock", "a"), "a")
	write(t, filepath.Join(d, "SnugHarbor", "b"), "b")
	if _, err := Run(context.Background(), e.opts()); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("want a both-exist error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(d, "Restock", "a")); err != nil {
		t.Error("old root must be untouched")
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	e := newEnv(t)
	d := filepath.Join(e.volumes, "Disko")
	write(t, filepath.Join(d, "Restock", "a"), "a")
	o := e.opts()
	o.DryRun = true
	if _, err := migrateVolumeRootsOnly(o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "Restock", "a")); err != nil {
		t.Error("dry run moved the root")
	}
	if _, err := os.Stat(filepath.Join(d, "SnugHarbor")); !os.IsNotExist(err) {
		t.Error("dry run created the new root")
	}
}

func migrateVolumeRootsOnly(o Options) (*Report, error) {
	o.defaults()
	r := &Report{}
	return r, migrateVolumeRoots(o, r)
}

func TestJellyfinPathsRewritten(t *testing.T) {
	e := newEnv(t)
	d := filepath.Join(e.volumes, "Disko")
	write(t, filepath.Join(d, "Restock", "Media", "Movies", "a.mkv"), "x")
	jf := filepath.Join(e.oldState, "jellyfin")
	write(t, filepath.Join(jf, "data", "root", "default", "Movies", "options.xml"),
		"<Path>"+d+"/Restock/Media/Movies</Path>")
	write(t, filepath.Join(jf, "config", "system.xml"), "<ServerName>keep</ServerName>")
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(jf, "data", "jellyfin.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`CREATE TABLE BaseItems (Id BLOB PRIMARY KEY, Path TEXT, Name TEXT, RunTimeTicks INTEGER)`,
		`INSERT INTO BaseItems VALUES (x'01', '` + d + `/Restock/Media/Movies/a.mkv', 'A', 5)`,
		`INSERT INTO BaseItems VALUES (x'02', '/elsewhere/b.mkv', 'B', 6)`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	r, err := Run(context.Background(), e.opts())
	if err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	xml, _ := os.ReadFile(filepath.Join(e.newState, "jellyfin", "data", "root", "default", "Movies", "options.xml"))
	if !strings.Contains(string(xml), d+"/SnugHarbor/Media/Movies") {
		t.Errorf("options.xml not rewritten: %s", xml)
	}
	sys, _ := os.ReadFile(filepath.Join(e.newState, "jellyfin", "config", "system.xml"))
	if string(sys) != "<ServerName>keep</ServerName>" {
		t.Errorf("unrelated config changed: %s", sys)
	}
	db2, err := sql.Open("sqlite3", "file:"+filepath.Join(e.newState, "jellyfin", "data", "jellyfin.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var p, other string
	var id []byte
	if err := db2.QueryRow(`SELECT Id, Path FROM BaseItems WHERE Name='A'`).Scan(&id, &p); err != nil {
		t.Fatal(err)
	}
	if p != d+"/SnugHarbor/Media/Movies/a.mkv" || len(id) != 1 || id[0] != 1 {
		t.Errorf("item path/id = %q %v", p, id)
	}
	db2.QueryRow(`SELECT Path FROM BaseItems WHERE Name='B'`).Scan(&other)
	if other != "/elsewhere/b.mkv" {
		t.Errorf("unrelated row changed: %s", other)
	}
	// The pre-migration Jellyfin config and database are in the backup, untouched.
	matches, _ := filepath.Glob(e.newState + ".pre-migration-*")
	if len(matches) != 1 {
		t.Fatalf("want one backup dir, got %v", matches)
	}
	old, _ := os.ReadFile(filepath.Join(matches[0], "jellyfin", "data", "root", "default", "Movies", "options.xml"))
	if !strings.Contains(string(old), "/Restock/") {
		t.Errorf("backup missing or rewritten: %q", old)
	}
	if _, err := os.Stat(filepath.Join(matches[0], "jellyfin", "data", "jellyfin.db")); err != nil {
		t.Errorf("database not backed up: %v", err)
	}
}

func TestRewriteLeavesLongerIdentifiersAlone(t *testing.T) {
	repls := pathReplacements(Options{OldStateDir: "/old", NewStateDir: "/new", OldInternalRoot: "/u/Restock", NewInternalRoot: "/u/SnugHarbor"})
	in := `{"last_root":"/Volumes/Disko/Restock","last_restocked_at":"x","next_restock_at":"y","owner":"_restock","user":"/Users/_restock","chown":"_restock:_restock","bonjour_name":"restock"}`
	got, changed := applyRepls(in, repls)
	if !changed {
		t.Fatal("nothing rewritten")
	}
	for _, want := range []string{`"last_root":"/Volumes/Disko/SnugHarbor"`, `"last_restocked_at"`, `"next_restock_at"`, `"owner":"_harbor"`, `"/Users/_harbor"`, `"_harbor:_harbor"`, `"bonjour_name":"harbor"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "_harbored") || strings.Contains(got, "_harbor_") {
		t.Errorf("corrupted a longer identifier: %s", got)
	}
}
