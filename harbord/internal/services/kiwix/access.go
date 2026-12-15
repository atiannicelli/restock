package kiwix

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// watchEvery is how often Watch checks that kiwix-serve can open the books it was given.
const watchEvery = 30 * time.Second

// Watch checks, while kiwix-serve runs, that it can open every book in library.xml, until ctx ends.
//
// kiwix-serve is a separate program from the daemon, so macOS decides on its own whether it may read an external
// drive (Full Disk Access). When it may not, kiwix-serve skips the book and answers 404 for it, while the daemon, which
// can read the file, reports the entry as ready. Watch turns that into an alert that says what to do.
func (s *Service) Watch(ctx context.Context) {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.CheckBooks(ctx)
		}
	}
}

// CheckBooks asks kiwix-serve for each book's main page and raises one alert per store entry whose books it won't
// open, or clears the alert once they open. It does nothing while kiwix-serve isn't running.
func (s *Service) CheckBooks(ctx context.Context) {
	if s.alerts == nil {
		return
	}
	switch s.proc.State() {
	case supervisor.Running:
	default:
		return
	}
	s.mu.Lock()
	books := slices.Clone(s.books)
	binary := ""
	if s.runtime != nil {
		binary = s.runtime.binary
	}
	s.mu.Unlock()

	failed := map[string][]*book{}
	for _, b := range books {
		if ctx.Err() != nil {
			return
		}
		if err := s.openable(ctx, b.id); err != nil {
			failed[b.storeID] = append(failed[b.storeID], b)
		}
	}

	s.mu.Lock()
	was := s.unopenable
	s.unopenable = map[string]bool{}
	for id := range failed {
		s.unopenable[id] = true
	}
	s.mu.Unlock()

	for id, bs := range failed {
		b := bs[0]
		title := b.info.Title
		if title == "" {
			title = b.id
		}
		more := ""
		if len(bs) > 1 {
			more = fmt.Sprintf(" and %d more books in this item", len(bs)-1)
		}
		msg := fmt.Sprintf("The library server can't open %s%s, so it answers \"not found\" for them. "+
			"This usually means macOS is blocking it from reading the drive. Open System Settings › Privacy & Security › "+
			"Full Disk Access, add %s, then restart the daemon.", title, more, accessTarget(binary))
		s.alerts.Raise(ctx, alerts.ServiceFailed, alerts.Warning, "The library can't open "+title, msg,
			model.Subject{StoreID: id, SupplyID: b.supplyID, ServiceID: ServiceID})
	}
	for id := range was {
		if failed[id] != nil {
			continue
		}
		s.alerts.Resolve(ctx, alerts.ServiceFailed, s.subjectFor(id, books))
	}
}

func accessTarget(binary string) string {
	if binary == "" {
		return "kiwix-serve"
	}
	return binary
}

// subjectFor rebuilds the alert subject of a store entry that has just recovered. Its books may have gone, so the
// supply id comes from the books at hand when there are any.
func (s *Service) subjectFor(storeID string, books []*book) model.Subject {
	sub := model.Subject{StoreID: storeID, ServiceID: ServiceID}
	for _, b := range books {
		if b.storeID == storeID {
			sub.SupplyID = b.supplyID
			break
		}
	}
	return sub
}

// openable reports whether kiwix-serve serves the book's main page.
func (s *Service) openable(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+RootPath+"/content/"+id+"/", nil)
	if err != nil {
		return err
	}
	resp, err := s.noRedir.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode == http.StatusOK || (resp.StatusCode >= 300 && resp.StatusCode < 400) {
		return nil
	}
	return fmt.Errorf("GET /content/%s/: %s", id, resp.Status)
}
