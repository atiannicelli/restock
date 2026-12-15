package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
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
	// CompatSymlink leaves a symlink at the old state path pointing at the new one.
	CompatSymlink bool
	// SkipChown skips ownership changes.
	SkipChown bool
	// OldInternalRoot and NewInternalRoot default to /Users/Shared/{Restock,SnugHarbor}; tests override them.
	OldInternalRoot string
	NewInternalRoot string
	// Exec runs a system command (launchctl, dscl). Tests replace it.
	Exec func(ctx context.Context, name string, args ...string) (string, error)
	// VolumesDir is where external volumes are mounted (default /Volumes); tests override it.
	VolumesDir string
	// NewOwner is user:group for chown (default _harbor:_harbor).
	NewOwner string
}

func (o *Options) defaults() {
	if o.Exec == nil {
		o.Exec = func(ctx context.Context, name string, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			return string(out), err
		}
	}
	if o.OldInternalRoot == "" {
		o.OldInternalRoot = OldInternalRoot
	}
	if o.NewInternalRoot == "" {
		o.NewInternalRoot = NewInternalRoot
	}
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
	// VolumeRoots are the roots renamed in place, with the file and byte counts checked before and after.
	VolumeRoots []VolumeRootResult `json:"volume_roots,omitempty"`
}

func (r *Report) stepf(format string, args ...any) {
	r.Steps = append(r.Steps, fmt.Sprintf(format, args...))
}
func (r *Report) warnf(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

func migrateDB(ctx context.Context, opts Options, r *Report) error {
	dbPath := filepath.Join(opts.NewStateDir, opts.NewDBName)
	r.stepf("rewrite path references in %s", dbPath)
	if opts.DryRun {
		return nil
	}
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("state database missing after the move: %w", err)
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
	return migrateDomain(ctx, db, r)
}

type replacement struct {
	old, new string
	// word matches only where old is a whole token, not inside a longer identifier such as last_restocked_at.
	word bool
}

func pathReplacements(opts Options) []replacement {
	// Conservative: rewrite paths/identities/labels. Do NOT rewrite Immich/Jellyfin account emails
	// (they are real accounts inside those services) or external catalog URLs.
	return []replacement{
		{old: opts.OldStateDir, new: opts.NewStateDir},
		{old: opts.OldLogDir, new: opts.NewLogDir},
		{old: opts.OldInternalRoot, new: opts.NewInternalRoot},
		{old: "/Restock/", new: "/SnugHarbor/"},
		{old: "/Restock\"", new: "/SnugHarbor\""}, // a path that ends there, such as last_root
		{old: "Restock/stockpile.json", new: "SnugHarbor/stockpile.json"},
		{old: "io.github.atiannicelli.restock.helper", new: NewHelperLabel},
		{old: "io.github.atiannicelli.restock.daemon", new: NewDaemonLabel},
		{old: "io.github.atiannicelli.restock.containers", new: "io.github.atiannicelli.snug-harbor.containers"},
		{old: "io.github.atiannicelli.restock", new: "io.github.atiannicelli.snug-harbor"},
		{old: "_restock", new: "_harbor", word: true},
		// The Bonjour name is saved with the LAN settings; the default was "restock" and the host is now harbor.local.
		{old: `"bonjour_name":"restock"`, new: `"bonjour_name":"harbor"`},
		{old: "/Library/Logs/Restock", new: "/Library/Logs/SnugHarbor"},
		{old: "/Library/Application Support/Restock", new: "/Library/Application Support/SnugHarbor"},
		{old: "restockd.db", new: "harbor.db"},
		// The catalog URL saved in settings when it was the default. The old GitHub Pages address stops working once
		// the repository is renamed, and a saved copy of it would be used instead of the new default.
		{old: "https://atiannicelli.github.io/restock/", new: "https://atiannicelli.github.io/snug-harbor/"},
	}
}

func applyRepls(s string, repls []replacement) (string, bool) {
	out := s
	for _, rp := range repls {
		if rp.old == "" || rp.old == rp.new {
			continue
		}
		if rp.word {
			out = replaceWord(out, rp.old, rp.new)
		} else {
			out = strings.ReplaceAll(out, rp.old, rp.new)
		}
	}
	return out, out != s
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// replaceWord replaces old only where the bytes around it are not letters, digits or underscores. old may itself
// begin with an underscore (as _restock does), so only the byte before that underscore is checked.
func replaceWord(s, old, new string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], old) {
			end := i + len(old)
			beforeOK := i == 0 || !isWordByte(s[i-1])
			afterOK := end == len(s) || !isWordByte(s[end])
			if beforeOK && afterOK {
				b.WriteString(new)
				i = end
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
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

// ownedRoots are the folders that belong to the new service account: state, logs, the internal root and every dock
// root that exists. They come from the plan, not from what this run renamed, so a resumed run covers them too.
func ownedRoots(opts Options) []string {
	roots := []string{opts.NewStateDir, opts.NewLogDir, opts.NewInternalRoot}
	for _, p := range volumeRootPairs(opts) {
		roots = append(roots, p.new)
	}
	var out []string
	seen := map[string]bool{}
	for _, root := range roots {
		if !seen[root] && exists(root) {
			seen[root] = true
			out = append(out, root)
		}
	}
	return out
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
	for _, root := range ownedRoots(opts) {
		r.stepf("chown -R %s:%s (uid %d, gid %d) %s", NewUser, NewGroup, uid, gid, root)
		if opts.DryRun {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			_ = os.Lchown(path, uid, gid)
			return nil
		})
	}
	// The admin socket's folder belongs to group admin: harbord is not an admin, and the app is, so the folder's group
	// is what lets the app reach the socket. Put it back after the blanket chown above.
	run := filepath.Join(opts.NewStateDir, "run")
	if ag, err := user.LookupGroup("admin"); err == nil && exists(run) {
		r.stepf("keep %s in group admin (mode 750), so the app can reach the admin socket", run)
		if !opts.DryRun {
			if err := restoreRunDir(run, uid, atoi(ag.Gid)); err != nil {
				r.warnf("restore %s: %v", run, err)
			}
		}
	}
}

// restoreRunDir gives the admin socket's folder (and what is in it) to uid and the admin group, with mode 750.
func restoreRunDir(run string, uid, gid int) error {
	err := filepath.WalkDir(run, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		return os.Lchown(path, uid, gid)
	})
	if err != nil {
		return err
	}
	return os.Chmod(run, 0o750)
}

func atoi(s string) int { var n int; fmt.Sscanf(s, "%d", &n); return n }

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
