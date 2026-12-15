package jellyfin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// dataDirs are the folders of Jellyfin's state a backup holds. The cache and logs are not worth keeping.
var dataDirs = []string{"data", "config"}

func (s *Service) setSwitching(on bool) {
	s.mu.Lock()
	s.switching = on
	s.mu.Unlock()
}

// prepareData makes the data folder ready for next before it starts. prev is the server that ran on the data until
// now, if any. A version change stops Jellyfin and backs up its data (and prev's files, for a later rollback) first,
// unless next is the version the backup was taken from: then it is a rollback, and the backup is restored. Called
// with switchMu held.
func (s *Service) prepareData(ctx context.Context, prev, next *serverEntry) error {
	st := s.state(ctx)
	v := next.version
	if rb := st.RolledBack; rb != nil && rb.From == v {
		return nil
	}
	if st.DataVersion == "" || st.DataVersion == v || v == "" {
		_, err := s.update(ctx, func(x *state) {
			if v != "" {
				x.DataVersion = v
			}
			x.RolledBack = nil
		})
		return err
	}
	s.setSwitching(true)
	defer s.setSwitching(false)
	if err := s.stop(ctx); err != nil {
		return err
	}
	if b := st.Backup; b != nil && b.Version == v {
		s.log.Info("jellyfin: restoring the data backed up before the switch", "from", st.DataVersion, "to", v)
		if err := s.restore(ctx, v); err != nil {
			return fmt.Errorf("jellyfin: restore the %s backup: %w", v, err)
		}
		_, err := s.update(ctx, func(x *state) { x.DataVersion, x.RolledBack = v, nil })
		return err
	}
	s.log.Info("jellyfin: backing up before switching versions", "from", st.DataVersion, "to", v)
	b, err := s.backup(ctx, st, prev)
	if err != nil {
		return fmt.Errorf("jellyfin: back up before switching to %s: %w", v, err)
	}
	_, err = s.update(ctx, func(x *state) { x.DataVersion, x.Backup, x.RolledBack = v, b, nil })
	return err
}

// backup copies the data folder of st.DataVersion, and the server that ran it, to <backups>/<version>. It keeps
// only this backup. The server comes from prev when prev is that version, else from the existing backup of it.
func (s *Service) backup(ctx context.Context, st state, prev *serverEntry) (*backupInfo, error) {
	ver := st.DataVersion
	dir := s.cfg.JellyfinBackupsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp := filepath.Join(dir, ".partial-"+safeName(ver))
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	jd := s.cfg.JellyfinDir()
	for _, d := range dataDirs {
		src := filepath.Join(jd, d)
		if _, err := os.Stat(src); os.IsNotExist(err) {
			continue
		}
		if err := s.copyTree(ctx, src, filepath.Join(tmp, d)); err != nil {
			_ = os.RemoveAll(tmp)
			return nil, err
		}
	}
	b := &backupInfo{Version: ver, At: s.now().UTC()}
	final := filepath.Join(dir, safeName(ver))
	switch {
	case prev != nil && prev.version == ver && dirExists(prev.dir):
		if rel, err := filepath.Rel(prev.dir, prev.binary); err == nil && !strings.HasPrefix(rel, "..") {
			if err := s.copyTree(ctx, prev.dir, filepath.Join(tmp, "server")); err != nil {
				_ = os.RemoveAll(tmp)
				return nil, err
			}
			b.Server = rel
		}
	case st.Backup != nil && st.Backup.Version == ver && st.Backup.Server != "":
		if err := os.Rename(filepath.Join(final, "server"), filepath.Join(tmp, "server")); err == nil {
			b.Server = st.Backup.Server
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if p := filepath.Join(dir, e.Name()); p != tmp {
			if err := os.RemoveAll(p); err != nil {
				s.log.Warn("jellyfin: delete old backup", "dir", p, "err", err)
			}
		}
	}
	if err := os.Rename(tmp, final); err != nil {
		return nil, err
	}
	return b, nil
}

// restore replaces the data folder with the backup of version.
func (s *Service) restore(ctx context.Context, version string) error {
	src := filepath.Join(s.cfg.JellyfinBackupsDir(), safeName(version))
	if !dirExists(src) {
		return fmt.Errorf("no backup of %s", version)
	}
	jd := s.cfg.JellyfinDir()
	for _, d := range dataDirs {
		from := filepath.Join(src, d)
		if !dirExists(from) {
			continue
		}
		dst := filepath.Join(jd, d)
		staged, old := dst+".restoring", dst+".replaced"
		_ = os.RemoveAll(staged)
		_ = os.RemoveAll(old)
		if err := s.copyTree(ctx, from, staged); err != nil {
			_ = os.RemoveAll(staged)
			return err
		}
		if dirExists(dst) {
			if err := os.Rename(dst, old); err != nil {
				return err
			}
		}
		if err := os.Rename(staged, dst); err != nil {
			_ = os.Rename(old, dst)
			return err
		}
		_ = os.RemoveAll(old)
	}
	return nil
}

// copyTree copies src to dst (which must not exist) with cp, cloning files where the filesystem allows.
func (s *Service) copyTree(ctx context.Context, src, dst string) error {
	if _, err := s.run(ctx, "/bin/cp", "-Rpc", src, dst); err == nil {
		return nil
	}
	_ = os.RemoveAll(dst)
	if out, err := s.run(ctx, "/bin/cp", "-Rp", src, dst); err != nil {
		return fmt.Errorf("copy %s: %v: %s", src, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// backupServer returns the binary and web folder of the server kept in the backup of version.
func (s *Service) backupServer(version string) (bin, web string, ok bool) {
	s.stMu.Lock()
	b := (*backupInfo)(nil)
	if s.st != nil && s.st.Backup != nil {
		c := *s.st.Backup
		b = &c
	}
	s.stMu.Unlock()
	if b == nil || b.Version != version || b.Server == "" {
		return "", "", false
	}
	bin = filepath.Join(s.cfg.JellyfinBackupsDir(), safeName(version), "server", b.Server)
	web = filepath.Join(filepath.Dir(bin), "jellyfin-web")
	if _, err := os.Stat(bin); err != nil || !dirExists(web) {
		return "", "", false
	}
	return bin, web, true
}

// Rollback stops Jellyfin, restores the data backed up before the last version switch and runs the server kept with
// it, until the admin approves a version again.
func (s *Service) Rollback(ctx context.Context) error {
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	s.mu.Lock()
	srv := s.server
	s.mu.Unlock()
	if srv == nil {
		return problem.Conflict("media_not_stowed", "Jellyfin is not stowed.")
	}
	st := s.state(ctx)
	switch {
	case st.RolledBack != nil:
		return problem.Conflict("media_rolled_back", "Jellyfin is already rolled back to "+st.RolledBack.To+".")
	case st.Backup == nil || st.Backup.Server == "" || st.Backup.Version == srv.version:
		return problem.Conflict("media_no_backup", "There's no earlier version of Jellyfin to go back to.")
	}
	if _, _, ok := s.backupServer(st.Backup.Version); !ok {
		return problem.Conflict("media_no_backup", "The backup of Jellyfin "+st.Backup.Version+" is incomplete.")
	}
	s.setSwitching(true)
	err := s.stop(ctx)
	if err == nil {
		err = s.restore(ctx, st.Backup.Version)
	}
	if err == nil {
		_, err = s.update(ctx, func(x *state) {
			x.RolledBack = &rollback{From: srv.version, To: st.Backup.Version, At: s.now().UTC()}
			x.DataVersion = st.Backup.Version
			x.ApprovedVersion = ""
		})
	}
	s.setSwitching(false)
	s.Refresh(ctx)
	s.Kick()
	if err != nil {
		return fmt.Errorf("jellyfin: roll back: %w", err)
	}
	s.log.Info("jellyfin: rolled back", "from", srv.version, "to", st.Backup.Version)
	return nil
}

// ApproveUpgrade lets a held version go ahead: the pending major upgrade, or the stowed version after a rollback.
func (s *Service) ApproveUpgrade(ctx context.Context, version string) error {
	st := s.state(ctx)
	s.mu.Lock()
	srv := s.server
	s.mu.Unlock()
	if rb := st.RolledBack; rb != nil && srv != nil && version == rb.From && srv.version == version {
		s.switchMu.Lock()
		defer s.switchMu.Unlock()
		if _, err := s.update(ctx, func(x *state) { x.RolledBack, x.ApprovedVersion = nil, version }); err != nil {
			return err
		}
		if err := s.prepareData(ctx, srv, srv); err != nil {
			s.Refresh(ctx)
			return err
		}
		s.Refresh(ctx)
		s.Kick()
		return nil
	}
	p := st.Pending
	if p == nil || p.To != version {
		return problem.Conflict("media_no_upgrade", "No Jellyfin upgrade to "+version+" is waiting.")
	}
	// A rollback stays in effect until the approved version is activated, which backs up the rolled-back data.
	if _, err := s.update(ctx, func(x *state) { x.ApprovedVersion, x.Pending = version, nil }); err != nil {
		return err
	}
	if s.alerts != nil {
		s.alerts.Resolve(ctx, AlertUpgradeWaiting, model.Subject{ServiceID: ServiceID})
	}
	if s.resupply != nil && p.StoreID != "" {
		return s.resupply(context.WithoutCancel(ctx), p.StoreID)
	}
	return nil
}

// HoldUpgrade implements core.UpgradeGate. A new major version of the server waits for the admin's approval, and so
// does any version while the admin has rolled back.
func (s *Service) HoldUpgrade(sv core.Served, active, next string) string {
	if supplyID(sv) != ServerItem || active == "" || next == "" || active == next {
		return ""
	}
	ctx := context.Background()
	st := s.state(ctx)
	if st.ApprovedVersion == next {
		return ""
	}
	why := ""
	switch {
	case st.RolledBack != nil:
		why = fmt.Sprintf("Jellyfin %s is waiting: you went back to %s. Approve it in Settings › Media.", next, st.RolledBack.To)
	case major(active) != major(next):
		why = fmt.Sprintf("Jellyfin %s is a major upgrade from %s and waits for your approval in Settings › Media.", next, active)
	default:
		return ""
	}
	storeID := ""
	if sv.Entry != nil {
		storeID = sv.Entry.ID
	}
	if st.Pending == nil || st.Pending.To != next {
		if _, err := s.update(ctx, func(x *state) {
			x.Pending = &pendingUpgrade{From: active, To: next, StoreID: storeID, Since: s.now().UTC()}
		}); err != nil {
			s.log.Warn("jellyfin: record pending upgrade", "err", err)
		}
	}
	if s.alerts != nil {
		s.alerts.Raise(ctx, AlertUpgradeWaiting, alerts.Info, "Jellyfin upgrade waiting", why,
			model.Subject{ServiceID: ServiceID, StoreID: storeID})
	}
	return why
}

// major is the part of a Jellyfin version that marks a major release: "12" for 12.4, and "10.11" for the older
// 10.x numbering, whose second number carried the database migrations.
func major(v string) string {
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if parts[0] == "10" && len(parts) > 1 {
		return "10." + parts[1]
	}
	return parts[0]
}

func safeName(v string) string {
	v = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			return r
		}
		return '_'
	}, v)
	if v == "" || strings.HasPrefix(v, ".") {
		v = "v" + v
	}
	return v
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
