package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

// StatusError is an HTTP response harbord didn't expect.
type StatusError struct {
	URL        string
	Code       int
	Status     string
	RetryAfter time.Duration
	// RateLimited is set when the server said the client is over its request quota.
	RateLimited bool
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("GET %s: %s", redact(e.URL), e.Status)
}

// Unwrap maps the status to the core error it means.
func (e *StatusError) Unwrap() error {
	switch e.Code {
	case http.StatusNotFound, http.StatusGone:
		return core.ErrNotFound
	case http.StatusUnauthorized, http.StatusProxyAuthRequired:
		return core.ErrCredentials
	}
	return nil
}

// Temporary reports whether retrying the request later might succeed.
func (e *StatusError) Temporary() bool {
	switch {
	case e.RateLimited:
		return true
	case e.Code == http.StatusRequestTimeout, e.Code == http.StatusTooEarly, e.Code == http.StatusTooManyRequests:
		return true
	case e.Code >= 500 && e.Code != http.StatusNotImplemented && e.Code != http.StatusHTTPVersionNotSupported:
		return true
	}
	return false
}

// CheckResponse returns nil for a 2xx response and a *StatusError otherwise.
func CheckResponse(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	e := &StatusError{URL: resp.Request.URL.String(), Code: resp.StatusCode, Status: resp.Status}
	e.RetryAfter = ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	if resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden && (resp.Header.Get("X-RateLimit-Remaining") == "0" || e.RetryAfter > 0)) {
		e.RateLimited = true
		if e.RetryAfter == 0 {
			if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
				e.RetryAfter = max(time.Until(time.Unix(reset, 0)), time.Second)
			}
		}
	}
	return e
}

// ParseRetryAfter reads a Retry-After header (seconds or an HTTP date).
func ParseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.Duration(max(s, 0)) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
}

// Retryable reports whether err is worth retrying: network failures, cut bodies and temporary HTTP statuses.
func Retryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, core.ErrOffline) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, core.ErrChecksum) || errors.Is(err, core.ErrFormat) || errors.Is(err, core.ErrNotFound) ||
		errors.Is(err, core.ErrCredentials) {
		return false
	}
	var se *StatusError
	if errors.As(err, &se) {
		return se.Temporary()
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, errShort) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		return true
	}
	return errors.Is(err, io.EOF) || strings.Contains(err.Error(), "connection reset") ||
		strings.Contains(err.Error(), "broken pipe")
}

var errShort = errors.New("response ended early")

func retryAfter(err error) time.Duration {
	var se *StatusError
	if errors.As(err, &se) {
		return se.RetryAfter
	}
	return 0
}

// redact drops query strings, which may carry signed tokens, from URLs in messages.
func redact(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i] + "?…"
	}
	return u
}

// Get fetches url into memory (at most limit bytes), retrying temporary failures a few times.
func Get(ctx context.Context, client *http.Client, url string, header http.Header, limit int64) ([]byte, http.Header, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			d := backoff(attempt-1, 500*time.Millisecond, 10*time.Second)
			if ra := retryAfter(lastErr); ra > 0 {
				if ra > time.Minute {
					return nil, nil, lastErr
				}
				d = ra
			}
			if err := sleep(ctx, d); err != nil {
				return nil, nil, err
			}
		}
		body, hdr, err := getOnce(ctx, client, url, header, limit)
		if err == nil {
			return body, hdr, nil
		}
		lastErr = err
		if !Retryable(err) {
			break
		}
	}
	return nil, nil, lastErr
}

func getOnce(ctx context.Context, client *http.Client, url string, header http.Header, limit int64) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	for k, vs := range header {
		req.Header[k] = vs
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if err := CheckResponse(resp); err != nil {
		return nil, resp.Header, err
	}
	if limit <= 0 {
		limit = 64 << 20
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(body)) > limit {
		return nil, nil, fmt.Errorf("GET %s: response larger than %d bytes", redact(url), limit)
	}
	return body, resp.Header, nil
}
