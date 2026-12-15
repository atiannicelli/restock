package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// VolumeRootResult records one renamed volume root. Files and Bytes were counted before the rename and again after;
// the rename is a same-directory move, so the two must match and no content is copied.
type VolumeRootResult struct {
	Old   string `json:"old"`
	New   string `json:"new"`
	Files int64  `json:"files"`
	Bytes int64  `json:"bytes"`
}

type rootPair struct{ old, new string }

// volumeRootPairs lists every Restock/ root to migrate: the internal root, <mount>/Restock for each explicit
// --volume-root, and each mounted volume under /Volumes.
func volumeRootPairs(opts Options) []rootPair {
	pairs := []rootPair{{opts.OldInternalRoot, opts.NewInternalRoot}}
	mounts := append([]string{}, opts.VolumeRoots...)
	if ents, err := os.ReadDir(opts.volumesDir()); err == nil {
		for _, e := range ents {
			mounts = append(mounts, filepath.Join(opts.volumesDir(), e.Name()))
		}
	}
	seen := map[string]bool{}
	for _, m := range mounts {
		m = filepath.Clean(m)
		if m == "" || m == "/" || seen[m] {
			continue
		}
		seen[m] = true
		pairs = append(pairs, rootPair{filepath.Join(m, OldVolumeName), filepath.Join(m, NewVolumeName)})
	}
	return pairs
}

func (o Options) volumesDir() string {
	if o.VolumesDir != "" {
		return o.VolumesDir
	}
	return "/Volumes"
}

func migrateVolumeRoots(opts Options, r *Report) error {
	for _, p := range volumeRootPairs(opts) {
		if err := migrateOneVolumeRoot(opts, r, p.old, p.new); err != nil {
			return err
		}
	}
	return nil
}

func migrateOneVolumeRoot(opts Options, r *Report, oldRoot, newRoot string) error {
	oldInfo, err := os.Lstat(oldRoot)
	if errors.Is(err, fs.ErrNotExist) {
		if exists(newRoot) { // renamed by an earlier run
			migrateInventory(opts, r, newRoot)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat %s: %w", oldRoot, err)
	}
	if !oldInfo.IsDir() {
		r.warnf("old volume root is not a directory, skipped: %s", oldRoot)
		return nil
	}
	if _, err := os.Lstat(newRoot); err == nil {
		// Both exist: renaming would merge or clobber. Leave both for the operator.
		return fmt.Errorf("both %s and %s exist; resolve by hand before migrating", oldRoot, newRoot)
	}
	files, bytes, err := countTree(oldRoot)
	if err != nil {
		return fmt.Errorf("count %s: %w", oldRoot, err)
	}
	r.stepf("rename volume root %s -> %s (%d files, %d bytes)", oldRoot, newRoot, files, bytes)
	if opts.DryRun {
		return nil
	}
	if err := os.Rename(oldRoot, newRoot); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", oldRoot, newRoot, err)
	}
	newInfo, err := os.Lstat(newRoot)
	if err != nil || !os.SameFile(oldInfo, newInfo) {
		return fmt.Errorf("%s is not the directory that was at %s after the rename", newRoot, oldRoot)
	}
	nf, nb, err := countTree(newRoot)
	if err != nil {
		return fmt.Errorf("count %s: %w", newRoot, err)
	}
	if nf != files || nb != bytes {
		return fmt.Errorf("%s changed during the rename: %d files/%d bytes before, %d/%d after", newRoot, files, bytes, nf, nb)
	}
	r.VolumeRoots = append(r.VolumeRoots, VolumeRootResult{Old: oldRoot, New: newRoot, Files: files, Bytes: bytes})
	migrateInventory(opts, r, newRoot)
	return nil
}

// migrateInventory turns a dock's stockpile.json into stores.json: it keeps the original as stockpile.json.pre-snugharbor,
// rewrites absolute Restock paths and renames the keys the domain rename changed (stock_id, item_id, volume_id).
// Entry paths are relative to the root, so normally only keys change. It is safe to run twice.
func migrateInventory(opts Options, r *Report, root string) {
	oldName, newName := filepath.Join(root, "stockpile.json"), filepath.Join(root, "stores.json")
	b, err := os.ReadFile(oldName)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			r.warnf("read %s: %v", oldName, err)
		}
		return
	}
	if exists(newName) {
		r.warnf("both %s and %s exist; left them as they are", oldName, newName)
		return
	}
	r.stepf("migrate inventory %s -> %s", oldName, newName)
	if opts.DryRun {
		return
	}
	backup := oldName + ".pre-snugharbor"
	if !exists(backup) {
		if err := os.WriteFile(backup, b, 0o644); err != nil {
			r.warnf("back up %s: %v", oldName, err)
			return
		}
	}
	text, _ := applyRepls(string(b), pathReplacements(opts))
	out, _, err := transformJSON([]byte(text))
	if err != nil {
		r.warnf("inventory %s is not valid JSON, left unchanged: %v", oldName, err)
		return
	}
	tmp := newName + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o644); err != nil {
		r.warnf("write %s: %v", newName, err)
		return
	}
	if err := os.Rename(tmp, newName); err != nil {
		r.warnf("write %s: %v", newName, err)
		return
	}
	if err := os.Remove(oldName); err != nil {
		r.warnf("remove %s: %v", oldName, err)
	}
}

// countTree counts regular files and their bytes under root without following symlinks.
func countTree(root string) (files, bytes int64, err error) {
	err = filepath.WalkDir(root, func(_ string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			files++
			bytes += info.Size()
		}
		return nil
	})
	return
}

// rewriteJellyfin points Jellyfin's own data at the renamed media root. Jellyfin stores absolute library paths in its
// config files and database, and derives item ids from them; leaving the old path would make every movie a new item
// and lose watch history. Run with Jellyfin stopped, after the state copy and backup.
func rewriteJellyfin(ctx context.Context, opts Options, r *Report) error {
	dir := filepath.Join(opts.NewStateDir, "jellyfin")
	if opts.DryRun && !exists(dir) {
		dir = filepath.Join(opts.OldStateDir, "jellyfin")
	}
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	// Only the volume paths: Jellyfin's own file names and settings keep their names. The pairs come from the plan,
	// not from this run's renames, so a resumed run rewrites too.
	var repls []replacement
	for _, p := range volumeRootPairs(opts) {
		repls = append(repls, replacement{old: p.old, new: p.new})
	}
	repls = append(repls, replacement{old: opts.OldStateDir, new: opts.NewStateDir})
	if opts.DryRun {
		r.stepf("rewrite Jellyfin library paths under %s", dir)
		return nil
	}
	var textFiles, dbFiles []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || !d.Type().IsRegular() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".xml", ".mblink", ".json", ".conf":
			textFiles = append(textFiles, p)
		case ".db":
			dbFiles = append(dbFiles, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(textFiles)
	for _, p := range textFiles {
		b, err := os.ReadFile(p)
		if err != nil {
			r.warnf("read %s: %v", p, err)
			continue
		}
		ns, changed := applyRepls(string(b), repls)
		if !changed {
			continue
		}
		if err := os.WriteFile(p, []byte(ns), 0o644); err != nil {
			r.warnf("rewrite %s: %v", p, err)
			continue
		}
		r.stepf("rewrote Jellyfin file %s", p)
	}
	for _, p := range dbFiles {
		n, err := rewriteSQLiteText(ctx, p, repls)
		if err != nil {
			r.warnf("rewrite Jellyfin database %s: %v", p, err)
			continue
		}
		if n > 0 {
			r.stepf("rewrote %d Jellyfin database values in %s", n, p)
		}
	}
	return nil
}

// rewriteSQLiteText replaces old with new in every text column of every ordinary table, in one transaction. It is
// schema-agnostic because Jellyfin's schema differs by version; virtual tables (full-text indexes) are skipped.
func rewriteSQLiteText(ctx context.Context, path string, repls []replacement) (int64, error) {
	db, err := sql.Open("sqlite3", "file:"+path+"?_busy_timeout=10000&_journal_mode=WAL")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND sql NOT LIKE 'CREATE VIRTUAL%'`)
	if err != nil {
		return 0, err
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return 0, err
		}
		tables = append(tables, n)
	}
	rows.Close()
	var total int64
	for _, t := range tables {
		cols, err := textColumns(ctx, tx, t)
		if err != nil {
			return 0, err
		}
		for _, c := range cols {
			for _, rp := range repls {
				if rp.old == "" || rp.old == rp.new {
					continue
				}
				q := fmt.Sprintf(`UPDATE %q SET %q = replace(%q, ?, ?) WHERE instr(%q, ?) > 0`, t, c, c, c)
				res, err := tx.ExecContext(ctx, q, rp.old, rp.new, rp.old)
				if err != nil {
					return 0, fmt.Errorf("%s.%s: %w", t, c, err)
				}
				n, _ := res.RowsAffected()
				total += n
			}
		}
	}
	return total, tx.Commit()
}

func textColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_xinfo(%q)`, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var cid, notnull, pk, hidden int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk, &hidden); err != nil {
			return nil, err
		}
		if hidden != 0 { // generated or hidden columns can't be updated
			continue
		}
		u := strings.ToUpper(typ)
		if strings.Contains(u, "CHAR") || strings.Contains(u, "TEXT") || strings.Contains(u, "CLOB") || u == "" {
			out = append(out, name)
		}
	}
	return out, rows.Err()
}
