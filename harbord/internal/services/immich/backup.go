package immich

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/containers"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

const (
	dumpFile   = "immich.sql"
	volumeFile = PGVolume + ".img"
)

func (s *Service) setSwitching(on bool) {
	s.mu.Lock()
	s.switching = on
	s.mu.Unlock()
}

// prepareData makes the database ready for next before it starts. A version change dumps the database while the
// old version still runs, stops the stack and copies the Postgres volume first, unless next is the version the
// backup was taken from: then it is a rollback, and the volume is restored. Called with switchMu held.
func (s *Service) prepareData(ctx context.Context, next *serverEntry) error {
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
			x.DataImages = next.images
			x.RolledBack = nil
		})
		return err
	}
	s.setSwitching(true)
	defer s.setSwitching(false)
	if b := st.Backup; b != nil && b.Version == v {
		s.log.Info("immich: restoring the database backed up before the switch", "from", st.DataVersion, "to", v)
		if err := s.restore(ctx, b); err != nil {
			return fmt.Errorf("immich: restore the %s backup: %w", v, err)
		}
		_, err := s.update(ctx, func(x *state) { x.DataVersion, x.DataImages, x.RolledBack = v, next.images, nil })
		return err
	}
	s.log.Info("immich: backing up before switching versions", "from", st.DataVersion, "to", v)
	b, err := s.backup(ctx, st)
	if err != nil {
		return fmt.Errorf("immich: back up before switching to %s: %w", v, err)
	}
	_, err = s.update(ctx, func(x *state) { x.DataVersion, x.DataImages, x.Backup, x.RolledBack = v, next.images, b, nil })
	return err
}

// backup dumps the database of st.DataVersion with pg_dump while it runs, stops the stack and copies the Postgres
// volume to <backups>/<version>. It keeps only this backup. The dump is for the admin (it restores into any later
// Postgres); the volume copy is what a rollback restores.
func (s *Service) backup(ctx context.Context, st state) (*backupInfo, error) {
	if s.agent == nil {
		return nil, errors.New("no containers agent")
	}
	ver := st.DataVersion
	dir := s.cfg.ImmichBackupsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp := filepath.Join(dir, ".partial-"+safeName(ver))
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	fail := func(err error) (*backupInfo, error) {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	b := &backupInfo{Version: ver, At: s.now().UTC(), Images: st.DataImages}
	cur, err := s.agentStatus(ctx)
	if err != nil {
		return fail(fmt.Errorf("the containers agent isn't answering: %w", err))
	}
	if cur.State == containers.StateRunning {
		dctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		err := s.agent.Exec(dctx, containers.ExecRequest{Container: PostgresName, Output: filepath.Join(tmp, dumpFile),
			Args: []string{"pg_dump", "--username=postgres", "--dbname=immich", "--clean", "--if-exists"}})
		cancel()
		if err != nil {
			return fail(fmt.Errorf("dump the database: %w", err))
		}
		b.Dump = dumpFile
	} else {
		s.log.Info("immich: not running, so the backup is the volume copy only", "state", cur.State)
	}
	s.setStack(ctx, nil)
	if err := s.waitStopped(ctx, 3*time.Minute); err != nil {
		return fail(err)
	}
	if err := s.agent.BackupVolume(ctx, PGVolume, filepath.Join(tmp, volumeFile)); err != nil {
		return fail(fmt.Errorf("copy the database volume: %w", err))
	}
	b.Volume = volumeFile
	final := filepath.Join(dir, safeName(ver))
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if p := filepath.Join(dir, e.Name()); p != tmp {
			if err := os.RemoveAll(p); err != nil {
				s.log.Warn("immich: delete old backup", "dir", p, "err", err)
			}
		}
	}
	if err := os.Rename(tmp, final); err != nil {
		return fail(err)
	}
	return b, nil
}

// restore stops the stack and puts back the Postgres volume of backup b.
func (s *Service) restore(ctx context.Context, b *backupInfo) error {
	if s.agent == nil {
		return errors.New("no containers agent")
	}
	if b.Volume == "" {
		return fmt.Errorf("the backup of %s has no volume copy", b.Version)
	}
	img := filepath.Join(s.cfg.ImmichBackupsDir(), safeName(b.Version), b.Volume)
	if _, err := os.Stat(img); err != nil {
		return fmt.Errorf("no backup of %s: %w", b.Version, err)
	}
	s.setStack(ctx, nil)
	if err := s.waitStopped(ctx, 3*time.Minute); err != nil {
		return err
	}
	return s.agent.RestoreVolume(ctx, PGVolume, img)
}

// Rollback stops Immich, restores the database backed up before the last version switch and runs the images it
// ran on, until the admin approves a version again.
func (s *Service) Rollback(ctx context.Context) error {
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	s.mu.Lock()
	srv := s.server
	s.mu.Unlock()
	if srv == nil {
		return problem.Conflict("media_not_stowed", "Immich is not stowed.")
	}
	st := s.state(ctx)
	switch {
	case st.RolledBack != nil:
		return problem.Conflict("media_rolled_back", "Immich is already rolled back to "+st.RolledBack.To+".")
	case st.Backup == nil || st.Backup.Volume == "" || !st.Backup.Images.complete() || st.Backup.Version == srv.version:
		return problem.Conflict("media_no_backup", "There's no earlier version of Immich to go back to.")
	}
	s.setSwitching(true)
	err := s.restore(ctx, st.Backup)
	if err == nil {
		_, err = s.update(ctx, func(x *state) {
			x.RolledBack = &rollback{From: srv.version, To: st.Backup.Version, At: s.now().UTC(), Images: st.Backup.Images}
			x.DataVersion, x.DataImages = st.Backup.Version, st.Backup.Images
			x.ApprovedVersion = ""
		})
	}
	s.setSwitching(false)
	s.Refresh(ctx)
	s.Kick()
	if err != nil {
		return fmt.Errorf("immich: roll back: %w", err)
	}
	s.log.Info("immich: rolled back", "from", srv.version, "to", st.Backup.Version)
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
		if err := s.prepareData(ctx, srv); err != nil {
			s.Refresh(ctx)
			return err
		}
		s.Refresh(ctx)
		s.Kick()
		return nil
	}
	p := st.Pending
	if p == nil || p.To != version {
		return problem.Conflict("media_no_upgrade", "No Immich upgrade to "+version+" is waiting.")
	}
	if _, err := s.update(ctx, func(x *state) { x.ApprovedVersion, x.Pending = version, nil }); err != nil {
		return err
	}
	if s.alerts != nil {
		s.alerts.Resolve(ctx, alerts.MediaUpgradeWaiting, model.Subject{ServiceID: ServiceID})
	}
	if s.resupply != nil && p.StoreID != "" {
		return s.resupply(context.WithoutCancel(ctx), p.StoreID)
	}
	return nil
}

// HoldUpgrade implements core.UpgradeGate. A new major version of Immich waits for the admin's approval, and so does
// any version while the admin has rolled back.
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
		why = fmt.Sprintf("Immich %s is waiting: you went back to %s. Approve it in Settings › Media.", next, st.RolledBack.To)
	case major(active) != major(next):
		why = fmt.Sprintf("Immich %s is a major upgrade from %s and waits for your approval in Settings › Media.", next, active)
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
			s.log.Warn("immich: record pending upgrade", "err", err)
		}
	}
	if s.alerts != nil {
		s.alerts.Raise(ctx, alerts.MediaUpgradeWaiting, alerts.Info, "Immich upgrade waiting", why,
			model.Subject{ServiceID: ServiceID, StoreID: storeID})
	}
	return why
}

// major is the major part of an Immich version: "3" for v3.4.2. Immich's major releases carry breaking changes and
// database migrations.
func major(v string) string {
	m, _, _ := strings.Cut(strings.TrimPrefix(v, "v"), ".")
	return m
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
