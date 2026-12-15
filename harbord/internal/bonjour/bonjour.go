// Package bonjour advertises the gateway with mDNSResponder: an _http._tcp service and address records for
// <name>.local, falling back to <name>-2.local and so on when another device owns the name.
package bonjour

import (
	"errors"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"sync"
)

// Status is the bonjour block of the admin LanState schema.
type Status struct {
	Name       string `json:"name"`
	Registered bool   `json:"registered"`
	Conflict   bool   `json:"conflict,omitempty"`
}

// Addr is an address to publish for the host name, on the interface with the given index (0 for all).
type Addr struct {
	Index int
	IP    netip.Addr
}

// Options configures an Advertiser.
type Options struct {
	// ServiceName is the _http._tcp instance name. Default "Snug Harbor".
	ServiceName string
	// MaxSuffix is the last name tried after conflicts (name-2 … name-MaxSuffix). Default 9.
	MaxSuffix int
	// LocalHostname is the Mac's own LocalHostName. When the requested name matches it, mDNSResponder already
	// answers for <name>.local and no address records are registered. Default sysinfo.Get().LocalHostname.
	LocalHostname string
	// OnChange is called, in order and never concurrently, after the status changes.
	OnChange func(Status)
	Log      *slog.Logger
}

// ErrUnsupported is returned by Start where dns_sd isn't available.
var ErrUnsupported = errors.New("bonjour: not supported on this platform")

const (
	serviceType = "_http._tcp"
	txtRecord   = "\x06path=/"
	ttl         = 120
	retryAfter  = 30
)

// Host returns the .local name for a label.
func Host(name string) string { return name + ".local" }

// Suffixed returns base for n <= 1 and base-n otherwise, trimmed to a valid 63-byte DNS label.
func Suffixed(base string, n int) string {
	if n <= 1 {
		return base
	}
	s := "-" + strconv.Itoa(n)
	if len(base)+len(s) > 63 {
		base = strings.TrimRight(base[:63-len(s)], "-")
	}
	return base + s
}

func (o *Options) defaults() {
	if o.ServiceName == "" {
		o.ServiceName = "Snug Harbor"
	}
	if o.MaxSuffix < 2 {
		o.MaxSuffix = 9
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
}

// notifier delivers status changes to OnChange in order, coalescing bursts, without a resident goroutine.
type notifier struct {
	mu      sync.Mutex
	st      Status
	dirty   bool
	running bool
	fn      func(Status)
}

func (n *notifier) get() Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.st
}

func (n *notifier) set(st Status) {
	n.mu.Lock()
	if st == n.st {
		n.mu.Unlock()
		return
	}
	n.st = st
	start := false
	if n.fn != nil {
		n.dirty = true
		if !n.running {
			n.running, start = true, true
		}
	}
	n.mu.Unlock()
	if start {
		go n.loop()
	}
}

func (n *notifier) loop() {
	for {
		n.mu.Lock()
		if !n.dirty {
			n.running = false
			n.mu.Unlock()
			return
		}
		n.dirty = false
		st := n.st
		n.mu.Unlock()
		n.fn(st)
	}
}
