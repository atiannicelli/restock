// Package download fetches remote files to disk: resumable, retried across mirrors, bandwidth-limited and verified
// while streaming.
package download

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"lukechampine.com/blake3"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

// Downloader fetches files. The zero value is not usable; use New.
type Downloader struct {
	Client  *http.Client
	Limiter *Limiter
	Log     *slog.Logger
	// Retries is how many rounds over all sources are retried after the first, without progress in between.
	Retries   int
	BaseDelay time.Duration
	MaxDelay  time.Duration
	// MaxRetryAfter caps how long a server's Retry-After can make us wait.
	MaxRetryAfter    time.Duration
	ProgressInterval time.Duration
}

// New returns a downloader using env's client and the shared limiter set to env's bandwidth limit.
func New(env *core.Env) *Downloader {
	d := &Downloader{
		Client:           http.DefaultClient,
		Limiter:          Shared,
		Log:              slog.Default(),
		Retries:          5,
		BaseDelay:        time.Second,
		MaxDelay:         2 * time.Minute,
		MaxRetryAfter:    15 * time.Minute,
		ProgressInterval: 500 * time.Millisecond,
	}
	if env != nil {
		if env.HTTP != nil {
			d.Client = env.HTTP
		}
		if env.Log != nil {
			d.Log = env.Log
		}
		if Shared.Limit() != env.BandwidthLimit {
			Shared.SetLimit(env.BandwidthLimit)
		}
	}
	return d
}

// Result describes a finished download.
type Result struct {
	Path  string
	URL   string
	Bytes int64
	// Hashes maps algorithm to lower-case hex digest; sha256 is always present.
	Hashes       map[string]string
	ETag         string
	LastModified string
}

type partMeta struct {
	URL          string `json:"url"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
}

// NewHash returns a hash for a checksum algorithm name.
func NewHash(algorithm string) (hash.Hash, error) {
	switch strings.ToLower(algorithm) {
	case "sha256", "sha-256", "":
		return sha256.New(), nil
	case "sha1", "sha-1":
		return sha1.New(), nil
	case "md5":
		return md5.New(), nil
	case "blake3":
		return blake3.New(32, nil), nil
	}
	return nil, fmt.Errorf("unsupported checksum algorithm %q", algorithm)
}

// NormalizeAlgorithm maps algorithm spellings (sha-256, SHA256) to the manifest's names.
func NormalizeAlgorithm(a string) string {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "sha-256", "sha256", "":
		return "sha256"
	case "sha-1", "sha1":
		return "sha1"
	}
	return strings.ToLower(strings.TrimSpace(a))
}

type hashSet map[string]hash.Hash

func newHashSet(f core.RemoteFile) (hashSet, error) {
	hs := hashSet{"sha256": sha256.New()}
	if f.Checksum != nil {
		alg := NormalizeAlgorithm(f.Checksum.Algorithm)
		if _, ok := hs[alg]; !ok {
			h, err := NewHash(alg)
			if err != nil {
				return nil, err
			}
			hs[alg] = h
		}
	}
	return hs, nil
}

func (hs hashSet) Write(p []byte) (int, error) {
	for _, h := range hs {
		h.Write(p)
	}
	return len(p), nil
}

func (hs hashSet) reset() {
	for _, h := range hs {
		h.Reset()
	}
}

func (hs hashSet) sums() map[string]string {
	m := make(map[string]string, len(hs))
	for k, h := range hs {
		m[k] = hex.EncodeToString(h.Sum(nil))
	}
	return m
}

// HashFile hashes path with the given algorithm.
func HashFile(ctx context.Context, path, algorithm string) (string, error) {
	h, err := NewHash(algorithm)
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := copyCtx(ctx, h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyFile checks path's size and checksum against f, returning a wrapped core.ErrChecksum on mismatch.
func VerifyFile(ctx context.Context, path string, f core.RemoteFile) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if f.Bytes >= 0 && st.Size() != f.Bytes {
		return fmt.Errorf("%w: %s is %d bytes, expected %d", core.ErrChecksum, f.Name, st.Size(), f.Bytes)
	}
	if f.Checksum == nil || f.Checksum.Value == "" {
		return nil
	}
	sum, err := HashFile(ctx, path, f.Checksum.Algorithm)
	if err != nil {
		return err
	}
	if !strings.EqualFold(sum, f.Checksum.Value) {
		return fmt.Errorf("%w: %s %s is %s, expected %s", core.ErrChecksum, f.Name, NormalizeAlgorithm(f.Checksum.Algorithm), sum, f.Checksum.Value)
	}
	return nil
}

func copyCtx(ctx context.Context, w io.Writer, r io.Reader) (int64, error) {
	buf := make([]byte, 256<<10)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		m, err := r.Read(buf)
		if m > 0 {
			if _, werr := w.Write(buf[:m]); werr != nil {
				return n, werr
			}
			n += int64(m)
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// Download fetches f to dest. It resumes dest+".part" when possible, tries f.URL then f.Mirrors, retries temporary
// failures with backoff and renames into place only after the size and checksum match.
func (d *Downloader) Download(ctx context.Context, f core.RemoteFile, dest string, p core.Progress) (*Result, error) {
	var sources []string
	for _, u := range append([]string{f.URL}, f.Mirrors...) {
		if u != "" {
			sources = append(sources, u)
		}
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("download %s: no URL", f.Name)
	}
	if f.Checksum != nil {
		if _, err := NewHash(f.Checksum.Algorithm); err != nil {
			return nil, err
		}
	}
	if res, ok := d.existing(ctx, f, dest); ok {
		return res, nil
	}
	st := &state{d: d, f: f, part: dest + ".part", p: p}
	st.metaPath = st.part + ".meta"
	hs, err := newHashSet(f)
	if err != nil {
		return nil, err
	}
	st.hs = hs
	if err := st.load(ctx); err != nil {
		return nil, err
	}
	restarted := false
	for {
		res, err := st.run(ctx, sources)
		if err == nil {
			var sums map[string]string
			sums, err = st.finish(dest)
			if err == nil {
				res.Path = dest
				res.Hashes = sums
				return res, nil
			}
		}
		if errors.Is(err, core.ErrChecksum) && st.resumed && !restarted {
			d.Log.Warn("download: resumed file failed verification, restarting", "file", f.Name, "err", err)
			restarted = true
			if rerr := st.truncate(); rerr != nil {
				return nil, rerr
			}
			continue
		}
		if errors.Is(err, core.ErrChecksum) {
			os.Remove(st.part)
			os.Remove(st.metaPath)
		}
		return nil, err
	}
}

// existing accepts a dest that is already complete.
func (d *Downloader) existing(ctx context.Context, f core.RemoteFile, dest string) (*Result, bool) {
	info, err := os.Stat(dest)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	if f.Bytes < 0 && (f.Checksum == nil || f.Checksum.Value == "") {
		return nil, false
	}
	if err := VerifyFile(ctx, dest, f); err != nil {
		return nil, false
	}
	sum, err := HashFile(ctx, dest, "sha256")
	if err != nil {
		return nil, false
	}
	hashes := map[string]string{"sha256": sum}
	if f.Checksum != nil {
		hashes[NormalizeAlgorithm(f.Checksum.Algorithm)] = strings.ToLower(f.Checksum.Value)
	}
	return &Result{Path: dest, Bytes: info.Size(), Hashes: hashes}, true
}

type state struct {
	d        *Downloader
	f        core.RemoteFile
	part     string
	metaPath string
	p        core.Progress
	hs       hashSet
	offset   int64
	total    int64
	meta     partMeta
	resumed  bool
	lastProg time.Time
}

// load re-hashes an existing .part so a resumed download's checksum covers every byte.
func (s *state) load(ctx context.Context) error {
	s.total = s.f.Bytes
	fi, err := os.Stat(s.part)
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(s.metaPath)
	if err != nil || json.Unmarshal(b, &s.meta) != nil || (s.f.Bytes >= 0 && fi.Size() > s.f.Bytes) {
		return s.truncate()
	}
	fh, err := os.Open(s.part)
	if err != nil {
		return s.truncate()
	}
	defer fh.Close()
	n, err := copyCtx(ctx, s.hs, fh)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return s.truncate()
	}
	s.offset = n
	s.resumed = n > 0
	return nil
}

func (s *state) truncate() error {
	s.hs.reset()
	s.offset = 0
	s.resumed = false
	s.meta = partMeta{}
	os.Remove(s.metaPath)
	if err := os.Remove(s.part); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s *state) saveMeta() {
	b, _ := json.Marshal(s.meta)
	_ = os.WriteFile(s.metaPath, b, 0o644)
}

func (s *state) run(ctx context.Context, sources []string) (*Result, error) {
	d := s.d
	round := 0
	for {
		var lastErr error
		notFound, permanent := 0, 0
		start := s.offset
		for _, src := range sources {
			res, err := s.attempt(ctx, src)
			if err == nil {
				return res, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, core.ErrOffline) || errors.Is(err, core.ErrChecksum) {
				return nil, err
			}
			d.Log.Debug("download: attempt failed", "file", s.f.Name, "url", redact(src), "err", err)
			lastErr = err
			switch {
			case errors.Is(err, core.ErrNotFound):
				notFound++
				permanent++
			case !Retryable(err):
				permanent++
			}
		}
		if notFound == len(sources) {
			return nil, fmt.Errorf("download %s: %w", s.f.Name, lastErr)
		}
		if permanent == len(sources) {
			return nil, fmt.Errorf("download %s: %w", s.f.Name, lastErr)
		}
		if s.offset > start {
			round = 0
		} else {
			round++
		}
		if round > d.Retries {
			return nil, fmt.Errorf("download %s: giving up after %d retries: %w", s.f.Name, d.Retries, lastErr)
		}
		wait := backoff(round, d.BaseDelay, d.MaxDelay)
		if ra := retryAfter(lastErr); ra > 0 {
			if ra > d.MaxRetryAfter {
				return nil, fmt.Errorf("download %s: server asked to retry in %s: %w", s.f.Name, ra.Round(time.Second), lastErr)
			}
			wait = max(wait, ra)
		}
		d.Log.Info("download: retrying", "file", s.f.Name, "in", wait.Round(time.Millisecond), "err", lastErr)
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// attempt makes one request to src and streams it into the .part file.
func (s *state) attempt(ctx context.Context, src string) (*Result, error) {
	if s.offset > 0 && s.meta.URL != src && s.f.Checksum == nil {
		if err := s.truncate(); err != nil {
			return nil, err
		}
	}
	if s.total >= 0 && s.offset == s.total && s.offset > 0 {
		return s.result(src), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return nil, err
	}
	// Ask for the bytes as stored: a transparently decompressed body would not match the size or checksum.
	req.Header.Set("Accept-Encoding", "identity")
	if s.offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", s.offset))
		if s.meta.URL == src {
			if s.meta.ETag != "" && !strings.HasPrefix(s.meta.ETag, "W/") {
				req.Header.Set("If-Range", s.meta.ETag)
			} else if s.meta.LastModified != "" {
				req.Header.Set("If-Range", s.meta.LastModified)
			}
		}
	}
	resp, err := s.d.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || (start != s.offset && start != 0) {
			if err := s.truncate(); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%w: unexpected Content-Range %q", errShort, resp.Header.Get("Content-Range"))
		}
		if start == 0 && s.offset > 0 {
			if err := s.truncate(); err != nil {
				return nil, err
			}
		}
		if total >= 0 {
			if err := s.setTotal(total); err != nil {
				return nil, err
			}
		}
	case http.StatusOK:
		if s.offset > 0 {
			s.d.Log.Info("download: server restarted the transfer", "file", s.f.Name, "url", redact(src))
			if err := s.truncate(); err != nil {
				return nil, err
			}
		}
		if resp.ContentLength >= 0 {
			if err := s.setTotal(resp.ContentLength); err != nil {
				return nil, err
			}
		}
	case http.StatusRequestedRangeNotSatisfiable:
		_, total, _ := parseContentRange(resp.Header.Get("Content-Range"))
		if s.offset > 0 && (total == s.offset || (total < 0 && s.f.Bytes == s.offset)) {
			s.total = s.offset
			return s.result(src), nil
		}
		if err := s.truncate(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: range not satisfiable", errShort)
	default:
		return nil, CheckResponse(resp)
	}

	if s.offset == 0 {
		s.meta = partMeta{URL: src}
	}
	s.meta.URL = src
	if et := resp.Header.Get("ETag"); et != "" {
		s.meta.ETag = et
	}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		s.meta.LastModified = lm
	}
	s.saveMeta()

	fh, err := os.OpenFile(s.part, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	if _, err := fh.Seek(s.offset, io.SeekStart); err != nil {
		fh.Close()
		return nil, err
	}
	err = s.stream(ctx, fh, s.d.Limiter.Reader(ctx, resp.Body))
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	if s.total >= 0 && s.offset < s.total {
		return nil, fmt.Errorf("%w after %d of %d bytes", errShort, s.offset, s.total)
	}
	if s.total < 0 {
		s.total = s.offset
	}
	return s.result(src), nil
}

func (s *state) setTotal(total int64) error {
	if s.f.Bytes >= 0 && total != s.f.Bytes {
		return fmt.Errorf("%w: %s is %d bytes at the source, expected %d", core.ErrChecksum, s.f.Name, total, s.f.Bytes)
	}
	s.total = total
	return nil
}

func (s *state) stream(ctx context.Context, w *os.File, r io.Reader) error {
	buf := make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			if s.total >= 0 && s.offset+int64(n) > s.total {
				return fmt.Errorf("%w: %s is larger than %d bytes", core.ErrChecksum, s.f.Name, s.total)
			}
			m, werr := w.Write(buf[:n])
			if werr != nil {
				// The hash no longer matches the file; resume from what is on disk.
				w.Truncate(s.offset)
				return werr
			}
			s.hs.Write(buf[:m])
			s.offset += int64(m)
			s.progress(false)
		}
		if rerr == io.EOF {
			s.progress(true)
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

func (s *state) progress(force bool) {
	if s.p == nil {
		return
	}
	now := time.Now()
	if !force && now.Sub(s.lastProg) < s.d.ProgressInterval {
		return
	}
	s.lastProg = now
	s.p(s.offset, s.total, s.f.Name)
}

func (s *state) result(src string) *Result {
	return &Result{URL: src, Bytes: s.offset, ETag: s.meta.ETag, LastModified: s.meta.LastModified}
}

// finish verifies the .part and renames it into place.
func (s *state) finish(dest string) (map[string]string, error) {
	sums := s.hs.sums()
	if s.f.Bytes >= 0 && s.offset != s.f.Bytes {
		return nil, fmt.Errorf("%w: %s is %d bytes, expected %d", core.ErrChecksum, s.f.Name, s.offset, s.f.Bytes)
	}
	if c := s.f.Checksum; c != nil && c.Value != "" {
		alg := NormalizeAlgorithm(c.Algorithm)
		if !strings.EqualFold(sums[alg], c.Value) {
			return nil, fmt.Errorf("%w: %s %s is %s, expected %s", core.ErrChecksum, s.f.Name, alg, sums[alg], strings.ToLower(c.Value))
		}
	}
	if fh, err := os.OpenFile(s.part, os.O_WRONLY, 0); err == nil {
		fh.Sync()
		fh.Close()
	} else if os.IsNotExist(err) && s.offset == 0 {
		if err := os.WriteFile(s.part, nil, 0o644); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(s.part, dest); err != nil {
		return nil, err
	}
	os.Remove(s.metaPath)
	return sums, nil
}

func backoff(round int, base, maxDelay time.Duration) time.Duration {
	if base <= 0 {
		base = time.Second
	}
	if maxDelay <= 0 {
		maxDelay = time.Minute
	}
	d := base << min(round, 20)
	if d > maxDelay || d <= 0 {
		d = maxDelay
	}
	return d/2 + rand.N(d/2+1)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// parseContentRange reads "bytes start-end/total" (total -1 when "*").
func parseContentRange(v string) (start, total int64, ok bool) {
	v = strings.TrimSpace(v)
	rest, found := strings.CutPrefix(v, "bytes ")
	if !found {
		return 0, -1, false
	}
	rng, tot, found := strings.Cut(rest, "/")
	if !found {
		return 0, -1, false
	}
	total = -1
	if tot != "*" {
		t, err := strconv.ParseInt(tot, 10, 64)
		if err != nil {
			return 0, -1, false
		}
		total = t
	}
	if rng == "*" {
		return 0, total, true
	}
	a, _, found := strings.Cut(rng, "-")
	if !found {
		return 0, total, false
	}
	s, err := strconv.ParseInt(a, 10, 64)
	if err != nil {
		return 0, total, false
	}
	return s, total, true
}
