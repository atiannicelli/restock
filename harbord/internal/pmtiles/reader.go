package pmtiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
)

// RangeReader reads byte ranges of an archive. Reads near the end of the archive may return fewer bytes than asked.
type RangeReader interface {
	NewRangeReader(ctx context.Context, offset, length int64) (io.ReadCloser, error)
}

func readRange(ctx context.Context, src RangeReader, offset, length int64) ([]byte, error) {
	r, err := src.NewRangeReader(ctx, offset, length)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, length))
	if err != nil {
		return nil, err
	}
	return b, nil
}

func readExact(ctx context.Context, src RangeReader, offset, length int64) ([]byte, error) {
	b, err := readRange(ctx, src, offset, length)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) != length {
		return nil, fmt.Errorf("pmtiles: short read at %d: %d of %d bytes", offset, len(b), length)
	}
	return b, nil
}

// FileReader reads ranges of a local archive.
type FileReader struct {
	f    *os.File
	size int64
}

// OpenFile opens a local archive for reading.
func OpenFile(path string) (*FileReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &FileReader{f: f, size: st.Size()}, nil
}

// Size returns the file's size.
func (r *FileReader) Size() int64 { return r.size }

// NewRangeReader implements RangeReader.
func (r *FileReader) NewRangeReader(_ context.Context, offset, length int64) (io.ReadCloser, error) {
	if offset > r.size {
		return nil, fmt.Errorf("pmtiles: offset %d beyond end of %s", offset, r.f.Name())
	}
	return io.NopCloser(io.NewSectionReader(r.f, offset, min(length, r.size-offset))), nil
}

// Close closes the file.
func (r *FileReader) Close() error { return r.f.Close() }

// ErrChanged means a remote archive was replaced while it was being read.
var ErrChanged = errors.New("pmtiles: remote archive changed while reading")

// HTTPRangeReader reads ranges of a remote archive with Range GETs only (some hosts reject HEAD). It pins the ETag of
// the first response and fails with ErrChanged if a later response carries another one.
type HTTPRangeReader struct {
	Client  *http.Client
	URL     string
	Limiter *download.Limiter
	Retries int

	mu   sync.Mutex
	etag string
	size int64
}

// NewHTTPRangeReader returns a reader for url using client.
func NewHTTPRangeReader(client *http.Client, url string) *HTTPRangeReader {
	if client == nil {
		client = http.DefaultClient
	}
	return &HTTPRangeReader{Client: client, URL: url, Retries: 4, size: -1}
}

// ETag returns the pinned ETag ("" before the first response or when the server sends none).
func (r *HTTPRangeReader) ETag() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.etag
}

// Size returns the archive size learned from Content-Range, or -1.
func (r *HTTPRangeReader) Size() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.size
}

// NewRangeReader implements RangeReader.
func (r *HTTPRangeReader) NewRangeReader(ctx context.Context, offset, length int64) (io.ReadCloser, error) {
	var lastErr error
	for attempt := 0; attempt <= r.Retries; attempt++ {
		if attempt > 0 {
			d := time.Duration(250<<min(attempt-1, 6)) * time.Millisecond
			d = d/2 + rand.N(d/2+1)
			var se *download.StatusError
			if errors.As(lastErr, &se) && se.RetryAfter > 0 {
				if se.RetryAfter > 5*time.Minute {
					return nil, lastErr
				}
				d = max(d, se.RetryAfter)
			}
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			case <-t.C:
			}
		}
		rc, err := r.try(ctx, offset, length)
		if err == nil {
			return rc, nil
		}
		lastErr = err
		if errors.Is(err, ErrChanged) || !download.Retryable(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

func (r *HTTPRangeReader) try(ctx context.Context, offset, length int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	req.Header.Set("Accept-Encoding", "identity")
	pinned := r.ETag()
	if pinned != "" && !strings.HasPrefix(pinned, "W/") {
		req.Header.Set("If-Match", pinned)
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (io.ReadCloser, error) {
		resp.Body.Close()
		return nil, err
	}
	if resp.StatusCode == http.StatusPreconditionFailed {
		return fail(ErrChanged)
	}
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return fail(fmt.Errorf("pmtiles: range %d+%d not satisfiable for %s", offset, length, r.URL))
	}
	if err := download.CheckResponse(resp); err != nil {
		return fail(err)
	}
	etag := resp.Header.Get("ETag")
	r.mu.Lock()
	if r.etag == "" {
		r.etag = etag
	} else if etag != "" && download.CleanETag(etag) != download.CleanETag(r.etag) {
		r.mu.Unlock()
		return fail(fmt.Errorf("%w: ETag %s, was %s", ErrChanged, etag, r.etag))
	}
	r.mu.Unlock()

	var body io.Reader = resp.Body
	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != offset {
			return fail(fmt.Errorf("pmtiles: unexpected Content-Range %q for offset %d", resp.Header.Get("Content-Range"), offset))
		}
		if total >= 0 {
			r.mu.Lock()
			if r.size >= 0 && r.size != total {
				r.mu.Unlock()
				return fail(fmt.Errorf("%w: size %d, was %d", ErrChanged, total, r.size))
			}
			r.size = total
			r.mu.Unlock()
		}
	case http.StatusOK:
		if offset != 0 {
			return fail(fmt.Errorf("pmtiles: %s ignored the range request", r.URL))
		}
		body = io.LimitReader(resp.Body, length)
	default:
		return fail(fmt.Errorf("pmtiles: unexpected %s from %s", resp.Status, r.URL))
	}
	return &limitedBody{Reader: r.Limiter.Reader(ctx, body), c: resp.Body}, nil
}

type limitedBody struct {
	io.Reader
	c io.Closer
}

func (b *limitedBody) Close() error { return b.c.Close() }

func parseContentRange(v string) (start, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(v), "bytes ")
	if !found {
		return 0, -1, false
	}
	rng, tot, found := strings.Cut(rest, "/")
	if !found {
		return 0, -1, false
	}
	total = -1
	if tot != "*" {
		if _, err := fmt.Sscan(tot, &total); err != nil {
			return 0, -1, false
		}
	}
	a, _, found := strings.Cut(rng, "-")
	if !found {
		return 0, total, false
	}
	if _, err := fmt.Sscan(a, &start); err != nil {
		return 0, total, false
	}
	return start, total, true
}
