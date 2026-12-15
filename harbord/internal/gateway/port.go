package gateway

import (
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// PortApp is a web app the gateway serves on a port of its own, for an app that can't run under a path prefix
// (Immich). Every path on the port goes to the app.
//
// The port listens on all interfaces and admits LAN clients only while sharing is on, like the main port. Requests
// get the LAN gate, the host check and the access log; any method and WebSocket upgrades pass, nothing else is
// added or checked, and bodies are limited by App.MaxBody, where a negative MaxBody means no limit (phone backups
// upload whole videos).
type PortApp struct {
	Port int
	App
}

type portServer struct {
	app PortApp
	srv *http.Server
	ln  net.Listener
}

// startPorts binds the port apps not yet bound. A port that can't be bound is logged and tried again by the next
// SetLAN. Called with g.mu held.
func (g *Gateway) startPorts() {
	if g.ports == nil {
		g.ports = map[int]*portServer{}
	}
	for _, pa := range g.o.PortApps {
		if pa.Port <= 0 || g.ports[pa.Port] != nil {
			continue
		}
		ln, err := listen(":" + strconv.Itoa(pa.Port))
		if err != nil {
			g.log.Warn("gateway: can't listen for an app", "section", pa.Section, "port", pa.Port, "err", err)
			continue
		}
		ps := &portServer{app: pa, ln: ln, srv: &http.Server{
			Handler:           g.portHandler(pa),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    64 << 10,
			ErrorLog:          slog.NewLogLogger(g.log.Handler(), slog.LevelDebug),
		}}
		g.ports[pa.Port] = ps
		g.serveOne(ps.srv, ln)
		g.log.Info("gateway: listening for an app", "section", pa.Section, "port", pa.Port)
	}
}

// closePorts stops the port apps. Called with g.mu held.
func (g *Gateway) closePorts() {
	for port, ps := range g.ports {
		_ = ps.srv.Close()
		delete(g.ports, port)
	}
}

// AppPorts returns the ports the port apps are listening on, by section.
func (g *Gateway) AppPorts() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]int{}
	for port, ps := range g.ports {
		out[ps.app.Section] = port
	}
	return out
}

func (g *Gateway) portHandler(pa PortApp) http.Handler {
	proxy := g.appProxy(pa.App)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ip := RemoteIP(r)
		lan := isLAN(ip)
		if lan && !g.lanOn.Load() {
			panic(http.ErrAbortHandler)
		}
		if lan {
			g.sawClient(ip.String())
		}
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		defer func() { g.logRequest(r, rec, lan, start) }()
		if !g.knownHost(r.Host) {
			problem.Write(rec, r, problem.New(http.StatusMisdirectedRequest, "bad_request",
				"This server only answers to harbor.local, its IP addresses and local names."))
			return
		}
		limit := pa.MaxBody
		if limit == 0 {
			limit = g.o.MaxBodyBytes
		}
		if limit > 0 && r.ContentLength != 0 && r.Body != nil && r.Body != http.NoBody {
			if r.ContentLength > limit {
				problem.Write(rec, r, problem.New(http.StatusRequestEntityTooLarge, "file_too_large",
					"The request body is too large."))
				return
			}
			r.Body = http.MaxBytesReader(rec, r.Body, limit)
		}
		proxy.ServeHTTP(rec, r)
	})
}
