// Package httpx provides harbord's outbound HTTP client. Every outbound request goes through it, so offline mode and
// the end-to-end test's no-external-requests guard can see and refuse them.
package httpx

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

// Guard is a RoundTripper that refuses non-loopback requests while offline and counts every external request.
type Guard struct {
	Next    http.RoundTripper
	offline atomic.Bool

	mu       sync.Mutex
	external []string
}

func (g *Guard) SetOffline(v bool) { g.offline.Store(v) }
func (g *Guard) Offline() bool     { return g.offline.Load() }

// External returns the external URLs requested so far.
func (g *Guard) External() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string{}, g.external...)
}

// Reset clears the external request log.
func (g *Guard) Reset() {
	g.mu.Lock()
	g.external = nil
	g.mu.Unlock()
}

func (g *Guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if !IsLoopback(r.URL) {
		if g.offline.Load() {
			return nil, fmt.Errorf("%w: refusing request to %s", core.ErrOffline, r.URL.Host)
		}
		g.mu.Lock()
		g.external = append(g.external, r.URL.String())
		g.mu.Unlock()
	}
	return g.Next.RoundTrip(r)
}

// IsLoopback reports whether u points at this Mac.
func IsLoopback(u *url.URL) bool {
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// New returns the outbound client and its guard.
func New(cfg *config.Config) (*http.Client, *Guard) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = 8
	t.ResponseHeaderTimeout = 60 * time.Second
	g := &Guard{Next: t}
	g.SetOffline(cfg.Offline)
	return &http.Client{Transport: &userAgent{g}}, g
}

type userAgent struct{ next http.RoundTripper }

func (u *userAgent) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("User-Agent") == "" {
		r = r.Clone(r.Context())
		r.Header.Set("User-Agent", "harbord/"+config.Version+" (+https://github.com/atiannicelli/snug-harbor)")
	}
	return u.next.RoundTrip(r)
}
