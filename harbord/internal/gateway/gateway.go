// Package gateway is the only listener reachable from the LAN. It serves the embedded portal, the portal API, the
// kiwix-serve library, map tiles and stocked files on 127.0.0.1 at all times, and on every interface while LAN sharing
// is on. LAN clients get a read-only gateway apart from Ask. The admin API is never served here.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/web"
)

const (
	// DefaultMaxBody limits request bodies other than uploads.
	DefaultMaxBody = 1 << 20
	// DefaultMaxUpload limits Ask document uploads. The portal enforces the admin's smaller per-file limit.
	DefaultMaxUpload = 64 << 20
	// ActiveWindow is the window for LanState.active_clients.
	ActiveWindow = 15 * time.Minute

	shutdownGrace = 5 * time.Second
)

// Options configure the gateway. Function fields are resolvers the daemon fills in; a nil resolver makes its route
// answer 404.
type Options struct {
	Config *config.Config
	// Portal serves /api/v1/*. It gets the full path.
	Portal http.Handler
	// KiwixAddr is kiwix-serve's host:port. By default, Config.KiwixAddr().
	KiwixAddr string
	// MapFile resolves /maps/data/{stock_id}/{theme}.pmtiles to a file. theme is the file name without ".pmtiles".
	MapFile func(stockID, theme string) (path string, ok bool)
	// MapAssetsDir is the directory behind /maps/assets/ (glyphs and sprites).
	MapAssetsDir func() string
	// FilesDir resolves /files/{stock_id}/ to the stock entry's files directory.
	FilesDir func(stockID string) (dir string, ok bool)
	// SourceDir resolves /files/{stock_id}/source/ to the source code stocked with a copyleft item.
	SourceDir func(stockID string) (dir string, ok bool)
	// Extra mounts more handlers by path prefix, such as "/learn/" for Phase 2 services.
	Extra map[string]http.Handler
	// Apps mounts web apps with their own accounts by path prefix, such as "/media/" for Jellyfin. See App.
	Apps map[string]App
	// PortApps are web apps served on ports of their own, such as Immich. See PortApp.
	PortApps []PortApp
	// SPA is the portal's static files. By default, web.FS().
	SPA fs.FS
	// LANWritable lists more path prefixes LAN clients may send POST, PUT, PATCH and DELETE to, besides
	// /api/v1/ask/.
	LANWritable []string
	// ExtraHosts are more host names (or ".suffix"es) the gateway answers to, besides IP addresses, localhost,
	// single-label names and private-use domains such as .local.
	ExtraHosts     []string
	MaxBodyBytes   int64
	MaxUploadBytes int64
	Log            *slog.Logger
}

// Gateway is the HTTP gateway.
type Gateway struct {
	o      Options
	log    *slog.Logger
	policy Policy
	h      http.Handler

	mu       sync.Mutex
	started  bool
	wantPort int
	wantLAN  bool
	cur      *listeners
	ports    map[int]*portServer
	// lanOn admits LAN connections. It's the effective sharing state.
	lanOn atomic.Bool
	// forceShared tests the single wildcard listener used when the loopback address can't bind a low port.
	forceShared bool

	connMu   sync.Mutex
	lanConns map[*trackedConn]struct{}

	seenMu sync.Mutex
	seen   map[string]time.Time
	now    func() time.Time
}

// listeners are the sockets serving one port.
type listeners struct {
	port int
	srv  *http.Server
	// loop is the 127.0.0.1 listener, nil in shared mode.
	loop net.Listener
	// wild is the all-interfaces listener: the LAN side while sharing is on, or the only listener in shared mode.
	wild   net.Listener
	shared bool
}

// New returns a gateway. Start binds it.
func New(o Options) *Gateway {
	if o.Config == nil {
		o.Config = &config.Config{GatewayPort: 80, GatewayFallbackPort: 8080, KiwixPort: 8701}
	}
	if o.Config.BindHost == "" {
		c := *o.Config
		c.BindHost = "127.0.0.1"
		o.Config = &c
	}
	if o.KiwixAddr == "" {
		o.KiwixAddr = o.Config.KiwixAddr()
	}
	if o.SPA == nil {
		o.SPA = web.FS()
	}
	if o.MaxBodyBytes <= 0 {
		o.MaxBodyBytes = DefaultMaxBody
	}
	if o.MaxUploadBytes <= 0 {
		o.MaxUploadBytes = DefaultMaxUpload
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	writable := append(append([]string{}, DefaultPolicy.Writable...), o.LANWritable...)
	for prefix := range o.Apps {
		writable = append(writable, prefix)
	}
	g := &Gateway{
		o: o, log: o.Log.With("component", "gateway"), wantPort: o.Config.GatewayPort,
		policy:   Policy{Writable: writable},
		lanConns: map[*trackedConn]struct{}{}, seen: map[string]time.Time{}, now: time.Now,
	}
	g.h = g.handler()
	return g
}

// Handler returns the gateway's router with all of its request rules, for tests and in-process callers.
func (g *Gateway) Handler() http.Handler { return g.h }

// Start binds the preferred port (falling back to the fallback port) on 127.0.0.1, and on all interfaces when
// sharing was turned on before Start. It stops when ctx is cancelled.
func (g *Gateway) Start(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started {
		return nil
	}
	ls, err := g.bind(g.wantPort, g.wantLAN)
	if err != nil && g.wantLAN {
		g.log.Warn("gateway: LAN listener failed; serving 127.0.0.1 only", "err", err)
		g.wantLAN = false
		ls, err = g.bind(g.wantPort, false)
	}
	if err != nil {
		return err
	}
	g.cur, g.started = ls, true
	g.lanOn.Store(g.wantLAN)
	g.serve(ls)
	g.startPorts()
	context.AfterFunc(ctx, func() { _ = g.Close() })
	return nil
}

// Close stops serving and drops every connection.
func (g *Gateway) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.started {
		return nil
	}
	g.started = false
	g.lanOn.Store(false)
	err := g.cur.srv.Close()
	g.cur = nil
	g.closePorts()
	g.dropLANConns()
	return err
}

// Port is the bound port, or 0 before Start.
func (g *Gateway) Port() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cur == nil {
		return 0
	}
	return g.cur.port
}

// LoopbackURL is the portal's address on the Mac (admin System.gateway.loopback_url).
func (g *Gateway) LoopbackURL() string { return URL("127.0.0.1", g.Port()) }

// URL formats http://host[:port]/, leaving out port 80.
func URL(host string, port int) string {
	if port == 80 || port == 0 {
		return "http://" + host + "/"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/"
}

// LANEnabled reports whether LAN clients are being served.
func (g *Gateway) LANEnabled() bool { return g.lanOn.Load() }

// SetLAN opens or closes the LAN side. Closing it also drops LAN connections that are open. Before Start it only
// records the wish.
func (g *Gateway) SetLAN(on bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.started {
		g.wantLAN = on
		return nil
	}
	ls := g.cur
	if on {
		if !ls.shared && ls.wild == nil {
			ln, err := listen(":" + strconv.Itoa(ls.port))
			if err != nil {
				return fmt.Errorf("listen on all interfaces, port %d: %w", ls.port, err)
			}
			ls.wild = ln
			g.lanOn.Store(true)
			g.serveOne(ls.srv, ln)
		}
		g.wantLAN = true
		g.lanOn.Store(true)
		g.startPorts()
		g.log.Info("gateway: LAN sharing on", "port", ls.port, "shared_listener", ls.shared)
		return nil
	}
	g.wantLAN = false
	g.lanOn.Store(false)
	if !ls.shared && ls.wild != nil {
		_ = ls.wild.Close()
		ls.wild = nil
	}
	g.dropLANConns()
	g.log.Info("gateway: LAN sharing off", "port", ls.port)
	return nil
}

// SetPort moves the gateway to another preferred port. The new port is bound before the old one is released;
// when neither it nor the fallback port can be bound, the gateway stays where it is and SetPort returns the error.
func (g *Gateway) SetPort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid port %d", port)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.started {
		g.wantPort = port
		return nil
	}
	if port == g.wantPort && g.cur.port == port {
		return nil
	}
	ls, err := g.bind(port, g.wantLAN)
	if err != nil {
		return err
	}
	g.wantPort = port
	if ls == g.cur {
		return nil
	}
	old := g.cur
	g.cur = ls
	g.serve(ls)
	g.log.Info("gateway: moved", "from", old.port, "to", ls.port)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		if err := old.srv.Shutdown(ctx); err != nil {
			_ = old.srv.Close()
		}
	}()
	return nil
}

// bind opens the listeners for port, or for the fallback port. A candidate the gateway already listens on is
// reused as it is.
func (g *Gateway) bind(port int, lan bool) (*listeners, error) {
	cands := []int{port}
	if fb := g.o.Config.GatewayFallbackPort; fb > 0 && fb != port {
		cands = append(cands, fb)
	}
	var errs []error
	for _, p := range cands {
		if g.cur != nil && g.cur.port == p {
			if lan && !g.cur.shared && g.cur.wild == nil {
				ln, err := listen(":" + strconv.Itoa(p))
				if err != nil {
					errs = append(errs, err)
					continue
				}
				g.cur.wild = ln
				g.serveOne(g.cur.srv, ln)
			}
			return g.cur, nil
		}
		ls, err := g.bindPort(p, lan)
		if err == nil {
			if p != port {
				g.log.Warn("gateway: using the fallback port", "port", p, "preferred", port, "err", errors.Join(errs...))
			}
			return ls, nil
		}
		errs = append(errs, err)
	}
	return nil, fmt.Errorf("gateway: can't listen on port %v: %w", cands, errors.Join(errs...))
}

func (g *Gateway) bindPort(port int, lan bool) (*listeners, error) {
	ps := strconv.Itoa(port)
	ls := &listeners{port: port}
	var err error
	if !g.forceShared {
		ls.loop, err = listen(net.JoinHostPort(g.o.Config.BindHost, ps))
	}
	if g.forceShared || (errors.Is(err, syscall.EACCES) && port < 1024) {
		// macOS lets unprivileged processes bind low ports only on the wildcard address. Serve both sides from one
		// wildcard listener and admit LAN connections only while sharing is on.
		ln, werr := listen(":" + ps)
		if werr != nil {
			return nil, errors.Join(err, werr)
		}
		ls.wild, ls.shared = ln, true
		return g.withServer(ls), nil
	}
	if err != nil {
		return nil, err
	}
	if lan {
		ls.wild, err = listen(":" + ps)
		if err != nil {
			ls.loop.Close()
			return nil, err
		}
	}
	return g.withServer(ls), nil
}

func (g *Gateway) withServer(ls *listeners) *listeners {
	ls.srv = &http.Server{
		Handler:           g.h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(g.log.Handler(), slog.LevelDebug),
	}
	return ls
}

func listen(addr string) (net.Listener, error) {
	return (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
}

func (g *Gateway) serve(ls *listeners) {
	if ls.loop != nil {
		g.serveOne(ls.srv, ls.loop)
	}
	if ls.wild != nil {
		g.serveOne(ls.srv, ls.wild)
	}
	g.log.Info("gateway: listening", "port", ls.port, "lan", g.lanOn.Load(), "shared_listener", ls.shared)
}

func (g *Gateway) serveOne(srv *http.Server, ln net.Listener) {
	go func() {
		err := srv.Serve(&gatedListener{Listener: ln, g: g})
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			g.log.Error("gateway: serve", "addr", ln.Addr().String(), "err", err)
		}
	}()
}

// gatedListener refuses LAN connections while sharing is off and tracks the admitted ones so turning sharing off
// can drop them.
type gatedListener struct {
	net.Listener
	g *Gateway
}

func (l *gatedListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if !isLAN(addrIP(c.RemoteAddr())) {
			return c, nil
		}
		if !l.g.lanOn.Load() {
			c.Close()
			continue
		}
		tc := &trackedConn{Conn: c, g: l.g}
		l.g.connMu.Lock()
		l.g.lanConns[tc] = struct{}{}
		l.g.connMu.Unlock()
		if !l.g.lanOn.Load() {
			tc.Close()
			continue
		}
		return tc, nil
	}
}

type trackedConn struct {
	net.Conn
	g    *Gateway
	once sync.Once
}

func (c *trackedConn) Close() error {
	c.once.Do(func() {
		c.g.connMu.Lock()
		delete(c.g.lanConns, c)
		c.g.connMu.Unlock()
	})
	return c.Conn.Close()
}

// ReadFrom keeps sendfile for files served to LAN clients.
func (c *trackedConn) ReadFrom(r io.Reader) (int64, error) {
	if rf, ok := c.Conn.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(c.Conn, r)
}

func (g *Gateway) dropLANConns() {
	g.connMu.Lock()
	conns := make([]*trackedConn, 0, len(g.lanConns))
	for c := range g.lanConns {
		conns = append(conns, c)
	}
	g.connMu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

func (g *Gateway) sawClient(ip string) {
	now := g.now()
	g.seenMu.Lock()
	defer g.seenMu.Unlock()
	g.seen[ip] = now
	if len(g.seen) > 4096 {
		for k, t := range g.seen {
			if now.Sub(t) > ActiveWindow {
				delete(g.seen, k)
			}
		}
	}
}

// ActiveClients counts the distinct LAN clients seen within window.
func (g *Gateway) ActiveClients(window time.Duration) int {
	now := g.now()
	g.seenMu.Lock()
	defer g.seenMu.Unlock()
	n := 0
	for k, t := range g.seen {
		switch {
		case now.Sub(t) <= window:
			n++
		case now.Sub(t) > ActiveWindow && now.Sub(t) > window:
			delete(g.seen, k)
		}
	}
	return n
}
