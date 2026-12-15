// Package kiwix serves stowed ZIM files with kiwix-serve: it keeps library.xml in step with the stores, supervises
// the kiwix-serve process and answers the portal's /library operations.
package kiwix

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// ServiceID is the manifest serve.service and admin ServiceId of the library.
const ServiceID = "kiwix"

// RootPath is the URL root kiwix-serve answers under, on its own port and through the gateway.
const RootPath = "/library"

// Options configure the library service.
type Options struct {
	Config     *config.Config
	Supervisor *supervisor.Supervisor
	// BaseURL is kiwix-serve's origin. By default, http://Config.KiwixAddr().
	BaseURL string
	// Stow returns current store entries, so books show updating and offline states. Optional.
	Stores func(ctx context.Context) ([]model.StoreEntry, error)
	Log    *slog.Logger
	// Alerts receives the alert for books kiwix-serve cannot open. Optional.
	Alerts alerts.Raiser
}

// Service is the kiwix core.Service: the kiwix-tools runtime entry and every book entry.
type Service struct {
	cfg     *config.Config
	proc    *supervisor.Process
	base    string
	client  *http.Client
	noRedir *http.Client
	stores  func(ctx context.Context) ([]model.StoreEntry, error)
	log     *slog.Logger
	alerts  alerts.Raiser

	mu      sync.Mutex
	runtime *runtimeEntry
	entries map[string]*bookEntry
	books   []*book
	byID    map[string]*book
	cache   map[string]cachedInfo
	// unopenable holds the store entries whose books kiwix-serve could not open at the last check.
	unopenable map[string]bool

	writeMu sync.Mutex
}

type runtimeEntry struct {
	storeID, dir, binary, version string
}

type bookEntry struct {
	storeID, dir string
	books        []*book
}

type cachedInfo struct {
	size  int64
	mtime time.Time
	info  *zimInfo
}

var _ core.Service = (*Service)(nil)

// New returns the library service and registers kiwix-serve with the supervisor.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.BaseURL == "" {
		o.BaseURL = "http://" + o.Config.KiwixAddr()
	}
	tr := &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second}
	s := &Service{
		cfg:     o.Config,
		base:    strings.TrimRight(o.BaseURL, "/"),
		client:  &http.Client{Transport: tr, Timeout: 30 * time.Second},
		noRedir: &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		stores:  o.Stores,
		log:     o.Log.With("service", ServiceID),
		alerts:  o.Alerts,
		entries: map[string]*bookEntry{},
		byID:    map[string]*book{},
		cache:   map[string]cachedInfo{},
	}
	s.proc = o.Supervisor.Register(supervisor.Info{
		ID: ServiceID, Title: "Library (kiwix-serve)", Phase: "mvp", Path: RootPath, Port: o.Config.KiwixPort,
	})
	s.proc.Want(false, "No books stowed")
	return s
}

// ID implements core.Service.
func (s *Service) ID() string { return ServiceID }

// Process returns the supervised kiwix-serve process.
func (s *Service) Process() *supervisor.Process { return s.proc }

func isRuntime(sv core.Served) bool {
	return sv.Item != nil && (sv.Item.Category == "runtime" || sv.Item.ID == "runtime-kiwix-tools")
}

// Activate implements core.Service. For the runtime it points the supervisor at the version's kiwix-serve; for a
// book entry it reads its ZIM files and rewrites library.xml, which kiwix-serve reloads without a restart.
func (s *Service) Activate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return errors.New("kiwix: activate without a store entry")
	}
	if isRuntime(sv) {
		bin, err := findBinary(sv.Dir, "kiwix-serve")
		if err != nil {
			return err
		}
		rt := &runtimeEntry{storeID: sv.Entry.ID, dir: sv.Dir, binary: s.signedCopy(bin), version: deref(sv.Entry.Version)}
		s.mu.Lock()
		s.runtime = rt
		s.mu.Unlock()
		s.proc.SetSpec(s.spec(rt), "")
		return nil
	}
	paths, err := zimFiles(sv.Dir, sv.Files)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return fmt.Errorf("kiwix: no ZIM files in %s: %w", sv.Dir, core.ErrFormat)
	}
	be := &bookEntry{storeID: sv.Entry.ID, dir: sv.Dir}
	for _, p := range paths {
		info, mtime, err := s.zimInfo(p)
		if err != nil {
			return fmt.Errorf("kiwix: %s: %w: %v", filepath.Base(p), core.ErrFormat, err)
		}
		be.books = append(be.books, &book{file: p, storeID: sv.Entry.ID, supplyID: sv.Entry.SupplyID, item: sv.Item, info: info, mtime: mtime})
	}
	s.mu.Lock()
	s.entries[sv.Entry.ID] = be
	s.mu.Unlock()
	return s.rebuild()
}

// Deactivate implements core.Service. It removes a book entry from library.xml, or stops kiwix-serve when the
// runtime goes. A Deactivate for a version that isn't the active one is ignored.
func (s *Service) Deactivate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return nil
	}
	if isRuntime(sv) {
		s.mu.Lock()
		rt := s.runtime
		if rt == nil || (sv.Dir != "" && rt.dir != sv.Dir) {
			s.mu.Unlock()
			return nil
		}
		s.runtime = nil
		s.mu.Unlock()
		s.proc.SetSpec(nil, "")
		return nil
	}
	s.mu.Lock()
	be, ok := s.entries[sv.Entry.ID]
	if !ok || (sv.Dir != "" && be.dir != sv.Dir) {
		s.mu.Unlock()
		return nil
	}
	delete(s.entries, sv.Entry.ID)
	s.mu.Unlock()
	return s.rebuild()
}

// Health implements core.Service. The runtime must run (`kiwix-serve --version`); a book must be served by
// kiwix-serve once it has reloaded library.xml. Books are only checked while kiwix-serve is meant to run.
func (s *Service) Health(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return errors.New("kiwix: health without a store entry")
	}
	if isRuntime(sv) {
		bin, err := findBinary(sv.Dir, "kiwix-serve")
		if err != nil {
			return err
		}
		vctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(vctx, bin, "--version").CombinedOutput(); err != nil {
			return fmt.Errorf("kiwix: %s --version: %v: %s", bin, err, strings.TrimSpace(string(out)))
		}
		if s.serving() {
			return s.waitRunning(ctx, 2*time.Minute)
		}
		return nil
	}
	s.mu.Lock()
	be := s.entries[sv.Entry.ID]
	var ids []string
	for _, b := range s.books {
		if b.storeID == sv.Entry.ID {
			ids = append(ids, b.id)
		}
	}
	s.mu.Unlock()
	if be == nil {
		return fmt.Errorf("kiwix: %s is not active", sv.Entry.ID)
	}
	for _, b := range be.books {
		if _, err := os.Stat(b.file); err != nil {
			return fmt.Errorf("kiwix: %w", err)
		}
	}
	switch s.proc.State() {
	case supervisor.Starting, supervisor.Running, supervisor.Unhealthy:
	default:
		return nil
	}
	if err := s.waitRunning(ctx, 2*time.Minute); err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.waitBook(ctx, id, 30*time.Second); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) serving() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.books) > 0
}

func (s *Service) waitRunning(ctx context.Context, d time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	if err := s.proc.WaitRunning(ctx); err != nil {
		return fmt.Errorf("kiwix: kiwix-serve: %w", err)
	}
	return nil
}

// waitBook polls the book's main page until kiwix-serve has picked it up from library.xml.
func (s *Service) waitBook(ctx context.Context, id string, d time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	var last error
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.base+RootPath+"/content/"+id+"/", nil)
		resp, err := s.noRedir.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK || (resp.StatusCode >= 300 && resp.StatusCode < 400) {
				return nil
			}
			err = fmt.Errorf("GET /content/%s/: %s", id, resp.Status)
		}
		last = err
		select {
		case <-ctx.Done():
			return fmt.Errorf("kiwix: book %s not served: %v", id, last)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *Service) spec(rt *runtimeEntry) *supervisor.Spec {
	return &supervisor.Spec{
		Binary: rt.binary,
		Args: []string{
			"--library", s.cfg.KiwixLibrary(),
			"--monitorLibrary",
			"--urlRootLocation", RootPath,
			"--nodatealiases",
			"--blockexternal",
			"--skipInvalid",
			fmt.Sprintf("--attachToProcess=%d", os.Getpid()),
			"--address", s.cfg.BindHost,
			"--port", fmt.Sprint(s.cfg.KiwixPort),
		},
		Dir:     s.cfg.KiwixDir(),
		Version: rt.version,
		Probe:   supervisor.HTTPProbe(nil, s.base+RootPath+"/catalog/v2/root.xml"),
	}
}

func (s *Service) linkDir() string { return filepath.Join(s.cfg.KiwixDir(), "books") }

// rebuild recomputes the served books from the active entries and rewrites library.xml.
func (s *Service) rebuild() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	var all []*book
	keys := make([]string, 0, len(s.entries))
	for k := range s.entries {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		all = append(all, s.entries[k].books...)
	}
	s.mu.Unlock()

	var books []*book
	for _, b := range all {
		if _, err := os.Stat(b.file); err == nil {
			cp := *b
			books = append(books, &cp)
		}
	}
	assignIDs(books)
	slices.SortStableFunc(books, func(a, b *book) int {
		return strings.Compare(strings.ToLower(a.info.Title+"\x00"+a.id), strings.ToLower(b.info.Title+"\x00"+b.id))
	})

	if err := syncLinks(s.linkDir(), books); err != nil {
		return fmt.Errorf("kiwix: links: %w", err)
	}
	data, err := libraryXML(books, s.linkDir())
	if err != nil {
		return err
	}
	if err := writeAtomic(s.cfg.KiwixLibrary(), data); err != nil {
		return fmt.Errorf("kiwix: library.xml: %w", err)
	}

	byID := map[string]*book{}
	for _, b := range books {
		byID[b.id] = b
	}
	s.mu.Lock()
	s.books, s.byID = books, byID
	entries := len(s.entries)
	s.mu.Unlock()

	s.proc.SetServing(entries)
	if len(books) > 0 {
		s.proc.Want(true, "")
	} else if entries > 0 {
		s.proc.Want(false, "Books are on an offline dock")
	} else {
		s.proc.Want(false, "No books stowed")
	}
	s.log.Info("library updated", "books", len(books), "entries", entries)
	return nil
}

// Refresh rechecks every book's file, for example after a dock is mounted or ejected, and rewrites library.xml.
func (s *Service) Refresh(ctx context.Context) error {
	return s.rebuild()
}

func (s *Service) zimInfo(path string) (*zimInfo, time.Time, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	s.mu.Lock()
	c, ok := s.cache[path]
	s.mu.Unlock()
	if ok && c.size == st.Size() && c.mtime.Equal(st.ModTime()) {
		return c.info, c.mtime, nil
	}
	info, err := readZIMInfo(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	s.mu.Lock()
	s.cache[path] = cachedInfo{size: st.Size(), mtime: st.ModTime(), info: info}
	s.mu.Unlock()
	return info, st.ModTime(), nil
}

// findBinary finds an executable named name under dir.
func findBinary(dir, name string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("kiwix: no runtime directory: %w", core.ErrFormat)
	}
	var found string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != name {
			return nil
		}
		st, err := os.Stat(p)
		if err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("kiwix: scan %s: %w", dir, err)
	}
	if found == "" {
		return "", fmt.Errorf("kiwix: %s not found in %s: %w", name, dir, core.ErrFormat)
	}
	return found, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
