package search

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Index serves queries over the open search.sqlite files, one per stocked region. Queries fan out to every open
// file and merge results by GERS id. Files can be swapped while queries run.
type Index struct {
	log    *slog.Logger
	mu     sync.RWMutex
	shards map[string]*shard
	list   []*shard
}

type shard struct {
	key       string
	path      string
	db        *sql.DB
	release   string
	region    model.Region
	cov       *Coverage
	counts    map[string]int64
	builtAt   time.Time
	addresses bool
}

// ShardInfo describes one open search.sqlite.
type ShardInfo struct {
	Key     string           `json:"key"`
	Path    string           `json:"path"`
	Release string           `json:"release"`
	Region  model.Region     `json:"region"`
	Counts  map[string]int64 `json:"counts"`
	BuiltAt time.Time        `json:"built_at"`
}

// NewIndex returns an empty index.
func NewIndex(log *slog.Logger) *Index {
	if log == nil {
		log = slog.Default()
	}
	return &Index{log: log, shards: map[string]*shard{}}
}

// Open opens the search.sqlite at path under key (normally the stock entry id), replacing any file already open
// under that key without interrupting queries.
func (ix *Index) Open(key, path string) error {
	s, err := openShard(key, path)
	if err != nil {
		return err
	}
	ix.mu.Lock()
	old := ix.shards[key]
	ix.shards[key] = s
	ix.rebuild()
	ix.mu.Unlock()
	if old != nil {
		old.db.Close()
	}
	ix.log.Info("search index open", "key", key, "path", path, "release", s.release, "counts", s.counts)
	return nil
}

// Swap is Open: it replaces the file open under key.
func (ix *Index) Swap(key, path string) error { return ix.Open(key, path) }

// Close closes the file open under key, if any.
func (ix *Index) Close(key string) error {
	ix.mu.Lock()
	old := ix.shards[key]
	delete(ix.shards, key)
	ix.rebuild()
	ix.mu.Unlock()
	if old == nil {
		return nil
	}
	return old.db.Close()
}

// CloseAll closes every open file.
func (ix *Index) CloseAll() error {
	ix.mu.Lock()
	old := ix.list
	ix.shards = map[string]*shard{}
	ix.list = nil
	ix.mu.Unlock()
	var errs []error
	for _, s := range old {
		errs = append(errs, s.db.Close())
	}
	return errors.Join(errs...)
}

func (ix *Index) rebuild() {
	ix.list = ix.list[:0:0]
	for _, s := range ix.shards {
		ix.list = append(ix.list, s)
	}
	slices.SortFunc(ix.list, func(a, b *shard) int {
		if c := b.builtAt.Compare(a.builtAt); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
}

// Shards describes the open files, newest build first.
func (ix *Index) Shards() []ShardInfo {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]ShardInfo, 0, len(ix.list))
	for _, s := range ix.list {
		out = append(out, ShardInfo{Key: s.key, Path: s.path, Release: s.release, Region: s.region, Counts: s.counts, BuiltAt: s.builtAt})
	}
	return out
}

// Available reports whether any index is open.
func (ix *Index) Available() bool {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return len(ix.list) > 0
}

// HasAddresses reports whether an open index has addresses.
func (ix *Index) HasAddresses() bool {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	for _, s := range ix.list {
		if s.addresses {
			return true
		}
	}
	return false
}

// Covers reports whether a point is inside a stocked region.
func (ix *Index) Covers(lat, lon float64) bool {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return covers(ix.list, lat, lon)
}

func covers(list []*shard, lat, lon float64) bool {
	for _, s := range list {
		if s.cov.Contains(lon, lat) {
			return true
		}
	}
	return false
}

// Ping runs a trivial query on the file open under key.
func (ix *Index) Ping(ctx context.Context, key string) error {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	s := ix.shards[key]
	if s == nil {
		return ErrNoIndex
	}
	var n int
	return s.db.QueryRowContext(ctx, `SELECT count(*) FROM meta`).Scan(&n)
}

// read runs fn with the open shards, holding them open until it returns.
func (ix *Index) read(fn func([]*shard) error) error {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	if len(ix.list) == 0 {
		return ErrNoIndex
	}
	return fn(ix.list)
}

// OpenReadOnly opens a search.sqlite read-only and immutable.
func OpenReadOnly(path string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite3", "file:"+u.EscapedPath()+"?"+u.RawQuery)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	return db, nil
}

func openShard(key, path string) (*shard, error) {
	db, err := OpenReadOnly(path)
	if err != nil {
		return nil, err
	}
	s := &shard{key: key, path: path, db: db}
	if err := s.load(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open search index %s: %w", path, err)
	}
	return s, nil
}

func (s *shard) load() error {
	meta, err := ReadMeta(context.Background(), s.db)
	if err != nil {
		return err
	}
	if meta[MetaSchemaVersion] != strconv.Itoa(SchemaVersion) {
		return fmt.Errorf("unsupported schema version %q", meta[MetaSchemaVersion])
	}
	s.release = meta[MetaRelease]
	if err := json.Unmarshal([]byte(meta[MetaRegion]), &s.region); err != nil {
		return fmt.Errorf("meta region: %w", err)
	}
	if s.cov, err = NewCoverage(&s.region); err != nil {
		return fmt.Errorf("meta region: %w", err)
	}
	s.counts = map[string]int64{}
	if c := meta[MetaCounts]; c != "" {
		if err := json.Unmarshal([]byte(c), &s.counts); err != nil {
			return fmt.Errorf("meta counts: %w", err)
		}
	}
	s.builtAt, _ = time.Parse(time.RFC3339, meta[MetaBuiltAt])
	s.addresses = s.counts["addresses"] > 0
	return nil
}

// ReadMeta reads a search.sqlite's meta table.
func ReadMeta(ctx context.Context, db *sql.DB) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM meta`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		m[k] = v
	}
	return m, rows.Err()
}

// VerifyFile checks a search.sqlite: SQLite integrity, the required tables, a supported schema version and a usable
// region. It returns the row counts recorded in the meta table.
func VerifyFile(ctx context.Context, path string) (map[string]int64, error) {
	db, err := OpenReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return nil, fmt.Errorf("verify %s: %w", path, err)
	}
	if res != "ok" {
		return nil, fmt.Errorf("verify %s: integrity check: %s", path, res)
	}
	for _, t := range RequiredTables {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = ?`, t).Scan(&n); err != nil {
			return nil, fmt.Errorf("verify %s: %w", path, err)
		}
		if n == 0 {
			return nil, fmt.Errorf("verify %s: missing table %s", path, t)
		}
	}
	s := &shard{path: path, db: db}
	if err := s.load(); err != nil {
		return nil, fmt.Errorf("verify %s: %w", path, err)
	}
	for _, t := range []string{"places", "addresses", "divisions"} {
		var n int64
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+t).Scan(&n); err != nil {
			return nil, fmt.Errorf("verify %s: %w", path, err)
		}
		if n != s.counts[t] {
			return nil, fmt.Errorf("verify %s: %s has %d rows, meta says %d", path, t, n, s.counts[t])
		}
	}
	return s.counts, nil
}
