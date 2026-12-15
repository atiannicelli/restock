package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"
)

const (
	OldStateDir = "/Library/Application Support/Restock"
	OldLogDir   = "/Library/Logs/Restock"
	NewStateDir = "/Library/Application Support/SnugHarbor"
	NewLogDir   = "/Library/Logs/SnugHarbor"

	OldDBName = "restockd.db"
	NewDBName = "harbor.db"

	OldUser  = "_restock"
	NewUser  = "_harbor"
	OldGroup = "_restock"
	NewGroup = "_harbor"

	OldDaemonLabel = "io.github.atiannicelli.restock.daemon"
	OldHelperLabel = "io.github.atiannicelli.restock.helper"
	NewDaemonLabel = "io.github.atiannicelli.snug-harbor.daemon"
	NewHelperLabel = "io.github.atiannicelli.snug-harbor.helper"

	OldInternalRoot = "/Users/Shared/Restock"
	NewInternalRoot = "/Users/Shared/SnugHarbor"

	OldVolumeName = "Restock"
	NewVolumeName = "SnugHarbor"

	MarkerName = "migration-from-restock.json"
)

type Options struct {
	OldStateDir string
	NewStateDir string
	OldLogDir   string
	NewLogDir   string
	OldDBName   string
	NewDBName   string
	// AdoptOldVolumes renames <mount>/Restock -> <mount>/SnugHarbor when found.
	AdoptOldVolumes bool
	// VolumeRoots are mount points to scan for Restock/ (e.g. /Volumes/Disko). / and internal root are always considered.
	VolumeRoots []string
	// DryRun reports what would happen.
	DryRun bool
	// SkipLaunchd skips launchctl/dscl operations (useful for tests or non-root).
	SkipLaunchd bool
	// SkipChown skips ownership changes.
	SkipChown bool
	// NewOwner is user:group for chown (default _harbor:_harbor).
	NewOwner string
}

func (o *Options) defaults() {
	if o.OldStateDir == "" {
		o.OldStateDir = OldStateDir
	}
	if o.NewStateDir == "" {
		o.NewStateDir = NewStateDir
	}
	if o.OldLogDir == "" {
		o.OldLogDir = OldLogDir
	}
	if o.NewLogDir == "" {
		o.NewLogDir = NewLogDir
	}
	if o.OldDBName == "" {
		o.OldDBName = OldDBName
	}
	if o.NewDBName == "" {
		o.NewDBName = NewDBName
	}
	if o.NewOwner == "" {
		o.NewOwner = NewUser + ":" + NewGroup
	}
}

type Report struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	DryRun     bool      `json:"dry_run"`
	BackupDir  string    `json:"backup_dir,omitempty"`
	Steps      []string  `json:"steps"`
	Warnings   []string  `json:"warnings,omitempty"`
}

func (r *Report) stepf(format string, args ...any) { r.Steps = append(r.Steps, fmt.Sprintf(format, args...)) }
func (r *Report) warnf(format string, args ...any) { r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...)) }

func Run(ctx context.Context, opts Options) (*Report, error) {
	opts.defaults()
	r := &Report{StartedAt: time.Now().UTC(), DryRun: opts.DryRun}

	if _, err := os.Stat(opts.OldStateDir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, err2 := os.Stat(filepath.Join(opts.NewStateDir, opts.NewDBName)); err2 == nil {
				r.stepf("new state already present at %s; nothing to do", opts.NewStateDir)
				r.FinishedAt = time.Now().UTC()
				return r, nil
			}
			return nil, fmt.Errorf("old state dir not found: %s", opts.OldStateDir)
		}
		return nil, err
	}
	marker := filepath.Join(opts.NewStateDir, MarkerName)
	if b, err := os.ReadFile(marker); err == nil {
		r.stepf("migration marker already exists at %s: %s", marker, strings.TrimSpace(string(b)))
		if _, err2 := os.Stat(filepath.Join(opts.NewStateDir, opts.NewDBName)); err2 == nil {
			r.FinishedAt = time.Now().UTC()
			return r, nil
		}
		r.warnf("marker exists but new DB missing; continuing")
	}

	if !opts.SkipLaunchd {
		stopOldServices(ctx, r, opts)
	}

	backupDir := filepath.Join(opts.OldStateDir, "migration-backup-"+time.Now().UTC().Format("20060102T150405Z"))
	r.BackupDir = backupDir
	if err := doBackup(opts, r, backupDir); err != nil {
		return r, err
	}

	if err := migrateStateDir(opts, r); err != nil {
		return r, err
	}
	if err := migrateLogDir(opts, r); err != nil {
		return r, err
	}
	if err := migrateDB(ctx, opts, r); err != nil {
		return r, err
	}
	if opts.AdoptOldVolumes {
		if err := migrateVolumeRoots(opts, r); err != nil {
			return r, err
		}
	}
	if !opts.SkipLaunchd {
		ensureHarborIdentity(ctx, r, opts)
	}
	if !opts.SkipChown {
		chownNewPaths(opts, r)
	}
	if err := writeMarker(opts, r, marker); err != nil {
		return r, err
	}
	if !opts.SkipLaunchd {
		registerNewServices(ctx, r, opts)
	}
	r.FinishedAt = time.Now().UTC()
	return r, nil
}

func stopOldServices(ctx context.Context, r *Report, opts Options) {
	// Best effort. On the mini this is run as root.
	for _, label := range []string{OldDaemonLabel, OldHelperLabel} {
		r.stepf("stop old service %s (best effort)", label)
		if opts.DryRun {
			continue
		}
		_ = exec.CommandContext(ctx, "launchctl", "bootout", "system/"+label).Run()
		_ = exec.CommandContext(ctx, "launchctl", "disable", "system/"+label).Run()
	}
}

func doBackup(opts Options, r *Report, backupDir string) error {
	r.stepf("backup old state to %s", backupDir)
	if opts.DryRun {
		return nil
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return err
	}
	// Copy db and key files; full dir copy would duplicate large catalog/media caches unnecessarily but state is small.
	entries, err := os.ReadDir(opts.OldStateDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "migration-backup-") {
			continue
		}
		src := filepath.Join(opts.OldStateDir, name)
		dst := filepath.Join(backupDir, name)
		if err := copyPath(src, dst); err != nil {
			r.warnf("backup %s: %v", name, err)
		}
	}
	return nil
}

func migrateStateDir(opts Options, r *Report) error {
	r.stepf("migrate state dir %s -> %s", opts.OldStateDir, opts.NewStateDir)
	if opts.DryRun {
		return nil
	}
	if err := os.MkdirAll(opts.NewStateDir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(opts.OldStateDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "migration-backup-") {
			continue
		}
		src := filepath.Join(opts.OldStateDir, name)
		dstName := name
		if name == opts.OldDBName {
			dstName = opts.NewDBName
		}
		// also copy WAL/SHM if present
		if name == opts.OldDBName+"-wal" {
			dstName = opts.NewDBName + "-wal"
		}
		if name == opts.OldDBName+"-shm" {
			dstName = opts.NewDBName + "-shm"
		}
		dst := filepath.Join(opts.NewStateDir, dstName)
		if _, err := os.Stat(dst); err == nil {
			r.stepf("skip existing %s", dst)
			continue
		}
		if err := copyPath(src, dst); err != nil {
			return fmt.Errorf("copy %s: %w", name, err)
		}
	}
	return nil
}

func migrateLogDir(opts Options, r *Report) error {
	if _, err := os.Stat(opts.OldLogDir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			r.stepf("old log dir missing, skip: %s", opts.OldLogDir)
			return nil
		}
		return err
	}
	r.stepf("migrate log dir %s -> %s", opts.OldLogDir, opts.NewLogDir)
	if opts.DryRun {
		return nil
	}
	if err := os.MkdirAll(opts.NewLogDir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(opts.OldLogDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		src := filepath.Join(opts.OldLogDir, e.Name())
		dst := filepath.Join(opts.NewLogDir, e.Name())
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if err := copyPath(src, dst); err != nil {
			r.warnf("copy log %s: %v", e.Name(), err)
		}
	}
	return nil
}

func migrateDB(ctx context.Context, opts Options, r *Report) error {
	dbPath := filepath.Join(opts.NewStateDir, opts.NewDBName)
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("new db missing after copy: %w", err)
	}
	r.stepf("rewrite path references in %s", dbPath)
	if opts.DryRun {
		return nil
	}
	db, err := sql.Open("sqlite3", "file:"+dbPath+"?_busy_timeout=10000&_journal_mode=WAL&_foreign_keys=on&_synchronous=NORMAL")
	if err != nil {
		return err
	}
	defer db.Close()

	repls := pathReplacements(opts)
	// kv values
	if err := rewriteTable(ctx, db, r, "kv", "key", "value", "key = ?", repls); err != nil {
		return err
	}
	// docs data
	if err := rewriteDocs(ctx, db, r, repls); err != nil {
		return err
	}
	return nil
}

type replacement struct{ old, new string }

func pathReplacements(opts Options) []replacement {
	// Conservative: rewrite paths/identities/labels. Do NOT rewrite Immich/Jellyfin account emails
	// (they are real accounts inside those services) or external catalog URLs.
	return []replacement{
		{old: opts.OldStateDir, new: opts.NewStateDir},
		{old: opts.OldLogDir, new: opts.NewLogDir},
		{old: OldInternalRoot, new: NewInternalRoot},
		{old: "/Restock/", new: "/SnugHarbor/"},
		{old: "\"/Restock\"", new: "\"/SnugHarbor\""},
		{old: "Restock/stockpile.json", new: "SnugHarbor/stockpile.json"},
		{old: "io.github.atiannicelli.restock.helper", new: NewHelperLabel},
		{old: "io.github.atiannicelli.restock.daemon", new: NewDaemonLabel},
		{old: "io.github.atiannicelli.restock.containers", new: "io.github.atiannicelli.snug-harbor.containers"},
		{old: "io.github.atiannicelli.restock", new: "io.github.atiannicelli.snug-harbor"},
		{old: "_restock", new: "_harbor"},
		{old: "/Library/Logs/Restock", new: "/Library/Logs/SnugHarbor"},
		{old: "/Library/Application Support/Restock", new: "/Library/Application Support/SnugHarbor"},
		{old: "restockd.db", new: "harbor.db"},
	}
}

func applyRepls(s string, repls []replacement) (string, bool) {
	out := s
	for _, rp := range repls {
		if rp.old == "" || rp.old == rp.new {
			continue
		}
		out = strings.ReplaceAll(out, rp.old, rp.new)
	}
	return out, out != s
}

func rewriteTable(ctx context.Context, db *sql.DB, r *Report, table, keyCol, valCol, where string, repls []replacement) error {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT %s, %s FROM %s`, keyCol, valCol, table))
	if err != nil {
		return err
	}
	type row struct{ k, v string }
	var items []row
	for rows.Next() {
		var it row
		if err := rows.Scan(&it.k, &it.v); err != nil {
			rows.Close()
			return err
		}
		items = append(items, it)
	}
	rows.Close()
	for _, it := range items {
		nv, changed := applyRepls(it.v, repls)
		nk, kchanged := applyRepls(it.k, repls)
		if !changed && !kchanged {
			continue
		}
		if kchanged {
			// update key too
			if _, err := db.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET %s=?, %s=? WHERE %s=?`, table, keyCol, valCol, keyCol), nk, nv, it.k); err != nil {
				return err
			}
			r.stepf("rewrote %s key %s -> %s", table, it.k, nk)
		} else {
			if _, err := db.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET %s=? WHERE %s=?`, table, valCol, keyCol), nv, it.k); err != nil {
				return err
			}
			r.stepf("rewrote %s row %s", table, it.k)
		}
	}
	return nil
}

func rewriteDocs(ctx context.Context, db *sql.DB, r *Report, repls []replacement) error {
	rows, err := db.QueryContext(ctx, `SELECT kind, id, data FROM docs`)
	if err != nil {
		return err
	}
	type doc struct{ kind, id, data string }
	var items []doc
	for rows.Next() {
		var it doc
		if err := rows.Scan(&it.kind, &it.id, &it.data); err != nil {
			rows.Close()
			return err
		}
		items = append(items, it)
	}
	rows.Close()
	for _, it := range items {
		nd, changed := applyRepls(it.data, repls)
		nid, idChanged := applyRepls(it.id, repls)
		nkind, kindChanged := applyRepls(it.kind, repls)
		if !changed && !idChanged && !kindChanged {
			continue
		}
		// keep JSON valid; replacement is string-level but values are path/identifier strings.
		if changed {
			// validate
			var js any
			if err := json.Unmarshal([]byte(nd), &js); err != nil {
				r.warnf("skipping doc %s/%s: JSON invalid after rewrite: %v", it.kind, it.id, err)
				continue
			}
		}
		if idChanged || kindChanged {
			// move row
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM docs WHERE kind=? AND id=?`, it.kind, it.id); err != nil {
				tx.Rollback()
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO docs(kind,id,data,created_at,updated_at) VALUES(?,?,?,?,?)`, nkind, nid, nd, time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
				tx.Rollback()
				return err
			}
			if err := tx.Commit(); err != nil {
				return err
			}
			r.stepf("rewrote doc %s/%s -> %s/%s", it.kind, it.id, nkind, nid)
		} else {
			if _, err := db.ExecContext(ctx, `UPDATE docs SET data=?, updated_at=? WHERE kind=? AND id=?`, nd, time.Now().UTC().Format(time.RFC3339Nano), it.kind, it.id); err != nil {
				return err
			}
			r.stepf("rewrote doc %s/%s", it.kind, it.id)
		}
	}
	return nil
}

func migrateVolumeRoots(opts Options, r *Report) error {
	roots := []string{"/"}
	roots = append(roots, opts.VolumeRoots...)
	// also try /Users/Shared parent
	roots = append(roots, filepath.Dir(OldInternalRoot))
	seen := map[string]bool{}
	for _, mount := range roots {
		if mount == "" || seen[mount] {
			continue
		}
		seen[mount] = true
		oldRoot := filepath.Join(mount, OldVolumeName)
		newRoot := filepath.Join(mount, NewVolumeName)
		// internal root special case
		if mount == filepath.Dir(OldInternalRoot) {
			oldRoot = OldInternalRoot
			newRoot = NewInternalRoot
		}
		if err := migrateOneVolumeRoot(opts, r, oldRoot, newRoot); err != nil {
			return err
		}
	}
	// explicit internal
	if err := migrateOneVolumeRoot(opts, r, OldInternalRoot, NewInternalRoot); err != nil {
		return err
	}
	return nil
}

func migrateOneVolumeRoot(opts Options, r *Report, oldRoot, newRoot string) error {
	fi, err := os.Stat(oldRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		r.warnf("stat %s: %v", oldRoot, err)
		return nil
	}
	if !fi.IsDir() {
		r.warnf("old root not a dir: %s", oldRoot)
		return nil
	}
	if _, err := os.Stat(newRoot); err == nil {
		r.stepf("new volume root already exists, skip: %s", newRoot)
		return nil
	}
	r.stepf("rename volume root %s -> %s", oldRoot, newRoot)
	if opts.DryRun {
		return nil
	}
	if err := os.Rename(oldRoot, newRoot); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", oldRoot, newRoot, err)
	}
	// Update manifest internal path references if present.
	manifest := filepath.Join(newRoot, "stockpile.json")
	b, err := os.ReadFile(manifest)
	if err == nil {
		s := string(b)
		ns, changed := applyRepls(s, pathReplacements(opts))
		if changed {
			var js any
			if json.Unmarshal([]byte(ns), &js) == nil {
				if err := os.WriteFile(manifest, []byte(ns), 0o644); err != nil {
					r.warnf("rewrite manifest %s: %v", manifest, err)
				} else {
					r.stepf("rewrote manifest %s", manifest)
				}
			}
		}
	}
	return nil
}

func ensureHarborIdentity(ctx context.Context, r *Report, opts Options) {
	if os.Geteuid() != 0 {
		r.warnf("not root; skipping _harbor identity creation")
		return
	}
	// Best effort: only report what's missing. UID/GID selection is system-specific; for a one-shot migration,
	// create _harbor via the same sysadmin flow as the installer/helper (or dscl) before running with --skip-launchd=false.
	if _, err := user.LookupGroup(NewGroup); err != nil {
		r.warnf("group %s missing; create it before chown/service registration (e.g. via helper install or dscl)", NewGroup)
	} else {
		r.stepf("group %s exists", NewGroup)
	}
	if _, err := user.Lookup(NewUser); err != nil {
		r.warnf("user %s missing; create it before chown/service registration (e.g. via helper install or dscl)", NewUser)
	} else {
		r.stepf("user %s exists", NewUser)
	}
	_ = ctx
}

func chownNewPaths(opts Options, r *Report) {
	if os.Geteuid() != 0 {
		r.warnf("not root; skipping chown")
		return
	}
	u, err1 := user.Lookup(NewUser)
	g, err2 := user.LookupGroup(NewGroup)
	if err1 != nil || err2 != nil {
		r.warnf("cannot resolve %s: userErr=%v groupErr=%v", opts.NewOwner, err1, err2)
		return
	}
	uid := atoi(u.Uid)
	gid := atoi(g.Gid)
	for _, root := range []string{opts.NewStateDir, opts.NewLogDir, NewInternalRoot} {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		r.stepf("chown -R %s %s", opts.NewOwner, root)
		if opts.DryRun {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			_ = os.Chown(path, uid, gid)
			return nil
		})
	}
}

func atoi(s string) int { var n int; fmt.Sscanf(s, "%d", &n); return n }

func registerNewServices(ctx context.Context, r *Report, opts Options) {
	// The new LaunchDaemons will be registered by the app/helper install flow in later issues.
	// Here we only report; actual registration requires new plist/binaries names.
	r.stepf("new services not registered by migrator (handled by Snug Harbor install): %s %s", NewDaemonLabel, NewHelperLabel)
}

func writeMarker(opts Options, r *Report, marker string) error {
	r.stepf("write migration marker %s", marker)
	if opts.DryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	return os.WriteFile(marker, b, 0o644)
}

func copyPath(src, dst string) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if fi.IsDir() {
		if err := os.MkdirAll(dst, fi.Mode()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyPath(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
