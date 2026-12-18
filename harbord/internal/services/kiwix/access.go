package kiwix

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// watchInitial is the short delay before the first check after boot, and watchEvery is the steady-state interval.
// Checking kiwix-serve's in-memory OPDS catalog takes milliseconds and touches no ZIM files on disk.
const (
	watchInitial = 15 * time.Second
	watchEvery   = 5 * time.Minute
)

// Watch checks, while kiwix-serve runs, that it has loaded every book in library.xml, until ctx ends.
//
// kiwix-serve is a separate program from the daemon, so macOS decides on its own whether it may read an external
// drive (Full Disk Access). When it may not, kiwix-serve skips the book (--skipInvalid), omits it from its OPDS
// catalog, and answers 404 for it, while the daemon, which can read the file, reports the entry as ready. Watch turns
// that into an alert that says what to do.
func (s *Service) Watch(ctx context.Context) {
	first := time.NewTimer(watchInitial)
	defer first.Stop()
	select {
	case <-ctx.Done():
		return
	case <-first.C:
		s.CheckBooks(ctx)
	}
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

// CheckBooks asks kiwix-serve's in-memory OPDS catalog which books it has loaded and raises one alert per store entry
// whose books are missing (confirmed via HTTP 404), or clears the alert once they load. Timeouts or transient errors
// are ignored so a busy or restarting kiwix-serve never triggers false Full Disk Access alerts.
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
	if len(books) == 0 {
		return
	}

	loaded, err := s.loadedBooks(ctx)
	if err != nil {
		// kiwix-serve is busy, restarting or unreachable: don't misattribute that to Full Disk Access.
		return
	}

	failed := map[string][]*book{}
	for _, b := range books {
		if ctx.Err() != nil {
			return
		}
		if loaded[b.id] {
			continue
		}
		notFound, err := s.isNotFound(ctx, b.id)
		if err != nil {
			// Transient error while confirming: abort this pass rather than raising or clearing alerts on partial data.
			return
		}
		if notFound {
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

type opdsFeed struct {
	Entries []struct {
		Links []struct {
			Href string `xml:"href,attr"`
		} `xml:"link"`
	} `xml:"entry"`
}

// loadedBooks returns the set of book IDs kiwix-serve currently serves, from a single in-memory OPDS catalog call.
func (s *Service) loadedBooks(ctx context.Context) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+RootPath+"/catalog/v2/entries?count=-1", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("GET /catalog/v2/entries: %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	var feed opdsFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, fmt.Errorf("parse OPDS entries: %w", err)
	}
	prefix := RootPath + "/content/"
	loaded := make(map[string]bool, len(feed.Entries))
	for _, e := range feed.Entries {
		for _, l := range e.Links {
			if rest, ok := strings.CutPrefix(l.Href, prefix); ok {
				id, _, _ := strings.Cut(rest, "/")
				if id != "" {
					loaded[id] = true
				}
			}
		}
	}
	return loaded, nil
}

// isNotFound reports whether kiwix-serve explicitly answers 404 for the book's main page. Transport errors, timeouts
// and 5xx statuses return an error so the caller does not misreport them as Full Disk Access blocks.
func (s *Service) isNotFound(ctx context.Context, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+RootPath+"/content/"+id+"/", nil)
	if err != nil {
		return false, err
	}
	resp, err := s.noRedir.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return true, nil
	case resp.StatusCode == http.StatusOK || (resp.StatusCode >= 300 && resp.StatusCode < 400):
		return false, nil
	default:
		return false, fmt.Errorf("GET /content/%s/: %s", id, resp.Status)
	}
}
