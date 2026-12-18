package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
)

const (
	loop     = "127.0.0.1:50000"
	lanPeer  = "192.168.1.30:50000"
	storeID  = "stk_01JDX0000000000000000000AB"
	otherID  = "stk_01JDX0000000000000000000CD"
	clientID = "0123456789abcdef0123456789abcdef"
)

// testDir makes a fixture directory inside the package directory.
func testDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp(".", ".testdir-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	abs, err := filepath.Abs(d)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

type portalSpy struct {
	last   *http.Request
	body   int
	client string
}

func (p *portalSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.last = r
	p.client = ClientID(r)
	n, err := io.Copy(io.Discard, r.Body)
	p.body = int(n)
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"path":"`+r.URL.Path+`"}`)
}

type fixture struct {
	g      *Gateway
	portal *portalSpy
	maps   string
	assets string
	files  string
	source string
}

func newFixture(t *testing.T, kiwix string) *fixture {
	t.Helper()
	dir := testDir(t)
	f := &fixture{portal: &portalSpy{}, maps: filepath.Join(dir, "maps"), assets: filepath.Join(dir, "assets"),
		files: filepath.Join(dir, "files"), source: filepath.Join(dir, "runtime", "source")}
	tiles := make([]byte, 4096)
	for i := range tiles {
		tiles[i] = byte(i % 251)
	}
	write(t, filepath.Join(f.maps, "buildings.pmtiles"), string(tiles))
	write(t, filepath.Join(f.assets, "fonts", "Noto Sans Regular", "0-255.pbf"), "glyphs")
	write(t, filepath.Join(f.files, "book.pdf"), "%PDF-1.7 book")
	write(t, filepath.Join(f.files, "sub", "notes.txt"), "notes")
	write(t, filepath.Join(f.files, "page.html"), "<script>alert(1)</script>")
	write(t, filepath.Join(f.files, ".secret"), "hidden")
	write(t, filepath.Join(f.files, "source", "book-src.tar.gz"), "book source")
	write(t, filepath.Join(f.source, "tools-1.0-source.tar.xz"), "tools source")
	write(t, filepath.Join(dir, "runtime", "kiwix-serve"), "binary")
	write(t, filepath.Join(dir, "outside.txt"), "outside")
	if err := os.Symlink(filepath.Join(dir, "outside.txt"), filepath.Join(f.files, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("book.pdf", filepath.Join(f.files, "alias.pdf")); err != nil {
		t.Fatal(err)
	}
	if kiwix == "" {
		kiwix = "127.0.0.1:1"
	}
	spa := fstest.MapFS{
		"index.html":        {Data: []byte("<!doctype html><title>Snug Harbor</title>")},
		"assets/app-abc.js": {Data: []byte("console.log(1)")},
		"favicon.svg":       {Data: []byte("<svg/>")},
	}
	f.g = New(Options{
		Config: &config.Config{BindHost: "127.0.0.1"}, Portal: f.portal, KiwixAddr: kiwix, SPA: spa,
		MapFile: func(id, theme string) (string, bool) {
			if id != storeID {
				return "", false
			}
			p := filepath.Join(f.maps, theme+".pmtiles")
			_, err := os.Stat(p)
			return p, err == nil
		},
		MapAssetsDir: func() string { return f.assets },
		FilesDir: func(id string) (string, bool) {
			return f.files, id == storeID
		},
		SourceDir: func(id string) (string, bool) {
			return f.source, id == otherID
		},
		MaxBodyBytes: 1024, MaxUploadBytes: 8192,
		Log: slog.New(slog.DiscardHandler),
	})
	return f
}

type req struct {
	method, path, remote string
	header               map[string]string
	body                 string
}

func (f *fixture) do(r req) *http.Response {
	if r.method == "" {
		r.method = http.MethodGet
	}
	if r.remote == "" {
		r.remote = loop
	}
	var body io.Reader
	if r.body != "" {
		body = strings.NewReader(r.body)
	}
	hr := httptest.NewRequest(r.method, "http://harbor.local"+r.path, body)
	hr.RemoteAddr = r.remote
	for k, v := range r.header {
		if k == "Host" {
			hr.Host = v
			continue
		}
		hr.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.g.Handler().ServeHTTP(rec, hr)
	return rec.Result()
}

func bodyOf(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func problemCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	var p struct{ Code string }
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/problem+json") {
		t.Errorf("content type %q", ct)
	}
	_ = json.NewDecoder(resp.Body).Decode(&p)
	return p.Code
}

func TestPolicy(t *testing.T) {
	p := DefaultPolicy
	cases := []struct {
		method, path, remote string
		want                 bool
	}{
		{"GET", "/api/v1/status", lanPeer, true},
		{"HEAD", "/library/content/x", lanPeer, true},
		{"OPTIONS", "/api/v1/status", lanPeer, true},
		{"POST", "/api/v1/status", lanPeer, false},
		{"PATCH", "/api/v1/settings", lanPeer, false},
		{"DELETE", "/files/x", lanPeer, false},
		{"PUT", "/library/x", lanPeer, false},
		{"POST", "/api/v1/ask/sessions", lanPeer, true},
		{"POST", "/api/v1/ask/sessions/ses_1/documents", lanPeer, true},
		{"DELETE", "/api/v1/ask/sessions/ses_1", "[fe80::1%en0]:5000", true},
		{"POST", "/api/v1/ask", lanPeer, false},
		{"POST", "/api/v1/askme", lanPeer, false},
		{"POST", "/api/v1/status", loop, true},
		{"DELETE", "/anything", "[::1]:5000", true},
		{"POST", "/api/v1/status", "garbage", false},
		{"TRACE", "/", loop, false},
		{"CONNECT", "/", lanPeer, false},
	}
	for _, c := range cases {
		if got := p.Allowed(c.method, c.path, c.remote); got != c.want {
			t.Errorf("%s %s from %s: %v, want %v", c.method, c.path, c.remote, got, c.want)
		}
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		host, origin, site string
		want               bool
	}{
		{"harbor.local", "http://harbor.local", "", true},
		{"harbor.local:8080", "http://harbor.local:8080", "", true},
		{"harbor.local", "http://harbor.local:80", "", true},
		{"HARBOR.local", "http://harbor.local", "", true},
		{"192.168.1.20", "http://192.168.1.20", "", true},
		{"harbor.local", "http://evil.example", "", false},
		{"harbor.local:8080", "http://harbor.local", "", false},
		{"harbor.local", "null", "", false},
		{"harbor.local", "", "", false},
		{"harbor.local", "", "same-origin", true},
		{"harbor.local", "", "cross-site", false},
		{"[fe80::1]:8080", "http://[fe80::1]:8080", "", true},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "/", nil)
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if got := SameOrigin(r); got != c.want {
			t.Errorf("host %q origin %q site %q: %v", c.host, c.origin, c.site, got)
		}
	}
}

func TestKnownHost(t *testing.T) {
	g := New(Options{Config: &config.Config{}, ExtraHosts: []string{"harbor.example.org", ".myhome.net"},
		SPA: fstest.MapFS{}, Log: slog.New(slog.DiscardHandler)})
	for host, want := range map[string]bool{
		"harbor.local": true, "harbor-2.local.": true, "harbor.local:8080": true, "192.168.1.20": true,
		"192.168.1.20:80": true, "[fe80::1]:80": true, "localhost:18080": true, "macmini": true, "": true,
		"harbor.home.arpa": true, "nas.lan": true, "harbor.example.org": true, "a.myhome.net": true,
		"evil.example.com": false, "harbor.local.evil.com": false, "example.org": false,
	} {
		if got := g.knownHost(host); got != want {
			t.Errorf("%q: %v", host, got)
		}
	}
}

func TestLANRules(t *testing.T) {
	f := newFixture(t, "")
	f.g.lanOn.Store(true)
	origin := map[string]string{"Origin": "http://harbor.local"}

	resp := f.do(req{method: "POST", path: "/api/v1/status", remote: lanPeer, header: origin})
	if resp.StatusCode != 405 || problemCode(t, resp) != "method_not_allowed" || resp.Header.Get("Allow") != "GET, HEAD, OPTIONS" {
		t.Errorf("LAN POST status: %d allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	resp = f.do(req{method: "DELETE", path: "/files/" + storeID + "/book.pdf", remote: lanPeer, header: origin})
	if resp.StatusCode != 405 {
		t.Errorf("LAN DELETE file: %d", resp.StatusCode)
	}
	resp = f.do(req{method: "POST", path: "/api/v1/ask/sessions", remote: lanPeer, header: origin, body: "{}"})
	if resp.StatusCode != 200 || f.portal.last.URL.Path != "/api/v1/ask/sessions" {
		t.Errorf("LAN Ask POST: %d", resp.StatusCode)
	}
	resp = f.do(req{method: "POST", path: "/api/v1/ask/sessions", remote: lanPeer, body: "{}"})
	if resp.StatusCode != 403 || problemCode(t, resp) != "cross_origin" {
		t.Errorf("LAN Ask POST without Origin: %d", resp.StatusCode)
	}
	resp = f.do(req{method: "POST", path: "/api/v1/ask/sessions", remote: loop,
		header: map[string]string{"Origin": "http://evil.example"}})
	if resp.StatusCode != 403 {
		t.Errorf("cross-origin POST from the Mac: %d", resp.StatusCode)
	}
	resp = f.do(req{method: "POST", path: "/api/v1/status", remote: loop, header: map[string]string{"Sec-Fetch-Site": "same-origin"}})
	if resp.StatusCode != 200 {
		t.Errorf("Mac POST passes to the portal: %d", resp.StatusCode)
	}
	resp = f.do(req{method: "OPTIONS", path: "/api/v1/ask/sessions", remote: lanPeer})
	if resp.StatusCode != 204 || !strings.Contains(resp.Header.Get("Allow"), "POST") {
		t.Errorf("OPTIONS: %d %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	resp = f.do(req{method: "TRACE", path: "/", remote: loop})
	if resp.StatusCode != 405 {
		t.Errorf("TRACE: %d", resp.StatusCode)
	}
	if n := f.g.ActiveClients(ActiveWindow); n != 1 {
		t.Errorf("active clients %d", n)
	}

	// The admin API is never on the gateway: /v1/* is just a portal route.
	resp = f.do(req{path: "/v1/system", remote: lanPeer})
	if b := bodyOf(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "<title>Snug Harbor</title>") {
		t.Errorf("/v1/system: %d %q", resp.StatusCode, b)
	}

	resp = f.do(req{path: "/", remote: lanPeer, header: map[string]string{"Host": "attacker.example.com"}})
	if resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("rebinding host: %d", resp.StatusCode)
	}

	f.g.lanOn.Store(false)
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Errorf("LAN request while sharing is off: recovered %v", v)
			}
		}()
		f.do(req{path: "/", remote: lanPeer})
	}()
}

func TestLegacyClientCookieKeepsItsID(t *testing.T) {
	f := newFixture(t, "")
	resp := f.do(req{path: "/api/v1/ask", header: map[string]string{"Cookie": LegacyClientCookie + "=" + clientID}})
	if len(resp.Cookies()) != 0 || f.portal.client != clientID {
		t.Errorf("legacy cookie: set %v, client %q", resp.Cookies(), f.portal.client)
	}
	// With both, the new name wins.
	other := strings.Repeat("a", 32)
	f.do(req{path: "/api/v1/ask", header: map[string]string{"Cookie": LegacyClientCookie + "=" + other + "; " + ClientCookie + "=" + clientID}})
	if f.portal.client != clientID {
		t.Errorf("new cookie should win, got %q", f.portal.client)
	}
}

func TestClientCookie(t *testing.T) {
	f := newFixture(t, "")
	resp := f.do(req{path: "/api/v1/ask"})
	cs := resp.Cookies()
	if len(cs) != 1 || cs[0].Name != ClientCookie || !validClientID(cs[0].Value) || !cs[0].HttpOnly ||
		cs[0].SameSite != http.SameSiteStrictMode || cs[0].MaxAge != 31536000 || cs[0].Path != "/" {
		t.Fatalf("cookie %+v", cs)
	}
	if f.portal.client != "" {
		t.Error("ClientID without a cookie should be empty")
	}
	resp = f.do(req{path: "/api/v1/ask", header: map[string]string{"Cookie": ClientCookie + "=" + clientID}})
	if len(resp.Cookies()) != 0 || f.portal.client != clientID {
		t.Errorf("valid cookie: set %v, client %q", resp.Cookies(), f.portal.client)
	}
	resp = f.do(req{path: "/", header: map[string]string{"Cookie": ClientCookie + "=nope"}})
	if len(resp.Cookies()) != 1 {
		t.Error("an invalid cookie is replaced")
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = lanPeer
	if ClientKey(r) != "ip:192.168.1.30" {
		t.Errorf("key %q", ClientKey(r))
	}
	r.AddCookie(&http.Cookie{Name: ClientCookie, Value: clientID})
	if ClientKey(r) != "client:"+clientID {
		t.Errorf("key %q", ClientKey(r))
	}
}

func TestBodyLimits(t *testing.T) {
	f := newFixture(t, "")
	origin := map[string]string{"Origin": "http://harbor.local"}
	resp := f.do(req{method: "POST", path: "/api/v1/ask/sessions", header: origin, body: strings.Repeat("x", 2048)})
	if resp.StatusCode != 413 {
		t.Errorf("large JSON body: %d", resp.StatusCode)
	}
	resp = f.do(req{method: "POST", path: "/api/v1/ask/sessions/ses_1/documents", header: origin, body: strings.Repeat("x", 4096)})
	if resp.StatusCode != 200 || f.portal.body != 4096 {
		t.Errorf("upload: %d, %d bytes", resp.StatusCode, f.portal.body)
	}
	resp = f.do(req{method: "POST", path: "/api/v1/ask/sessions/ses_1/documents", header: origin, body: strings.Repeat("x", 9000)})
	if resp.StatusCode != 413 {
		t.Errorf("large upload: %d", resp.StatusCode)
	}

	// Without a Content-Length, the body is cut off by MaxBytesReader instead.
	hr := httptest.NewRequest("POST", "http://harbor.local/api/v1/ask/sessions", io.MultiReader(strings.NewReader(strings.Repeat("y", 4096))))
	hr.ContentLength = -1
	hr.Header.Set("Origin", "http://harbor.local")
	hr.RemoteAddr = loop
	rec := httptest.NewRecorder()
	f.g.Handler().ServeHTTP(rec, hr)
	if rec.Code != 413 || f.portal.body > 1024 {
		t.Errorf("chunked body: %d after %d bytes", rec.Code, f.portal.body)
	}
}

func TestSecurityHeaders(t *testing.T) {
	f := newFixture(t, "")
	resp := f.do(req{path: "/"})
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Referrer-Policy") != "no-referrer" ||
		resp.Header.Get("Content-Security-Policy") != appCSP || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("portal headers %v", resp.Header)
	}
	resp = f.do(req{path: "/files/" + storeID + "/book.pdf"})
	if resp.Header.Get("Content-Security-Policy") != contentCSP || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("content headers %v", resp.Header)
	}
}

func TestSPA(t *testing.T) {
	f := newFixture(t, "")
	resp := f.do(req{path: "/"})
	etag := resp.Header.Get("ETag")
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-cache" || etag == "" ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("index: %d %v", resp.StatusCode, resp.Header)
	}
	resp = f.do(req{path: "/", header: map[string]string{"If-None-Match": etag}})
	if resp.StatusCode != 304 {
		t.Errorf("revalidate index: %d", resp.StatusCode)
	}
	resp = f.do(req{path: "/assets/app-abc.js"})
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" ||
		!strings.Contains(resp.Header.Get("Content-Type"), "javascript") {
		t.Errorf("asset: %d %v", resp.StatusCode, resp.Header)
	}
	for _, p := range []string{"/assets/missing.js", "/missing.png", "/.env", "/assets/../.env", "/assets/"} {
		if resp := f.do(req{path: p}); resp.StatusCode != 404 && !redirect(resp) {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	resp = f.do(req{path: "/library-page/route"})
	if resp.StatusCode != 200 || !strings.Contains(bodyOf(t, resp), "Snug Harbor") {
		t.Errorf("client route: %d", resp.StatusCode)
	}
	if resp := f.do(req{path: "/favicon.svg"}); resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/svg+xml" {
		t.Errorf("favicon: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if resp := f.do(req{method: "POST", path: "/", header: map[string]string{"Origin": "http://harbor.local"}}); resp.StatusCode != 405 {
		t.Errorf("POST /: %d", resp.StatusCode)
	}
}

func TestMapData(t *testing.T) {
	f := newFixture(t, "")
	path := "/maps/data/" + storeID + "/buildings.pmtiles"
	resp := f.do(req{path: path, header: map[string]string{"Range": "bytes=0-126"}})
	b := bodyOf(t, resp)
	etag := resp.Header.Get("ETag")
	if resp.StatusCode != 206 || len(b) != 127 || resp.Header.Get("Content-Type") != "application/vnd.pmtiles" ||
		resp.Header.Get("Content-Range") != "bytes 0-126/4096" || etag == "" || resp.Header.Get("Last-Modified") == "" ||
		resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("range: %d len %d %v", resp.StatusCode, len(b), resp.Header)
	}
	if b[100] != byte(100%251) {
		t.Error("range content")
	}
	resp = f.do(req{path: path, header: map[string]string{"Range": "bytes=1000-1009", "If-Range": etag}})
	if resp.StatusCode != 206 || bodyOf(t, resp) != string(mustRead(t, filepath.Join(f.maps, "buildings.pmtiles"))[1000:1010]) {
		t.Errorf("If-Range match: %d", resp.StatusCode)
	}
	resp = f.do(req{path: path, header: map[string]string{"Range": "bytes=1000-1009", "If-Range": `"stale"`}})
	if resp.StatusCode != 200 || len(bodyOf(t, resp)) != 4096 {
		t.Errorf("If-Range mismatch: %d", resp.StatusCode)
	}
	resp = f.do(req{path: path, header: map[string]string{"If-None-Match": etag}})
	if resp.StatusCode != 304 {
		t.Errorf("If-None-Match: %d", resp.StatusCode)
	}
	resp = f.do(req{method: "HEAD", path: path})
	if resp.StatusCode != 200 || resp.Header.Get("Content-Length") != "4096" {
		t.Errorf("HEAD: %d %v", resp.StatusCode, resp.Header)
	}
	for _, p := range []string{
		"/maps/data/" + otherID + "/buildings.pmtiles",
		"/maps/data/" + storeID + "/missing.pmtiles",
		"/maps/data/" + storeID + "/buildings.mbtiles",
		"/maps/data/" + storeID + "/..%2fbuildings.pmtiles",
		"/maps/data/not-a-stores/buildings.pmtiles",
		"/maps/data/" + storeID + "/Buildings.pmtiles",
		"/maps/other",
	} {
		if resp := f.do(req{path: p}); resp.StatusCode != 404 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	resp = f.do(req{path: "/maps/assets/fonts/Noto%20Sans%20Regular/0-255.pbf"})
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-protobuf" || bodyOf(t, resp) != "glyphs" {
		t.Errorf("glyphs: %d %v", resp.StatusCode, resp.Header)
	}
	for _, p := range []string{"/maps/assets/", "/maps/assets/fonts", "/maps/assets/../maps/buildings.pmtiles", "/maps/assets/%2e%2e/maps/buildings.pmtiles"} {
		if resp := f.do(req{path: p}); resp.StatusCode != 404 && !redirect(resp) {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
}

func redirect(resp *http.Response) bool { return resp.StatusCode >= 300 && resp.StatusCode < 400 }

func mustRead(t *testing.T, p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFiles(t *testing.T) {
	f := newFixture(t, "")
	base := "/files/" + storeID + "/"
	resp := f.do(req{path: base + "book.pdf"})
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/pdf" || bodyOf(t, resp) != "%PDF-1.7 book" {
		t.Errorf("pdf: %d %v", resp.StatusCode, resp.Header)
	}
	resp = f.do(req{path: base + "alias.pdf"})
	if resp.StatusCode != 200 {
		t.Errorf("symlink inside the root: %d", resp.StatusCode)
	}
	resp = f.do(req{path: base + "page.html"})
	if !strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("html is sandboxed: %v", resp.Header)
	}
	resp = f.do(req{path: base})
	listing := bodyOf(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(listing, `href="book.pdf"`) || !strings.Contains(listing, `href="sub/"`) ||
		strings.Contains(listing, "secret") || strings.Contains(listing, "escape") {
		t.Errorf("listing: %d\n%s", resp.StatusCode, listing)
	}
	resp = f.do(req{path: base + "sub"})
	if resp.StatusCode != 301 || resp.Header.Get("Location") != base+"sub/" {
		t.Errorf("dir without slash: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, p := range []string{
		base + ".secret", base + "escape.txt", base + "../outside.txt", base + "%2e%2e/outside.txt",
		base + "sub/..%2f..%2foutside.txt", base + "book.pdf/", base + "missing", "/files/" + otherID + "/book.pdf",
		"/files/nope/book.pdf",
	} {
		resp := f.do(req{path: p})
		if resp.StatusCode == 200 {
			t.Errorf("%s: served %q", p, bodyOf(t, resp))
		}
	}
	// Source code stowed with a non-files item is served from its source folder only.
	resp = f.do(req{path: "/files/" + otherID + "/source/tools-1.0-source.tar.xz"})
	if b := bodyOf(t, resp); resp.StatusCode != 200 || b != "tools source" {
		t.Errorf("stowed source: %d %q", resp.StatusCode, b)
	}
	for _, p := range []string{"/files/" + otherID + "/kiwix-serve", "/files/" + otherID + "/source/../kiwix-serve",
		"/files/" + otherID + "/source/%2e%2e/kiwix-serve"} {
		if resp := f.do(req{path: p}); resp.StatusCode == 200 {
			t.Errorf("%s: served %q", p, bodyOf(t, resp))
		}
	}
	resp = f.do(req{path: base + "source/book-src.tar.gz"})
	if b := bodyOf(t, resp); resp.StatusCode != 200 || b != "book source" {
		t.Errorf("files item source folder: %d %q", resp.StatusCode, b)
	}
	if resp := f.do(req{path: "/files"}); resp.StatusCode != 302 || resp.Header.Get("Location") != "/#/files" {
		t.Errorf("/files: %d", resp.StatusCode)
	}
	if resp := f.do(req{path: "/files/" + storeID}); !redirect(resp) || resp.Header.Get("Location") != "/files/"+storeID+"/" {
		t.Errorf("/files/{id}: %d", resp.StatusCode)
	}
}

func TestKiwixProxy(t *testing.T) {
	kiwix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Security-Policy", "default-src 'self' 'unsafe-inline'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		fmt.Fprintf(w, "path=%s query=%s cookie=%q", r.URL.Path, r.URL.RawQuery, r.Header.Get("Cookie"))
	}))
	defer kiwix.Close()
	f := newFixture(t, strings.TrimPrefix(kiwix.URL, "http://"))
	resp := f.do(req{path: "/library/content/wikipedia_en_all/A/Water?x=1",
		header: map[string]string{"Cookie": ClientCookie + "=" + clientID}})
	b := bodyOf(t, resp)
	if resp.StatusCode != 200 || b != `path=/library/content/wikipedia_en_all/A/Water query=x=1 cookie=""` {
		t.Errorf("proxy: %d %q", resp.StatusCode, b)
	}
	if v := resp.Header.Values("X-Content-Type-Options"); len(v) != 1 {
		t.Errorf("duplicated nosniff %v", v)
	}
	if v := resp.Header.Values("Content-Security-Policy"); len(v) != 1 || v[0] != "default-src 'self' 'unsafe-inline'" {
		t.Errorf("book pages must carry only kiwix-serve's policy: %v", v)
	}
	if v := resp.Header.Values("X-Frame-Options"); len(v) != 0 {
		t.Errorf("book pages X-Frame-Options %v", v)
	}
	if resp := f.do(req{path: "/library"}); !redirect(resp) || resp.Header.Get("Location") != "/library/" {
		t.Errorf("/library: %d", resp.StatusCode)
	}

	kiwix.Close()
	resp = f.do(req{path: "/library/content/x", header: map[string]string{"Accept": "text/html,*/*"}})
	if resp.StatusCode != 503 || !strings.Contains(bodyOf(t, resp), "isn't available") || resp.Header.Get("Retry-After") != "30" {
		t.Errorf("down, HTML: %d", resp.StatusCode)
	}
	resp = f.do(req{path: "/library/search?pattern=water", header: map[string]string{"Accept": "application/json"}})
	var p map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&p)
	if resp.StatusCode != 503 || p["code"] != "section_unavailable" || p["section"] != "library" || p["reason"] != "service_down" {
		t.Errorf("down, API: %d %v", resp.StatusCode, p)
	}
}

func TestPortalMissing(t *testing.T) {
	g := New(Options{Config: &config.Config{}, SPA: fstest.MapFS{}, Log: slog.New(slog.DiscardHandler)})
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "http://127.0.0.1/api/v1/status", nil)
	r.RemoteAddr = loop
	g.Handler().ServeHTTP(rec, r)
	if rec.Code != 503 {
		t.Errorf("no portal: %d", rec.Code)
	}
}

func TestAppSameOriginFrameHeaders(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/page") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<script>{"__zipContentPort":"8707"}</script>`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer backend.Close()
	addr := strings.TrimPrefix(backend.URL, "http://")
	g := New(Options{
		Config: &config.Config{},
		SPA:    fstest.MapFS{},
		Apps: map[string]App{
			"/learn/": {
				Addr: addr, Section: "learn", Title: "Learn", SameOriginFrame: true,
				HTMLReplace: map[string]string{`"__zipContentPort":"8707"`: `"__zipContentPort":""`},
			},
			"/learn-zip/": {Addr: addr, Section: "learn", Title: "Learn", SameOriginFrame: true},
			"/media/":     {Addr: addr, Section: "media", Title: "Media"},
		},
		Log: slog.New(slog.DiscardHandler),
	})

	reqHTML := httptest.NewRequest("GET", "http://127.0.0.1/learn/page", nil)
	reqHTML.RemoteAddr = loop
	recHTML := httptest.NewRecorder()
	g.Handler().ServeHTTP(recHTML, reqHTML)
	if recHTML.Code != 200 || recHTML.Body.String() != `<script>{"__zipContentPort":""}</script>` {
		t.Errorf("HTMLReplace = %d %q", recHTML.Code, recHTML.Body.String())
	}

	req1 := httptest.NewRequest("GET", "http://127.0.0.1/learn-zip/content/static/sandbox/index.html", nil)
	req1.RemoteAddr = loop
	rec1 := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec1, req1)
	if rec1.Code != 200 || rec1.Header().Get("Content-Security-Policy") != sameOriginFrameCSP || rec1.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("SameOriginFrame headers = %d CSP=%q XFO=%q", rec1.Code, rec1.Header().Get("Content-Security-Policy"), rec1.Header().Get("X-Frame-Options"))
	}

	req2 := httptest.NewRequest("GET", "http://127.0.0.1/media/web/", nil)
	req2.RemoteAddr = loop
	rec2 := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != 200 || rec2.Header().Get("Content-Security-Policy") != contentCSP || rec2.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("default app headers = %d CSP=%q XFO=%q", rec2.Code, rec2.Header().Get("Content-Security-Policy"), rec2.Header().Get("X-Frame-Options"))
	}
}

// freePort returns a port that was free on 127.0.0.1 and on all interfaces a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	for range 20 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		if port < 1024 {
			continue
		}
		if w, err := net.Listen("tcp", ":"+strconv.Itoa(port)); err == nil {
			w.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

// lanIP returns one of this machine's non-loopback IPv4 addresses.
func lanIP(t *testing.T) string {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok && ip.Unmap().Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return ip.Unmap().String()
			}
		}
	}
	t.Skip("no LAN address on this machine")
	return ""
}

func newLive(t *testing.T, port, fallback int) *fixture {
	f := newFixture(t, "")
	f.g.o.Config = &config.Config{BindHost: "127.0.0.1", GatewayPort: port, GatewayFallbackPort: fallback}
	f.g.wantPort = port
	t.Cleanup(func() { f.g.Close() })
	return f
}

func get(client *http.Client, url string) (int, error) {
	resp, err := client.Get(url)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode, nil
}

func TestListenersLoopbackAndLAN(t *testing.T) {
	ip := lanIP(t)
	port := freePort(t)
	f := newLive(t, port, freePort(t))
	if err := f.g.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.g.Port() != port || f.g.LoopbackURL() != fmt.Sprintf("http://127.0.0.1:%d/", port) {
		t.Fatalf("port %d url %s", f.g.Port(), f.g.LoopbackURL())
	}
	client := &http.Client{Timeout: 3 * time.Second}
	lanURL := fmt.Sprintf("http://%s:%d/", ip, port)
	if code, err := get(client, f.g.LoopbackURL()); err != nil || code != 200 {
		t.Fatalf("loopback: %d %v", code, err)
	}
	if _, err := get(client, lanURL); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("LAN while sharing is off: %v", err)
	}

	if err := f.g.SetLAN(true); err != nil {
		t.Fatal(err)
	}
	if !f.g.LANEnabled() {
		t.Error("LANEnabled")
	}
	if code, err := get(client, lanURL); err != nil || code != 200 {
		t.Fatalf("LAN while sharing is on: %d %v", code, err)
	}
	if code, err := get(client, f.g.LoopbackURL()); err != nil || code != 200 {
		t.Fatalf("loopback while sharing is on: %d %v", code, err)
	}
	if f.g.ActiveClients(ActiveWindow) != 1 {
		t.Errorf("active clients %d", f.g.ActiveClients(ActiveWindow))
	}

	// An open keep-alive connection from the LAN is dropped when sharing goes off.
	c, err := net.Dial("tcp", net.JoinHostPort(ip, strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: harbor.local\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("raw LAN request: %v", err)
	}
	io.Copy(io.Discard, resp.Body)

	if err := f.g.SetLAN(false); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: harbor.local\r\n\r\n")
	if _, err := http.ReadResponse(br, nil); err == nil {
		t.Error("the LAN connection survived turning sharing off")
	}
	if _, err := get(&http.Client{Timeout: 3 * time.Second}, lanURL); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("LAN after sharing off: %v", err)
	}
	if code, err := get(client, f.g.LoopbackURL()); err != nil || code != 200 {
		t.Errorf("loopback after sharing off: %d %v", code, err)
	}
}

func TestSharedListener(t *testing.T) {
	ip := lanIP(t)
	port := freePort(t)
	f := newLive(t, port, 0)
	f.g.forceShared = true
	if err := f.g.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	lanURL := fmt.Sprintf("http://%s:%d/", ip, port)
	if code, err := get(client, f.g.LoopbackURL()); err != nil || code != 200 {
		t.Fatalf("loopback: %d %v", code, err)
	}
	if _, err := get(client, lanURL); err == nil {
		t.Error("LAN served while sharing is off")
	}
	f.g.SetLAN(true)
	if code, err := get(client, lanURL); err != nil || code != 200 {
		t.Errorf("LAN while sharing is on: %d %v", code, err)
	}
	f.g.SetLAN(false)
	if _, err := get(client, lanURL); err == nil {
		t.Error("LAN served after sharing off")
	}
}

func TestFallbackAndSetPort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port
	fallback := freePort(t)
	f := newLive(t, busyPort, fallback)
	f.g.SetLAN(false)
	if err := f.g.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.g.Port() != fallback {
		t.Fatalf("port %d, want the fallback %d", f.g.Port(), fallback)
	}

	next := freePort(t)
	if err := f.g.SetPort(next); err != nil {
		t.Fatal(err)
	}
	if f.g.Port() != next {
		t.Fatalf("after SetPort: %d", f.g.Port())
	}
	client := &http.Client{Timeout: 3 * time.Second}
	if code, err := get(client, f.g.LoopbackURL()); err != nil || code != 200 {
		t.Errorf("new port: %d %v", code, err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := get(client, fmt.Sprintf("http://127.0.0.1:%d/", fallback)); err == nil {
		t.Error("old port still served")
	}

	// A busy preferred port while running falls back again; with the fallback busy too, the gateway stays put.
	if err := f.g.SetPort(busyPort); err != nil || f.g.Port() != fallback {
		t.Errorf("busy port: %v, port %d", err, f.g.Port())
	}
	var fb net.Listener
	for deadline := time.Now().Add(3 * time.Second); ; {
		if fb, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", next)); err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer fb.Close()
	f.g.o.Config.GatewayFallbackPort = next
	if err := f.g.SetPort(busyPort); err == nil || f.g.Port() != fallback {
		t.Errorf("unchanged: %v, port %d", err, f.g.Port())
	}
	if code, err := get(client, f.g.LoopbackURL()); err != nil || code != 200 {
		t.Errorf("still serving after a failed move: %d %v", code, err)
	}
}

func TestStartWithLANAndCancel(t *testing.T) {
	ip := lanIP(t)
	port := freePort(t)
	f := newLive(t, port, 0)
	f.g.SetLAN(true)
	ctx, cancel := context.WithCancel(context.Background())
	if err := f.g.Start(ctx); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	if code, err := get(client, fmt.Sprintf("http://%s:%d/", ip, port)); err != nil || code != 200 {
		t.Errorf("LAN wished before Start: %d %v", code, err)
	}
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for f.g.Port() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := get(client, fmt.Sprintf("http://127.0.0.1:%d/", port)); err == nil {
		t.Error("served after the context was cancelled")
	}
}
