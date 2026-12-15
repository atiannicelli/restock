package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestStateDirIsRenamedNotCopied(t *testing.T) {
	e := newEnv(t)
	write(t, filepath.Join(e.oldState, "immich", "big.bin"), "data")
	write(t, filepath.Join(e.oldState, "settings.json"), "{}")
	before, _ := os.Stat(e.oldState)
	r, err := Run(context.Background(), e.opts())
	if err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	after, err := os.Stat(e.newState)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("state dir was copied, not renamed: %v", err)
	}
	if _, err := os.Stat(e.oldState); !os.IsNotExist(err) {
		t.Error("old state dir still there")
	}
	if _, err := os.Stat(filepath.Join(e.newState, "harbor.db")); err != nil {
		t.Errorf("harbor.db: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.newState, "restockd.db")); !os.IsNotExist(err) {
		t.Error("restockd.db still there")
	}
	// The backup holds the top-level files, not the big trees.
	b, _ := filepath.Glob(e.newState + ".pre-migration-*")
	if len(b) != 1 {
		t.Fatalf("backups: %v", b)
	}
	if _, err := os.Stat(filepath.Join(b[0], "restockd.db")); err != nil {
		t.Errorf("db not in backup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b[0], "immich")); !os.IsNotExist(err) {
		t.Error("backup copied the Immich tree")
	}
}

func TestRerunAfterSuccessIsANoOp(t *testing.T) {
	e := newEnv(t)
	if _, err := Run(context.Background(), e.opts()); err != nil {
		t.Fatal(err)
	}
	r, err := Run(context.Background(), e.opts())
	if err != nil || len(r.Steps) != 1 || !strings.Contains(r.Steps[0], "already migrated") {
		t.Fatalf("rerun: %v %+v", err, r)
	}
}

func TestResumeAfterInterruptedMigration(t *testing.T) {
	e := newEnv(t)
	d := filepath.Join(e.volumes, "Disko")
	write(t, filepath.Join(d, "Restock", "a"), "a")
	// The state dir was moved but nothing else happened: no marker, old db name.
	if err := os.Rename(e.oldState, e.newState); err != nil {
		t.Fatal(err)
	}
	r, err := Run(context.Background(), e.opts())
	if err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	if _, err := os.Stat(filepath.Join(d, "SnugHarbor", "a")); err != nil {
		t.Errorf("volume root not migrated on resume: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.newState, "harbor.db")); err != nil {
		t.Errorf("db not renamed on resume: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.newState, MarkerName)); err != nil {
		t.Errorf("no marker: %v", err)
	}
}

func TestBothStateDirsRefuse(t *testing.T) {
	e := newEnv(t)
	write(t, filepath.Join(e.newState, "something"), "x")
	if _, err := Run(context.Background(), e.opts()); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("want both-exist error, got %v", err)
	}
}

func TestFullDryRunChangesNothing(t *testing.T) {
	e := newEnv(t)
	d := filepath.Join(e.volumes, "Disko")
	write(t, filepath.Join(d, "Restock", "a"), "a")
	write(t, filepath.Join(e.oldState, "jellyfin", "config", "x.xml"), d+"/Restock")
	o := e.opts()
	o.DryRun = true
	r, err := Run(context.Background(), o)
	if err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	if !exists(e.oldState) || exists(e.newState) || !exists(filepath.Join(d, "Restock", "a")) || exists(filepath.Join(d, "SnugHarbor")) {
		t.Error("dry run changed the disk")
	}
	if m, _ := filepath.Glob(e.newState + ".pre-migration-*"); len(m) != 0 {
		t.Error("dry run wrote a backup")
	}
	if len(r.Steps) < 5 {
		t.Errorf("dry run reported little: %v", r.Steps)
	}
}

type fakeDscl struct {
	users, groups map[string]int
	calls         []string
}

func (f *fakeDscl) exec(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if name != "/usr/bin/dscl" {
		return "", nil
	}
	a := args[1:] // drop "."
	switch a[0] {
	case "-read":
		table, key := f.users, "UniqueID"
		if strings.HasPrefix(a[1], "/Groups/") {
			table, key = f.groups, "PrimaryGroupID"
		}
		n, ok := table[filepath.Base(a[1])]
		if !ok {
			return "", os.ErrNotExist
		}
		return key + ": " + itoa(n) + "\n", nil
	case "-list":
		table := f.users
		if a[1] == "/Groups" {
			table = f.groups
		}
		var b strings.Builder
		for k, v := range table {
			b.WriteString(k + "    " + itoa(v) + "\n")
		}
		return b.String(), nil
	case "-create":
		if len(a) >= 4 && a[2] == "UniqueID" {
			f.users[filepath.Base(a[1])] = atoi(a[3])
		}
		if len(a) >= 4 && a[2] == "PrimaryGroupID" && strings.HasPrefix(a[1], "/Groups/") {
			f.groups[filepath.Base(a[1])] = atoi(a[3])
		}
	}
	return "", nil
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestHarborIdentityTakesRestockNumbers(t *testing.T) {
	f := &fakeDscl{users: map[string]int{"_restock": 417, "root": 0}, groups: map[string]int{"_restock": 418}}
	o := Options{Exec: f.exec}
	r := &Report{}
	if err := ensureHarborIdentity(context.Background(), r, o); err != nil {
		t.Fatal(err)
	}
	if f.users["_harbor"] != 417 || f.groups["_harbor"] != 418 {
		t.Errorf("_harbor = uid %d gid %d, want 417/418", f.users["_harbor"], f.groups["_harbor"])
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "_restock") {
		t.Errorf("want a warning about removing _restock: %v", r.Warnings)
	}
	// Second call changes nothing.
	n := len(f.calls)
	if err := ensureHarborIdentity(context.Background(), &Report{}, o); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls[n:] {
		if strings.Contains(c, "-create") {
			t.Errorf("second call created something: %s", c)
		}
	}
}

func TestHarborIdentityPicksFreeIDWithoutRestock(t *testing.T) {
	f := &fakeDscl{users: map[string]int{"a": 400, "b": 401}, groups: map[string]int{"g": 400}}
	if err := ensureHarborIdentity(context.Background(), &Report{}, Options{Exec: f.exec}); err != nil {
		t.Fatal(err)
	}
	if f.users["_harbor"] != 402 || f.groups["_harbor"] != 401 {
		t.Errorf("uid %d gid %d", f.users["_harbor"], f.groups["_harbor"])
	}
}

func TestCompatSymlinkKeepsTheOldPathWorkingAndRerunIsStillANoOp(t *testing.T) {
	e := newEnv(t)
	write(t, filepath.Join(e.oldState, "container", "volumes", "pg", "volume.img"), "db")
	o := e.opts()
	o.CompatSymlink = true
	if r, err := Run(context.Background(), o); err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	fi, err := os.Lstat(e.oldState)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("old path is not a symlink: %v %v", fi, err)
	}
	// A path stored before the migration still resolves, to the same file.
	if b, err := os.ReadFile(filepath.Join(e.oldState, "container", "volumes", "pg", "volume.img")); err != nil || string(b) != "db" {
		t.Errorf("old path does not resolve: %v %q", err, b)
	}
	r, err := Run(context.Background(), o)
	if err != nil || len(r.Steps) != 1 || !strings.Contains(r.Steps[0], "already migrated") {
		t.Fatalf("rerun with the symlink in place: %v %+v", err, r)
	}
}

// A run that stopped before it wrote its marker leaves the new folders in place and a symlink at the old state path.
// Running again must pick up where it stopped, not refuse because both paths "exist".
func TestResumeWhenOnlyOurSymlinkIsLeftAtTheOldPath(t *testing.T) {
	e := newEnv(t)
	d := filepath.Join(e.volumes, "Disko")
	write(t, filepath.Join(d, "Restock", "a"), "a")
	o := e.opts()
	o.CompatSymlink = true
	if r, err := Run(context.Background(), o); err != nil {
		t.Fatalf("%v\n%+v", err, r)
	}
	if err := os.Remove(filepath.Join(e.newState, MarkerName)); err != nil { // as if it died before the last step
		t.Fatal(err)
	}
	r, err := Run(context.Background(), o)
	if err != nil {
		t.Fatalf("resume: %v\n%+v", err, r)
	}
	if !exists(filepath.Join(e.newState, MarkerName)) {
		t.Error("the resumed run did not write the marker")
	}
	if !exists(filepath.Join(d, "SnugHarbor", "a")) || exists(filepath.Join(d, "Restock")) {
		t.Error("the dock should stay renamed")
	}
}

func TestOwnedRootsIncludeEveryDockThatExists(t *testing.T) {
	e := newEnv(t)
	d := filepath.Join(e.volumes, "Disko")
	write(t, filepath.Join(d, "SnugHarbor", "a"), "a") // already renamed by an earlier run
	write(t, filepath.Join(e.volumes, "Empty", "note"), "n")
	if err := os.MkdirAll(e.newState, 0o755); err != nil {
		t.Fatal(err)
	}
	o := e.opts()
	o.defaults()
	got := ownedRoots(o)
	want := map[string]bool{e.newState: true, filepath.Join(d, "SnugHarbor"): true}
	for _, g := range got {
		delete(want, g)
	}
	if len(want) != 0 {
		t.Errorf("ownedRoots = %v; missing %v", got, want)
	}
	for _, g := range got {
		if g == filepath.Join(e.volumes, "Empty", "SnugHarbor") {
			t.Error("a dock that has no root folder must not be listed")
		}
	}
}

func TestRestoreRunDirSetsGroupAndMode(t *testing.T) {
	run := filepath.Join(t.TempDir(), "run")
	write(t, filepath.Join(run, "containers", "x"), "x")
	if err := os.Chmod(run, 0o755); err != nil {
		t.Fatal(err)
	}
	// A non-root test can only give files to itself, so use its own uid and gid; the mode is what we can check.
	if err := restoreRunDir(run, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(run)
	if err != nil || fi.Mode().Perm() != 0o750 {
		t.Errorf("run dir mode = %v, %v; want 750", fi.Mode().Perm(), err)
	}
}
