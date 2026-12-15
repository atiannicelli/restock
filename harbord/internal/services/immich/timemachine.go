package immich

import (
	"context"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/services/jellyfin"
)

// TimeMachine is whether Time Machine backs up the photo library and Immich's database backups.
type TimeMachine = jellyfin.TimeMachine

type tmCache struct {
	at    time.Time
	paths string
	tm    TimeMachine
}

// TimeMachineStatus checks Time Machine for the photo library and Immich's folders, at most once an hour.
func (s *Service) TimeMachineStatus(ctx context.Context) TimeMachine {
	paths := []string{s.cfg.ImmichDir(), s.cfg.ImmichBackupsDir()}
	if lib, ok := s.Library(); ok {
		paths = append([]string{lib}, paths...)
	}
	if s.timeMachine == nil {
		return TimeMachine{State: jellyfin.TMUnknown, Excluded: []string{}, CheckedAt: s.now().UTC()}
	}
	key := strings.Join(paths, "\x00")
	s.mu.Lock()
	c := s.tm
	s.mu.Unlock()
	if c.paths == key && !c.at.IsZero() && s.now().Sub(c.at) < time.Hour {
		return c.tm
	}
	tm := s.timeMachine(ctx, paths)
	if tm.State == jellyfin.TMNoDestination {
		tm.Message = "Time Machine isn't set up, so your photos and Immich's data aren't backed up."
	}
	s.mu.Lock()
	s.tm = tmCache{at: s.now(), paths: key, tm: tm}
	s.mu.Unlock()
	return tm
}

// checkBackups raises media_not_backed_up (subject immich) while Time Machine isn't backing up the photos. With no
// backup at all and photos in the library, it is critical: they may be the only copies.
func (s *Service) checkBackups(ctx context.Context) {
	if s.alerts == nil {
		return
	}
	subj := model.Subject{ServiceID: ServiceID}
	lib, ok := s.Library()
	if !ok {
		return
	}
	tm := s.TimeMachineStatus(ctx)
	switch tm.State {
	case jellyfin.TMNoDestination, jellyfin.TMStale, jellyfin.TMExcluded:
		s.mu.Lock()
		due := s.now().Sub(s.lastAlert) >= time.Hour
		if due {
			s.lastAlert = s.now()
		}
		s.mu.Unlock()
		if !due {
			return
		}
		sev, title, msg := alerts.Warning, "Photos aren't backed up", tm.Message
		if n, ok := s.libraryUsage(lib); ok && n > 0 && tm.State == jellyfin.TMNoDestination {
			sev = alerts.Critical
			msg = "Immich holds photos and Time Machine isn't set up. Photos backed up from phones may be the only " +
				"copies: set up Time Machine in System Settings › General › Time Machine."
		}
		s.alerts.Raise(ctx, alerts.MediaNotBackedUp, sev, title, msg, subj)
	case jellyfin.TMOK:
		s.alerts.Resolve(ctx, alerts.MediaNotBackedUp, subj)
	}
}

// resolveBackupAlert clears the warning once Immich isn't stocked.
func (s *Service) resolveBackupAlert(ctx context.Context) {
	if s.alerts != nil {
		s.alerts.Resolve(ctx, alerts.MediaNotBackedUp, model.Subject{ServiceID: ServiceID})
	}
}
