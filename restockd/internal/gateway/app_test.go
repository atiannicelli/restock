package gateway

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeApp echoes what it got, and answers an Upgrade by echoing one line over the raw connection.
func fakeApp(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "websocket" {
			c, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			rw.Flush()
			line, _ := rw.ReadString('\n')
			fmt.Fprintf(rw, "echo %s", line)
			rw.Flush()
			return
		}
		n, _ := io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		json.NewEncoder(w).Encode(map[string]any{"method": r.Method, "path": r.URL.Path, "query": r.URL.RawQuery,
			"cookie": r.Header.Get("Cookie"), "auth": r.Header.Get("Authorization"), "host": r.Host,
			"xff": r.Header.Get("X-Forwarded-For"), "body": n})
	}))
	t.Cleanup(s.Close)
	return s
}

func withApp(t *testing.T, addr string) *fixture {
	f := newFixture(t, "")
	o := f.g.o
	o.Apps = map[string]App{"/media/": {Addr: addr, Section: "media", Title: "Media", MaxBody: 4096}}
	f.g = New(o)
	f.g.lanOn.Store(true)
	return f
}

func TestAppProxy(t *testing.T) {
	app := fakeApp(t)
	f := withApp(t, strings.TrimPrefix(app.URL, "http://"))

	// A native app on the LAN: POST with no Origin, its own token and cookie, and a body bigger than MaxBodyBytes.
	resp := f.do(req{method: "POST", path: "/media/Users/AuthenticateByName?x=1", remote: lanPeer,
		header: map[string]string{"Authorization": `MediaBrowser Token="t"`,
			"Cookie": "jf=1; " + ClientCookie + "=" + clientID}, body: strings.Repeat("x", 2048)})
	var got map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&got)
	if resp.StatusCode != 200 || got["method"] != "POST" || got["path"] != "/media/Users/AuthenticateByName" ||
		got["query"] != "x=1" || got["auth"] != `MediaBrowser Token="t"` || got["cookie"] != "jf=1" ||
		got["host"] != "restock.local" || got["xff"] != "192.168.1.30" || got["body"] != 2048.0 {
		t.Errorf("LAN POST: %d %v", resp.StatusCode, got)
	}
	if len(resp.Cookies()) != 0 {
		t.Errorf("app paths don't get the client cookie: %v", resp.Cookies())
	}
	if v := resp.Header.Values("X-Frame-Options"); len(v) != 1 || v[0] != "DENY" {
		t.Errorf("X-Frame-Options %v", v)
	}
	if resp.Header.Get("Content-Security-Policy") != contentCSP {
		t.Errorf("CSP %q", resp.Header.Get("Content-Security-Policy"))
	}
	for _, m := range []string{"PUT", "DELETE"} {
		if resp := f.do(req{method: m, path: "/media/Items/1", remote: lanPeer}); resp.StatusCode != 200 {
			t.Errorf("LAN %s: %d", m, resp.StatusCode)
		}
	}

	// OPTIONS reaches the app.
	resp = f.do(req{method: "OPTIONS", path: "/media/System/Info", remote: lanPeer})
	if resp.StatusCode != 200 || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("OPTIONS: %d %v", resp.StatusCode, resp.Header)
	}

	// The app's body limit, and the rest of the gateway is unchanged.
	if resp := f.do(req{method: "POST", path: "/media/x", remote: lanPeer, body: strings.Repeat("x", 5000)}); resp.StatusCode != 413 {
		t.Errorf("over the app's limit: %d", resp.StatusCode)
	}
	if resp := f.do(req{method: "POST", path: "/api/v1/status", remote: lanPeer}); resp.StatusCode != 405 {
		t.Errorf("LAN POST elsewhere: %d", resp.StatusCode)
	}
	if resp := f.do(req{method: "POST", path: "/api/v1/ask/sessions", remote: lanPeer, body: "{}"}); resp.StatusCode != 403 {
		t.Errorf("same-origin rule elsewhere: %d", resp.StatusCode)
	}
	if resp := f.do(req{path: "/media/", remote: lanPeer, header: map[string]string{"Host": "attacker.example.com"}}); resp.StatusCode != 421 {
		t.Errorf("rebinding host: %d", resp.StatusCode)
	}
	if resp := f.do(req{path: "/media"}); !redirect(resp) || resp.Header.Get("Location") != "/media/" {
		t.Errorf("/media: %d", resp.StatusCode)
	}
	f.g.lanOn.Store(false)
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Errorf("LAN request while sharing is off: recovered %v", v)
			}
		}()
		f.do(req{path: "/media/", remote: lanPeer})
	}()
}

func TestAppWebSocket(t *testing.T) {
	app := fakeApp(t)
	f := withApp(t, strings.TrimPrefix(app.URL, "http://"))
	gw := httptest.NewServer(f.g.Handler())
	defer gw.Close()

	c, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "GET /media/socket?api_key=k HTTP/1.1\r\nHost: restock.local\r\nUpgrade: websocket\r\n"+
		"Connection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	fmt.Fprintf(c, "hello\n")
	line, err := br.ReadString('\n')
	if err != nil || line != "echo hello\n" {
		t.Errorf("after upgrade: %q %v", line, err)
	}
}

func TestAppDown(t *testing.T) {
	f := withApp(t, "127.0.0.1:1")
	resp := f.do(req{path: "/media/web/", header: map[string]string{"Accept": "text/html"}})
	if b := bodyOf(t, resp); resp.StatusCode != 503 || !strings.Contains(b, "Media isn't available") || resp.Header.Get("Retry-After") != "30" {
		t.Errorf("down, HTML: %d %q", resp.StatusCode, b)
	}
	resp = f.do(req{path: "/media/System/Info", header: map[string]string{"Accept": "application/json"}})
	var p map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&p)
	if resp.StatusCode != 503 || p["code"] != "section_unavailable" || p["section"] != "media" {
		t.Errorf("down, API: %d %v", resp.StatusCode, p)
	}
}

func TestPortApp(t *testing.T) {
	app := fakeApp(t)
	f := newFixture(t, "")
	o := f.g.o
	o.PortApps = []PortApp{{App: App{Addr: strings.TrimPrefix(app.URL, "http://"), Section: "photos",
		Title: "Photos", MaxBody: -1}}}
	g := New(o)
	g.lanOn.Store(true)
	h := g.portHandler(o.PortApps[0])
	do := func(method, path, remote, host, body string) *http.Response {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		r := httptest.NewRequest(method, "http://restock.local:2283"+path, rd)
		r.RemoteAddr = remote
		if host != "" {
			r.Host = host
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Result()
	}

	// Every path and method goes to the app, with no body limit, no same-origin rule and no client cookie.
	big := strings.Repeat("x", int(DefaultMaxBody)+1)
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH", "OPTIONS"} {
		resp := do(m, "/api/assets", lanPeer, "", big)
		var got map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&got)
		if resp.StatusCode != 200 || got["method"] != m || got["path"] != "/api/assets" || got["body"] != float64(len(big)) {
			t.Errorf("%s: %d %v", m, resp.StatusCode, got)
		}
		if len(resp.Cookies()) != 0 {
			t.Errorf("%s set cookies %v", m, resp.Cookies())
		}
	}
	if resp := do("GET", "/", lanPeer, "attacker.example.com:2283", ""); resp.StatusCode != 421 {
		t.Errorf("rebinding host: %d", resp.StatusCode)
	}
	g.lanOn.Store(false)
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Errorf("LAN request while sharing is off: recovered %v", v)
			}
		}()
		do("GET", "/", lanPeer, "", "")
	}()
	if resp := do("GET", "/api/server/ping", loop, "", ""); resp.StatusCode != 200 {
		t.Errorf("loopback while sharing is off: %d", resp.StatusCode)
	}
}

func TestPortAppListens(t *testing.T) {
	app := fakeApp(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	f := newFixture(t, "")
	o := f.g.o
	c := *o.Config
	c.GatewayPort, c.GatewayFallbackPort = 0, 0
	o.Config = &c
	o.PortApps = []PortApp{{Port: port, App: App{Addr: strings.TrimPrefix(app.URL, "http://"), Section: "photos"}}}
	g := New(o)
	if err := g.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := g.AppPorts()["photos"]; got != port {
		t.Fatalf("AppPorts %v", g.AppPorts())
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/server/ping", port))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET: %v %v", resp, err)
	}
	resp.Body.Close()
	g.Close()
	if len(g.AppPorts()) != 0 {
		t.Errorf("still listening after Close: %v", g.AppPorts())
	}
}

func TestMapCORS(t *testing.T) {
	f := newFixture(t, "")
	f.g.lanOn.Store(true)
	resp := f.do(req{path: "/maps/data/" + stockID + "/buildings.pmtiles", remote: lanPeer,
		header: map[string]string{"Origin": "http://restock.local:2283", "Range": "bytes=0-9"}})
	if resp.StatusCode != 206 || resp.Header.Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(resp.Header.Get("Access-Control-Expose-Headers"), "Content-Range") {
		t.Errorf("tiles: %d %v", resp.StatusCode, resp.Header)
	}
	resp = f.do(req{method: "OPTIONS", path: "/maps/assets/fonts/x.pbf", remote: lanPeer,
		header: map[string]string{"Origin": "http://restock.local:2283", "Access-Control-Request-Headers": "range"}})
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(resp.Header.Get("Access-Control-Allow-Headers"), "Range") {
		t.Errorf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
	if resp := f.do(req{path: "/api/v1/status"}); resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("CORS outside the maps")
	}
}
