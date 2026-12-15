// Package connectivity is the connectivity monitor: it probes the internet and the LAN every minute, reports the admin
// Connectivity state, raises internet_lost and internet_restored alerts, and tells subscribers (automatic sharing,
// the scheduler, the outbound client's offline guard) about every result.
package connectivity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// Connectivity states (admin ConnectivityState).
const (
	Online    = "online"
	Degraded  = "degraded"
	Captive   = "captive"
	Offline   = "offline"
	NoNetwork = "no_network"
)

const (
	DefaultInterval      = 60 * time.Second
	DefaultProbeTimeout  = 5 * time.Second
	defaultWatchInterval = 5 * time.Second
	recheckAfterChange   = 15 * time.Second
	settleAfterNetChange = 2 * time.Second
	maxProbeBody         = 4096
)

// ProbeResult is one probe of the admin Connectivity schema.
type ProbeResult struct {
	ID         string  `json:"id"`
	URL        string  `json:"url"`
	OK         bool    `json:"ok"`
	StatusCode *int    `json:"status_code"`
	LatencyMS  *int64  `json:"latency_ms"`
	Error      *string `json:"error"`
	// Captive is set when the response came from a captive portal rather than the probe's host.
	Captive bool `json:"-"`
}

// Router is the default router and whether it answers.
type Router struct {
	Address   *string `json:"address"`
	Reachable bool    `json:"reachable"`
}

// Status is the admin Connectivity schema.
type Status struct {
	State       string        `json:"state"`
	Since       time.Time     `json:"since"`
	CheckedAt   time.Time     `json:"checked_at"`
	Probes      []ProbeResult `json:"probes"`
	DNSOK       bool          `json:"dns_ok"`
	Router      Router        `json:"router"`
	AutoShareAt *time.Time    `json:"auto_share_at"`
	// Interfaces are the LAN interfaces seen by the check.
	Interfaces []Interface `json:"-"`
}

// Up reports whether the internet is usable: online or degraded.
func Up(state string) bool { return state == Online || state == Degraded }

// Up reports whether the internet is usable: online or degraded.
func (s Status) Up() bool { return Up(s.State) }

// Probe is one internet check.
type Probe struct {
	ID  string
	URL string
	// Classify decides from a response whether the probe passed, or whether a captive portal answered instead.
	Classify func(status int, body []byte) (ok, captive bool)
}

// DefaultProbes are the independent endpoints from docs/architecture.md. They use plain HTTP so a captive portal
// can intercept them.
func DefaultProbes() []Probe {
	return []Probe{
		{ID: "apple", URL: "http://captive.apple.com/hotspot-detect.html", Classify: func(status int, body []byte) (bool, bool) {
			ok := status == http.StatusOK && strings.Contains(string(body), "Success")
			return ok, !ok && intercepted(status)
		}},
		{ID: "google", URL: "http://connectivitycheck.gstatic.com/generate_204", Classify: func(status int, body []byte) (bool, bool) {
			return status == http.StatusNoContent, intercepted(status)
		}},
		{ID: "cloudflare", URL: "http://1.1.1.1/cdn-cgi/trace", Classify: func(status int, body []byte) (bool, bool) {
			b := string(body)
			ok := status == http.StatusOK && strings.Contains(b, "h=") && strings.Contains(b, "ip=")
			return ok, !ok && intercepted(status)
		}},
	}
}

// intercepted reports whether a status looks like a captive portal's answer: a redirect, or a page where none was
// expected.
func intercepted(status int) bool {
	return (status >= 300 && status < 400) || status == http.StatusOK
}

// ProbesFromURLs makes generic probes (any 2xx passes, a redirect means a captive portal) for --probe-url.
func ProbesFromURLs(urls []string) []Probe {
	out := make([]Probe, 0, len(urls))
	for i, u := range urls {
		id := fmt.Sprintf("probe%d", i+1)
		if pu, err := url.Parse(u); err == nil && pu.Hostname() != "" {
			id = pu.Hostname()
		}
		out = append(out, Probe{ID: id, URL: u, Classify: func(status int, _ []byte) (bool, bool) {
			return status >= 200 && status < 300, status >= 300 && status < 400
		}})
	}
	return out
}

// Resolver looks up host names. *net.Resolver implements it.
type Resolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// NewProbeClient returns the HTTP client the probes use. It intentionally bypasses the outbound offline guard,
// because the probes are what decide whether the Mac is online. It ignores proxies, never follows redirects and
// opens a fresh connection for every probe.
func NewProbeClient() *http.Client {
	t := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: DefaultProbeTimeout}).DialContext,
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: DefaultProbeTimeout,
		TLSHandshakeTimeout:   DefaultProbeTimeout,
	}
	return &http.Client{
		Transport:     t,
		Timeout:       DefaultProbeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Options configure a Monitor. Zero values get defaults.
type Options struct {
	// Client sends the probes. It must not go through the offline guard.
	Client   *http.Client
	Resolver Resolver
	Probes   []Probe
	// DNSNames are looked up for dns_ok. By default, the probes' host names.
	DNSNames []string
	Net      NetInfo
	// Interval is the time between checks (60 s).
	Interval     time.Duration
	ProbeTimeout time.Duration
	// WatchInterval is how often interface addresses are compared to notice network changes (5 s).
	WatchInterval time.Duration
	// ForceOffline (--offline) never sends a probe and always reports offline or no_network.
	ForceOffline bool
	Clock        Clock
	Bus          *events.Bus
	Alerts       alerts.Raiser
	Log          *slog.Logger
}

// Monitor tracks connectivity.
type Monitor struct {
	o Options

	checkMu sync.Mutex

	mu        sync.Mutex
	status    Status
	checked   bool
	subs      map[int]func(prev, cur Status)
	nextSub   int
	autoShare func(Status) *time.Time

	kick chan struct{}
}

// New returns a monitor. Call Run to start checking.
func New(o Options) *Monitor {
	if o.Client == nil {
		o.Client = NewProbeClient()
	}
	if o.Resolver == nil {
		o.Resolver = &net.Resolver{PreferGo: true}
	}
	if o.Probes == nil {
		o.Probes = DefaultProbes()
	}
	if o.DNSNames == nil {
		for _, p := range o.Probes {
			u, err := url.Parse(p.URL)
			if err != nil || u.Hostname() == "" {
				continue
			}
			if _, err := netip.ParseAddr(u.Hostname()); err == nil || u.Hostname() == "localhost" {
				continue
			}
			o.DNSNames = append(o.DNSNames, u.Hostname())
		}
	}
	if o.Net == nil {
		o.Net = SystemNet()
	}
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	if o.ProbeTimeout <= 0 {
		o.ProbeTimeout = DefaultProbeTimeout
	}
	if o.WatchInterval <= 0 {
		o.WatchInterval = defaultWatchInterval
	}
	if o.Clock == nil {
		o.Clock = SystemClock()
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Monitor{o: o, subs: map[int]func(prev, cur Status){}, kick: make(chan struct{}, 1)}
}

// Subscribe calls fn after every check with the previous and the new result. fn runs on the checking goroutine
// and must not block for long.
func (m *Monitor) Subscribe(fn func(prev, cur Status)) (cancel func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.nextSub
	m.nextSub++
	m.subs[id] = fn
	return func() {
		m.mu.Lock()
		delete(m.subs, id)
		m.mu.Unlock()
	}
}

// SetAutoShareAt sets the function that fills auto_share_at (the LAN manager's AutoShareAt).
func (m *Monitor) SetAutoShareAt(fn func(Status) *time.Time) {
	m.mu.Lock()
	m.autoShare = fn
	m.mu.Unlock()
}

// Status returns the latest result. Its State is empty before the first check.
func (m *Monitor) Status() Status {
	m.mu.Lock()
	st := m.status
	checked := m.checked
	fn := m.autoShare
	m.mu.Unlock()
	st.Probes = slices.Clone(st.Probes)
	st.Interfaces = slices.Clone(st.Interfaces)
	if checked && fn != nil {
		st.AutoShareAt = fn(st)
	}
	return st
}

// Current returns the latest result, checking first if there hasn't been a check yet.
func (m *Monitor) Current(ctx context.Context) Status {
	m.mu.Lock()
	checked := m.checked
	m.mu.Unlock()
	if !checked {
		return m.check(ctx, false)
	}
	return m.Status()
}

// Online reports whether the latest result is online or degraded.
func (m *Monitor) Online() bool { return m.Status().Up() }

// Kick asks Run to check as soon as possible.
func (m *Monitor) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// Check probes now and returns the result (POST /connectivity/check). The result is always published.
func (m *Monitor) Check(ctx context.Context) Status { return m.check(ctx, true) }

// Run checks immediately, then every Interval, sooner after a state change or when the interface addresses change,
// until ctx is cancelled.
func (m *Monitor) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	watch := time.NewTicker(m.o.WatchInterval)
	defer watch.Stop()
	sig := m.netSignature(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-watch.C:
			if s := m.netSignature(ctx); s != sig {
				sig = s
				m.o.Log.Info("connectivity: network changed")
				timer.Reset(settleAfterNetChange)
			}
			continue
		case <-m.kick:
		case <-timer.C:
		}
		prev := m.Status()
		cur := m.check(ctx, false)
		next := m.o.Interval
		if prev.State != "" && prev.State != cur.State {
			next = min(next, recheckAfterChange)
		}
		timer.Reset(next)
	}
}

func (m *Monitor) netSignature(ctx context.Context) string {
	ifs, err := m.o.Net.Interfaces(ctx)
	if err != nil {
		return "error"
	}
	var b strings.Builder
	for _, i := range ifs {
		b.WriteString(i.Name)
		for _, a := range i.Addrs() {
			b.WriteString(" " + a.String())
		}
		if i.Router != nil {
			b.WriteString(" via " + *i.Router)
		}
		b.WriteString(";")
	}
	return b.String()
}

func (m *Monitor) now() time.Time { return m.o.Clock.Now().UTC().Truncate(time.Millisecond) }

func (m *Monitor) check(ctx context.Context, manual bool) Status {
	m.checkMu.Lock()
	defer m.checkMu.Unlock()
	cur := m.measure(ctx)
	now := m.now()
	cur.CheckedAt = now

	m.mu.Lock()
	prev, first := m.status, !m.checked
	if first || prev.State != cur.State {
		cur.Since = now
	} else {
		cur.Since = prev.Since
	}
	m.status, m.checked = cur, true
	subs := make([]func(prev, cur Status), 0, len(m.subs))
	for _, fn := range m.subs {
		subs = append(subs, fn)
	}
	m.mu.Unlock()

	if first || prev.State != cur.State {
		m.o.Log.Info("connectivity", "state", cur.State, "previous", prev.State, "dns_ok", cur.DNSOK, "router_reachable", cur.Router.Reachable)
	}
	m.alert(ctx, first, prev, cur)
	for _, fn := range subs {
		fn(prev, cur)
	}
	out := m.Status()
	if m.o.Bus != nil && (manual || first || significant(prev, cur)) {
		m.o.Bus.Publish(events.Connectivity, out)
	}
	return out
}

func (m *Monitor) measure(ctx context.Context) Status {
	st := Status{Probes: make([]ProbeResult, len(m.o.Probes))}
	var wg sync.WaitGroup
	wg.Go(func() {
		ifs, err := m.o.Net.Interfaces(ctx)
		if err != nil {
			m.o.Log.Warn("connectivity: interfaces", "err", err)
		}
		st.Interfaces = ifs
		if addr, ok := m.o.Net.Router(ctx); ok {
			st.Router.Address = ptr(addr.String())
			st.Router.Reachable = m.o.Net.Reachable(ctx, addr)
		}
	})
	for i, p := range m.o.Probes {
		wg.Go(func() { st.Probes[i] = m.probe(ctx, p) })
	}
	if !m.o.ForceOffline && len(m.o.DNSNames) > 0 {
		wg.Go(func() { st.DNSOK = m.lookup(ctx) })
	}
	wg.Wait()
	st.State = classify(st.Probes, len(st.Interfaces) > 0)
	return st
}

func (m *Monitor) probe(ctx context.Context, p Probe) ProbeResult {
	r := ProbeResult{ID: p.ID, URL: p.URL}
	if m.o.ForceOffline {
		r.Error = ptr("offline mode: probes are disabled")
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, m.o.ProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		r.Error = ptr(err.Error())
		return r
	}
	req.Header.Set("Cache-Control", "no-cache")
	start := time.Now()
	resp, err := m.o.Client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		r.Error = ptr(err.Error())
		return r
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody))
	resp.Body.Close()
	r.StatusCode = ptr(resp.StatusCode)
	r.LatencyMS = ptr(time.Since(start).Milliseconds())
	classifier := p.Classify
	if classifier == nil {
		classifier = func(s int, _ []byte) (bool, bool) { return s >= 200 && s < 300, s >= 300 && s < 400 }
	}
	r.OK, r.Captive = classifier(resp.StatusCode, body)
	switch {
	case r.Captive:
		r.Error = ptr(fmt.Sprintf("HTTP %d: looks like a captive portal", resp.StatusCode))
	case !r.OK:
		r.Error = ptr(fmt.Sprintf("unexpected response: HTTP %d", resp.StatusCode))
	}
	return r
}

func (m *Monitor) lookup(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, m.o.ProbeTimeout)
	defer cancel()
	results := make(chan bool, len(m.o.DNSNames))
	for _, name := range m.o.DNSNames {
		go func() {
			addrs, err := m.o.Resolver.LookupHost(ctx, name)
			results <- err == nil && len(addrs) > 0
		}()
	}
	for range m.o.DNSNames {
		if <-results {
			return true
		}
	}
	return false
}

// classify turns probe results into a state: two passing probes (or all of them, when there are fewer) mean
// online, a captive portal's answer means captive, one passing probe means degraded, and with none the state is
// offline, or no_network when the Mac has no LAN interface at all.
func classify(probes []ProbeResult, hasLAN bool) string {
	ok, captive := 0, false
	for _, p := range probes {
		if p.OK {
			ok++
		}
		captive = captive || p.Captive
	}
	need := min(2, len(probes))
	switch {
	case ok > 0 && ok >= need:
		return Online
	case captive:
		return Captive
	case ok > 0:
		return Degraded
	case !hasLAN:
		return NoNetwork
	}
	return Offline
}

func significant(prev, cur Status) bool {
	if prev.State != cur.State || prev.DNSOK != cur.DNSOK || prev.Router.Reachable != cur.Router.Reachable ||
		!equalPtr(prev.Router.Address, cur.Router.Address) || len(prev.Probes) != len(cur.Probes) {
		return true
	}
	for i := range cur.Probes {
		if prev.Probes[i].OK != cur.Probes[i].OK {
			return true
		}
	}
	return false
}

func equalPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (m *Monitor) alert(ctx context.Context, first bool, prev, cur Status) {
	if m.o.Alerts == nil {
		return
	}
	none := model.Subject{}
	switch {
	case !cur.Up() && (first || prev.Up()):
		title, msg := lostText(cur.State)
		m.o.Alerts.Resolve(ctx, alerts.InternetRestored, none)
		m.o.Alerts.Raise(ctx, alerts.InternetLost, alerts.Warning, title, msg, none)
	case cur.Up() && first:
		m.o.Alerts.Resolve(ctx, alerts.InternetLost, none)
	case cur.Up() && !prev.Up():
		m.o.Alerts.Resolve(ctx, alerts.InternetLost, none)
		m.o.Alerts.Raise(ctx, alerts.InternetRestored, alerts.Info, "The internet is back",
			"Snug Harbor can reach the internet again. Resupplies that were waiting will run now.", none)
	}
}

func lostText(state string) (title, message string) {
	switch state {
	case Captive:
		return "The network needs a sign-in", "The network answered with a sign-in page (a captive portal), so Snug Harbor " +
			"can't reach the internet. Everything stowed keeps working, and resupplies wait until the internet is back."
	case NoNetwork:
		return "The Mac isn't on a network", "The Mac has no Ethernet or Wi-Fi connection, so phones and laptops " +
			"can't reach Snug Harbor. Everything stowed keeps working on the Mac itself."
	}
	return "The internet is down", "Snug Harbor can't reach the internet. Everything stowed keeps working, and " +
		"resupplies wait until the internet is back."
}
