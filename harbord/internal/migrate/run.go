package migrate

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Run migrates a Restock install to Snug Harbor in place. It is safe to run again after a failure: each step checks
// what is already done. Stop the old daemon first (Run also tries, unless SkipLaunchd is set).
func Run(ctx context.Context, opts Options) (*Report, error) {
	opts.defaults()
	r := &Report{StartedAt: time.Now().UTC(), DryRun: opts.DryRun}
	finish := func(err error) (*Report, error) {
		r.FinishedAt = time.Now().UTC()
		return r, err
	}

	marker := filepath.Join(opts.NewStateDir, MarkerName)
	// The compatibility symlink we leave behind makes the old path "exist"; it is not an old install.
	oldThere := exists(opts.OldStateDir) && !isLinkTo(opts.OldStateDir, opts.NewStateDir)
	newThere := exists(opts.NewStateDir)
	switch {
	case exists(marker): // checked first: a compatibility symlink can make the old path "exist" again
		r.stepf("already migrated (marker %s); nothing to do", marker)
		return finish(nil)
	case oldThere && newThere && !isEmptyDir(opts.NewStateDir):
		return finish(fmt.Errorf("both %s and %s exist; resolve by hand before migrating", opts.OldStateDir, opts.NewStateDir))
	case !oldThere && !newThere:
		return finish(fmt.Errorf("no Restock state found at %s", opts.OldStateDir))
	case !oldThere:
		r.warnf("%s is missing but %s has no marker: resuming an interrupted migration", opts.OldStateDir, opts.NewStateDir)
	}

	if !opts.SkipLaunchd {
		stopOldServices(ctx, r, opts)
	}
	if oldThere {
		if err := backupState(opts, r); err != nil {
			return finish(err)
		}
		if err := renameDir(opts, r, "state", opts.OldStateDir, opts.NewStateDir); err != nil {
			return finish(err)
		}
		if opts.CompatSymlink {
			leaveSymlink(opts, r)
		}
		if err := renameDir(opts, r, "log", opts.OldLogDir, opts.NewLogDir); err != nil {
			r.warnf("%v", err) // logs are not worth stopping for
		}
	}
	if err := renameDBFiles(opts, r); err != nil {
		return finish(err)
	}
	if err := migrateDB(ctx, opts, r); err != nil {
		return finish(err)
	}
	if opts.AdoptOldVolumes {
		if err := migrateVolumeRoots(opts, r); err != nil {
			return finish(err)
		}
		if err := rewriteJellyfin(ctx, opts, r); err != nil {
			return finish(err)
		}
	}
	if !opts.SkipLaunchd {
		if err := ensureHarborIdentity(ctx, r, opts); err != nil {
			return finish(err)
		}
	}
	if !opts.SkipChown {
		chownNewPaths(opts, r)
	}
	r.stepf("register the new services: open Snug Harbor.app once, approve its background items, and give it Full Disk Access (System Settings › Privacy & Security) so it can read your drives; this command only stops the old ones")
	if err := writeMarker(opts, r, marker); err != nil {
		return finish(err)
	}
	return finish(nil)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func isEmptyDir(p string) bool {
	ents, err := os.ReadDir(p)
	return err == nil && len(ents) == 0
}

// renameDir moves oldDir to newDir on the same filesystem. An empty newDir (the app may have made one) is replaced.
func renameDir(opts Options, r *Report, what, oldDir, newDir string) error {
	if !exists(oldDir) {
		r.stepf("no old %s dir at %s", what, oldDir)
		return nil
	}
	if exists(newDir) && !isEmptyDir(newDir) {
		return fmt.Errorf("new %s dir %s already has content; left the old one in place", what, newDir)
	}
	r.stepf("rename %s dir %s -> %s", what, oldDir, newDir)
	if opts.DryRun {
		return nil
	}
	if exists(newDir) {
		if err := os.Remove(newDir); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(newDir), 0o755); err != nil {
		return err
	}
	if err := os.Rename(oldDir, newDir); err != nil {
		return fmt.Errorf("rename %s dir: %w", what, err)
	}
	return nil
}

// renameDBFiles gives the database (and its WAL files, which are named after it) its new name.
func renameDBFiles(opts Options, r *Report) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		from := filepath.Join(opts.NewStateDir, opts.OldDBName+suffix)
		to := filepath.Join(opts.NewStateDir, opts.NewDBName+suffix)
		if !exists(from) {
			continue
		}
		if exists(to) {
			return fmt.Errorf("both %s and %s exist", from, to)
		}
		r.stepf("rename %s -> %s", from, to)
		if opts.DryRun {
			continue
		}
		if err := os.Rename(from, to); err != nil {
			return err
		}
	}
	return nil
}

// backupState copies what the migration edits in place or can't recreate: the files at the top of the state dir (the
// database and its WAL files, settings) and Jellyfin's config and databases. It skips the big trees (media server
// data, models, catalog caches, the container runtime). The backup sits next to the new state dir.
func backupState(opts Options, r *Report) error {
	dst := opts.NewStateDir + ".pre-migration-" + time.Now().UTC().Format("20060102T150405Z")
	r.BackupDir = dst
	r.stepf("back up the database, settings and Jellyfin config to %s", dst)
	if opts.DryRun {
		return nil
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	ents, err := os.ReadDir(opts.OldStateDir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.Type().IsRegular() {
			if err := copyPath(filepath.Join(opts.OldStateDir, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return fmt.Errorf("back up %s: %w", e.Name(), err)
			}
		}
	}
	jf := filepath.Join(opts.OldStateDir, "jellyfin")
	if !exists(jf) {
		return nil
	}
	return filepath.WalkDir(jf, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || !d.Type().IsRegular() || !jellyfinEditable(p) {
			return nil
		}
		rel, _ := filepath.Rel(opts.OldStateDir, p)
		if err := copyPath(p, filepath.Join(dst, rel)); err != nil {
			return fmt.Errorf("back up %s: %w", rel, err)
		}
		return nil
	})
}

func jellyfinEditable(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".xml", ".mblink", ".json", ".conf", ".db", ".db-wal", ".db-shm":
		return true
	}
	return false
}

func stopOldServices(ctx context.Context, r *Report, opts Options) {
	for _, label := range []string{OldDaemonLabel, OldHelperLabel} {
		r.stepf("stop and disable old service %s", label)
		if opts.DryRun {
			continue
		}
		// Not loaded is fine.
		_, _ = opts.Exec(ctx, "launchctl", "bootout", "system/"+label)
		_, _ = opts.Exec(ctx, "launchctl", "disable", "system/"+label)
	}
}

// leaveSymlink points the old state path at the new one. Apple's container runtime keeps its own metadata under the
// state folder, and if that holds absolute paths into the old folder, the link keeps them working. It is harmless
// otherwise and can be deleted once everything has run on the new install.
func leaveSymlink(opts Options, r *Report) {
	r.stepf("leave a symlink %s -> %s for anything that remembers the old path", opts.OldStateDir, opts.NewStateDir)
	if opts.DryRun || exists(opts.OldStateDir) {
		return
	}
	if err := os.Symlink(opts.NewStateDir, opts.OldStateDir); err != nil {
		r.warnf("symlink %s: %v", opts.OldStateDir, err)
	}
}

// isLinkTo reports whether link is a symlink that points at target.
func isLinkTo(link, target string) bool {
	dest, err := os.Readlink(link)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(dest) {
		dest = filepath.Join(filepath.Dir(link), dest)
	}
	return filepath.Clean(dest) == filepath.Clean(target)
}
