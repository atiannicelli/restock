// Package kolibri implements the kolibri-channel adapter and kolibri-studio size resolver: public Kolibri Studio
// channels downloaded as a local Kolibri content directory (content/databases/<id>.sqlite3 and
// content/storage/<a>/<b>/<md5>.<ext>), ready for Kolibri to serve directly without internet access.
package kolibri

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Name is the adapter name in the manifest.
const Name = "kolibri-channel"

// ResolverName is the size resolver name in the manifest.
const ResolverName = "kolibri-studio"

// DefaultStudioURL is Kolibri Studio.
const DefaultStudioURL = "https://studio.learningequality.org"

const (
	outDir        = "out"
	verifiedFile  = "verified.json"
	fetchWorkers  = 4
	flushInterval = 50
)

// Config is $defs/config-kolibri-channel.
type Config struct {
	StudioURL string `json:"studio_url,omitempty"`
	ChannelID string `json:"channel_id"`
}

var (
	hexIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	extRe   = regexp.MustCompile(`^[0-9a-zA-Z_-]+$`)
)

func decode(req core.Request) (*Config, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, err
	}
	if c.StudioURL == "" {
		c.StudioURL = DefaultStudioURL
	}
	c.StudioURL = strings.TrimRight(c.StudioURL, "/")
	c.ChannelID = strings.ToLower(strings.TrimSpace(c.ChannelID))
	if !hexIDRe.MatchString(c.ChannelID) {
		return nil, fmt.Errorf("%s: invalid channel_id %q", Name, c.ChannelID)
	}
	return &c, nil
}

type studioChannel struct {
	ID                 string  `json:"id"`
	Name               string  `json:"name"`
	Version            int     `json:"version"`
	PublishedSize      float64 `json:"published_size"`
	TotalResourceCount int     `json:"total_resource_count"`
	LastPublished      string  `json:"last_published"`
}

type localFile struct {
	id       string
	ext      string
	fileSize int64
}

func (f localFile) relPath() string {
	return fmt.Sprintf("content/storage/%c/%c/%s.%s", f.id[0], f.id[1], f.id, f.ext)
}

func (f localFile) url(studioURL string) string {
	return fmt.Sprintf("%s/content/storage/%c/%c/%s.%s", studioURL, f.id[0], f.id[1], f.id, f.ext)
}

func dbRelPath(channelID string) string {
	return fmt.Sprintf("content/databases/%s.sqlite3", channelID)
}

func dbURL(studioURL, channelID string) string {
	return fmt.Sprintf("%s/content/databases/%s.sqlite3", studioURL, channelID)
}

// Adapter is the kolibri-channel adapter.
type Adapter struct{}

func (Adapter) Name() string { return Name }

// Check queries Kolibri Studio's public channel lookup API for the channel's latest published version and total size.
// It keeps Version.Files to the channel database alone (a channel can hold tens of thousands of content files) and
// records published_size in Meta so kolibri-studio sizing is fast and exact.
func (Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, err := decode(req)
	if err != nil {
		return nil, err
	}
	lookupURL := fmt.Sprintf("%s/api/public/v1/channels/lookup/%s", c.StudioURL, url.PathEscape(c.ChannelID))
	body, _, err := download.Get(ctx, env.HTTP, lookupURL, nil, 8<<20)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", Name, c.ChannelID, err)
	}
	var chans []studioChannel
	if err := json.Unmarshal(body, &chans); err != nil {
		return nil, fmt.Errorf("%s: %w: lookup response: %v", Name, core.ErrFormat, err)
	}
	var ch *studioChannel
	for i := range chans {
		if strings.EqualFold(chans[i].ID, c.ChannelID) {
			ch = &chans[i]
			break
		}
	}
	if ch == nil {
		return nil, fmt.Errorf("%s: %w: channel %s", Name, core.ErrNotFound, c.ChannelID)
	}
	if ch.Version <= 0 {
		return nil, fmt.Errorf("%s: %w: channel %s has invalid version %d", Name, core.ErrFormat, c.ChannelID, ch.Version)
	}
	if math.IsNaN(ch.PublishedSize) || math.IsInf(ch.PublishedSize, 0) || ch.PublishedSize < 0 {
		return nil, fmt.Errorf("%s: %w: channel %s has invalid published_size %v", Name, core.ErrFormat, c.ChannelID, ch.PublishedSize)
	}

	var dbBytes int64 = -1
	if info, err := download.Probe(ctx, env.HTTP, dbURL(c.StudioURL, c.ChannelID)); err == nil && info.Bytes >= 0 {
		dbBytes = info.Bytes
	} else if err != nil && (errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrOffline)) {
		return nil, fmt.Errorf("%s: %s database: %w", Name, c.ChannelID, err)
	}

	var pub *time.Time
	if ch.LastPublished != "" {
		if t, err := time.Parse(time.RFC3339Nano, ch.LastPublished); err == nil {
			u := t.UTC()
			pub = &u
		} else if t, err := time.Parse(time.RFC3339, ch.LastPublished); err == nil {
			u := t.UTC()
			pub = &u
		}
	}

	pubSize := int64(math.Round(ch.PublishedSize))
	return &core.Version{
		ID:          fmt.Sprintf("v%d", ch.Version),
		PublishedAt: pub,
		Files: []core.RemoteFile{{
			Name:  dbRelPath(c.ChannelID),
			URL:   dbURL(c.StudioURL, c.ChannelID),
			Bytes: dbBytes,
		}},
		Meta: map[string]any{
			"channel_id":     c.ChannelID,
			"version":        ch.Version,
			"name":           ch.Name,
			"published_size": pubSize,
			"db_bytes":       dbBytes,
			"resource_count": ch.TotalResourceCount,
		},
	}, nil
}

type verifiedEntry struct {
	Bytes   int64     `json:"bytes"`
	ModTime time.Time `json:"mod_time"`
	MD5     string    `json:"md5"`
}

func loadVerified(staging string) map[string]verifiedEntry {
	m := map[string]verifiedEntry{}
	if b, err := os.ReadFile(filepath.Join(staging, verifiedFile)); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func saveVerified(staging string, m map[string]verifiedEntry) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := filepath.Join(staging, "."+verifiedFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(staging, verifiedFile))
}

func openChannelDB(path string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	return sql.Open("sqlite3", "file:"+u.EscapedPath()+"?"+u.RawQuery)
}

func readChannelFiles(ctx context.Context, dbPath, channelID string, checkIntegrity bool) ([]localFile, error) {
	db, err := openChannelDB(dbPath)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: open channel db: %v", Name, core.ErrFormat, err)
	}
	defer db.Close()

	if checkIntegrity {
		var res string
		if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&res); err != nil || res != "ok" {
			return nil, fmt.Errorf("%s: %w: channel db integrity check: %s %v", Name, core.ErrFormat, res, err)
		}
	}

	var metaID string
	if err := db.QueryRowContext(ctx, "SELECT id FROM content_channelmetadata LIMIT 1").Scan(&metaID); err != nil {
		return nil, fmt.Errorf("%s: %w: channel metadata: %v", Name, core.ErrFormat, err)
	}
	if !strings.EqualFold(metaID, channelID) {
		return nil, fmt.Errorf("%s: %w: channel db id is %q, want %q", Name, core.ErrFormat, metaID, channelID)
	}

	rows, err := db.QueryContext(ctx, "SELECT id, extension, file_size FROM content_localfile ORDER BY id, extension")
	if err != nil {
		return nil, fmt.Errorf("%s: %w: read content_localfile: %v", Name, core.ErrFormat, err)
	}
	defer rows.Close()

	var files []localFile
	for rows.Next() {
		var f localFile
		if err := rows.Scan(&f.id, &f.ext, &f.fileSize); err != nil {
			return nil, fmt.Errorf("%s: %w: scan content_localfile: %v", Name, core.ErrFormat, err)
		}
		f.id = strings.ToLower(strings.TrimSpace(f.id))
		f.ext = strings.TrimSpace(f.ext)
		if !hexIDRe.MatchString(f.id) || !extRe.MatchString(f.ext) || f.fileSize < 0 {
			return nil, fmt.Errorf("%s: %w: invalid localfile row (%q, %q, %d)", Name, core.ErrFormat, f.id, f.ext, f.fileSize)
		}
		files = append(files, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w: iterate content_localfile: %v", Name, core.ErrFormat, err)
	}
	return files, nil
}

// Fetch downloads the channel's SQLite database and then every content file it lists into staging/out/content/,
// resuming partial downloads and verifying each content file's MD5 digest on the fly.
func (Adapter) Fetch(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	c, err := decode(req)
	if err != nil {
		return err
	}
	out := filepath.Join(staging, outDir)
	dbRel := dbRelPath(c.ChannelID)
	dbDest, err := fileset.SafeJoin(out, dbRel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dbDest), 0o755); err != nil {
		return err
	}

	d := download.New(env)
	dbRemote := core.RemoteFile{Name: dbRel, URL: dbURL(c.StudioURL, c.ChannelID), Bytes: -1}
	if v != nil && len(v.Files) > 0 && v.Files[0].Name == dbRel {
		dbRemote = v.Files[0]
	}
	if p != nil {
		p(0, -1, dbRel)
	}
	dbRes, err := d.Download(ctx, dbRemote, dbDest, nil)
	if err != nil {
		return fmt.Errorf("%s: %s: %w", Name, dbRel, err)
	}

	files, err := readChannelFiles(ctx, dbDest, c.ChannelID, false)
	if err != nil {
		return err
	}
	total := dbRes.Bytes
	for _, f := range files {
		total += f.fileSize
	}

	verified := loadVerified(staging)
	var (
		verMu   sync.Mutex
		progMu  sync.Mutex
		dirty   int
		done    atomic.Int64
		firstMu sync.Mutex
		first   error
	)
	report := func(cur int64, msg string) {
		if p == nil {
			return
		}
		progMu.Lock()
		p(cur, total, msg)
		progMu.Unlock()
	}
	done.Store(dbRes.Bytes)
	report(dbRes.Bytes, dbRel)

	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan localFile)
	workers := fetchWorkers
	if len(files) < workers {
		workers = len(files)
	}
	if workers < 1 {
		workers = 1
	}

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				if workCtx.Err() != nil {
					return
				}
				rel := f.relPath()
				dest, err := fileset.SafeJoin(out, rel)
				if err != nil {
					recordErr(&firstMu, &first, cancel, err)
					return
				}
				verMu.Lock()
				ve, ok := verified[rel]
				verMu.Unlock()
				if ok && strings.EqualFold(ve.MD5, f.id) {
					if st, serr := os.Stat(dest); serr == nil && st.Size() == f.fileSize && st.ModTime().Equal(ve.ModTime) {
						n := done.Add(f.fileSize)
						report(n, rel)
						continue
					}
				}
				if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
					recordErr(&firstMu, &first, cancel, err)
					return
				}
				rf := core.RemoteFile{
					Name:     rel,
					URL:      f.url(c.StudioURL),
					Bytes:    f.fileSize,
					Checksum: &core.Checksum{Algorithm: "md5", Value: f.id},
				}
				var lastReported int64
				var fp core.Progress
				if p != nil {
					fp = func(n, _ int64, _ string) {
						delta := n - lastReported
						if delta > 0 {
							lastReported = n
							cur := done.Add(delta)
							report(cur, rel)
						}
					}
				}
				res, err := d.Download(workCtx, rf, dest, fp)
				if err != nil {
					if lastReported > 0 {
						done.Add(-lastReported)
					}
					recordErr(&firstMu, &first, cancel, fmt.Errorf("%s: %w", rel, err))
					return
				}
				if rem := res.Bytes - lastReported; rem > 0 {
					cur := done.Add(rem)
					report(cur, rel)
				}
				if st, serr := os.Stat(dest); serr == nil && res.Hashes["md5"] != "" {
					verMu.Lock()
					verified[rel] = verifiedEntry{Bytes: st.Size(), ModTime: st.ModTime(), MD5: res.Hashes["md5"]}
					dirty++
					if dirty >= flushInterval {
						_ = saveVerified(staging, verified)
						dirty = 0
					}
					verMu.Unlock()
				}
			}
		}()
	}

send:
	for _, f := range files {
		select {
		case <-workCtx.Done():
			break send
		case jobs <- f:
		}
	}
	close(jobs)
	wg.Wait()

	verMu.Lock()
	if dirty > 0 {
		_ = saveVerified(staging, verified)
	}
	verMu.Unlock()

	if first != nil {
		return first
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if p != nil {
		p(done.Load(), total, "")
	}
	return nil
}

func recordErr(mu *sync.Mutex, dst *error, cancel context.CancelFunc, err error) {
	mu.Lock()
	if *dst == nil {
		*dst = err
		cancel()
	}
	mu.Unlock()
}

// Verify checks that the channel SQLite database passes integrity checks and every content file it lists is present
// with its expected size and MD5 digest. Files already verified during Fetch are not hashed again.
func (Adapter) Verify(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string) error {
	c, err := decode(req)
	if err != nil {
		return err
	}
	out := filepath.Join(staging, outDir)
	dbDest, err := fileset.SafeJoin(out, dbRelPath(c.ChannelID))
	if err != nil {
		return err
	}
	if _, err := os.Stat(dbDest); err != nil {
		return fmt.Errorf("%w: %s is missing", core.ErrFormat, dbRelPath(c.ChannelID))
	}
	files, err := readChannelFiles(ctx, dbDest, c.ChannelID, true)
	if err != nil {
		return err
	}
	verified := loadVerified(staging)
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := f.relPath()
		dest, err := fileset.SafeJoin(out, rel)
		if err != nil {
			return err
		}
		st, err := os.Stat(dest)
		if err != nil {
			return fmt.Errorf("%w: %s is missing", core.ErrFormat, rel)
		}
		if st.Size() != f.fileSize {
			return fmt.Errorf("%w: %s is %d bytes, want %d", core.ErrChecksum, rel, st.Size(), f.fileSize)
		}
		if ve, ok := verified[rel]; ok && ve.Bytes == st.Size() && ve.ModTime.Equal(st.ModTime()) && ve.MD5 != "" {
			if !strings.EqualFold(ve.MD5, f.id) {
				return fmt.Errorf("%w: %s md5 is %s, want %s", core.ErrChecksum, rel, ve.MD5, f.id)
			}
			continue
		}
		rf := core.RemoteFile{
			Name:     rel,
			Bytes:    f.fileSize,
			Checksum: &core.Checksum{Algorithm: "md5", Value: f.id},
		}
		if err := download.VerifyFile(ctx, dest, rf); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
	}
	return nil
}

// Build cleans up the fetch verification cache. staging/out already holds the Kolibri content directory layout.
func (Adapter) Build(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	_ = os.Remove(filepath.Join(staging, verifiedFile))
	return nil
}

// StudioResolver is the kolibri-studio size resolver: exact published_size reported by Kolibri Studio's channel
// lookup API, plus the channel database size when known.
type StudioResolver struct{}

func (StudioResolver) Name() string { return ResolverName }

func (StudioResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	if v == nil || v.Meta == nil {
		var err error
		v, err = Adapter{}.Check(ctx, env, req)
		if err != nil {
			return nil, err
		}
	}
	pubSize, ok := metaInt64(v.Meta, "published_size")
	if !ok || pubSize < 0 {
		var err error
		v, err = Adapter{}.Check(ctx, env, req)
		if err != nil {
			return nil, err
		}
		pubSize, ok = metaInt64(v.Meta, "published_size")
		if !ok || pubSize < 0 {
			return nil, fmt.Errorf("%s: %w: missing published_size", ResolverName, core.ErrFormat)
		}
	}
	total := pubSize
	var files []model.SizeFile
	if len(v.Files) > 0 {
		dbBytes, _ := metaInt64(v.Meta, "db_bytes")
		if dbBytes > 0 {
			total += dbBytes
			files = append(files, model.SizeFile{Name: v.Files[0].Name, Bytes: dbBytes, URL: v.Files[0].URL})
		}
	}
	return &core.Size{DownloadBytes: total, Accuracy: "exact", Files: files}, nil
}

func metaInt64(m map[string]any, key string) (int64, bool) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, false
	}
	switch n := raw.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return int64(math.Round(n)), true
	case json.Number:
		v, err := n.Int64()
		return v, err == nil
	default:
		return 0, false
	}
}
