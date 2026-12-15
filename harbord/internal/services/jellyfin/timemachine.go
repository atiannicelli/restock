package jellyfin

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Time Machine states.
const (
	TMOK            = "ok"
	TMNoDestination = "no_destination"
	TMStale         = "stale"
	TMExcluded      = "excluded"
	TMUnknown       = "unknown"
)

// tmStaleAfter is how old the latest backup can be before Snug Harbor warns.
const tmStaleAfter = 7 * 24 * time.Hour

// TimeMachine is whether Time Machine backs up the media and Jellyfin's data. Snug Harbor only reads Time Machine's
// settings; it never changes them.
type TimeMachine struct {
	State        string     `json:"state"`
	LatestBackup *time.Time `json:"latest_backup"`
	// Excluded lists the folders Time Machine skips.
	Excluded  []string  `json:"excluded"`
	Message   string    `json:"message"`
	CheckedAt time.Time `json:"checked_at"`
}

type tmCache struct {
	at    time.Time
	paths string
	tm    TimeMachine
}

var tmLatestRE = regexp.MustCompile(`(\d{4}-\d{2}-\d{2}-\d{6})`)

// TimeMachineStatus checks Time Machine, at most once an hour.
func (s *Service) TimeMachineStatus(ctx context.Context) TimeMachine {
	paths := []string{s.cfg.JellyfinDir()}
	if m, ok := s.MediaDir(); ok {
		paths = append([]string{m}, paths...)
	}
	key := strings.Join(paths, "\x00")
	s.mu.Lock()
	c := s.tm
	s.mu.Unlock()
	if c.paths == key && !c.at.IsZero() && s.now().Sub(c.at) < time.Hour {
		return c.tm
	}
	tm := s.checkTimeMachine(ctx, paths)
	s.mu.Lock()
	s.tm = tmCache{at: s.now(), paths: key, tm: tm}
	s.mu.Unlock()
	return tm
}

// CheckTimeMachine checks whether Time Machine backs up paths, without caching. Immich uses it for its photos.
func (s *Service) CheckTimeMachine(ctx context.Context, paths []string) TimeMachine {
	return s.checkTimeMachine(ctx, paths)
}

func (s *Service) checkTimeMachine(ctx context.Context, paths []string) TimeMachine {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tm := TimeMachine{State: TMUnknown, Excluded: []string{}, CheckedAt: s.now().UTC()}
	out, err := s.run(ctx, "/usr/bin/tmutil", "destinationinfo", "-X")
	if err != nil {
		tm.Message = "Snug Harbor couldn't read the Time Machine settings."
		return tm
	}
	if !bytes.Contains(out, []byte("<key>Destinations</key>")) {
		tm.State = TMNoDestination
		tm.Message = "Time Machine isn't set up, so your media and Jellyfin's data aren't backed up."
		return tm
	}
	for _, p := range paths {
		out, err := s.run(ctx, "/usr/bin/tmutil", "isexcluded", p)
		if err == nil && bytes.Contains(out, []byte("[Excluded]")) {
			tm.Excluded = append(tm.Excluded, p)
		}
	}
	if out, err := s.run(ctx, "/usr/bin/tmutil", "latestbackup"); err == nil {
		if m := tmLatestRE.Find(out); m != nil {
			if t, err := time.ParseInLocation("2006-01-02-150405", string(m), time.Local); err == nil {
				tm.LatestBackup = &t
			}
		}
	}
	switch {
	case len(tm.Excluded) > 0:
		tm.State = TMExcluded
		tm.Message = fmt.Sprintf("Time Machine skips %s. Remove it from the excluded items in System Settings › "+
			"General › Time Machine › Options.", strings.Join(tm.Excluded, " and "))
	case tm.LatestBackup == nil:
		tm.Message = "Snug Harbor couldn't tell when Time Machine last finished a backup."
	case s.now().Sub(*tm.LatestBackup) > tmStaleAfter:
		tm.State = TMStale
		tm.Message = fmt.Sprintf("Time Machine last finished a backup on %s.", tm.LatestBackup.Format("2 January 2006"))
	default:
		tm.State = TMOK
	}
	return tm
}

// checkBackups raises media_not_backed_up while Jellyfin is stocked and Time Machine isn't backing it up.
func (s *Service) checkBackups(ctx context.Context) {
	if s.alerts == nil {
		return
	}
	subj := model.Subject{ServiceID: ServiceID}
	s.mu.Lock()
	stocked := s.server != nil
	s.mu.Unlock()
	if !stocked {
		s.alerts.Resolve(ctx, AlertNotBackedUp, subj)
		return
	}
	tm := s.TimeMachineStatus(ctx)
	switch tm.State {
	case TMNoDestination, TMStale, TMExcluded:
		s.mu.Lock()
		due := s.now().Sub(s.lastAlert) >= time.Hour
		if due {
			s.lastAlert = s.now()
		}
		s.mu.Unlock()
		if due {
			s.alerts.Raise(ctx, AlertNotBackedUp, alerts.Warning, "Media isn't backed up", tm.Message, subj)
		}
	case TMOK:
		s.alerts.Resolve(ctx, AlertNotBackedUp, subj)
	}
}
