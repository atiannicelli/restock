package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// ClientCookie is the cookie that identifies a browser to Ask.
const ClientCookie = "harbor_client"

// LegacyClientCookie is the name this cookie had before the rename. Browsers that still hold it keep their id, and so
// their Ask conversations; it is read but never set.
const LegacyClientCookie = "resupply_client"

const clientCookieMaxAge = 365 * 24 * 60 * 60

// ClientID returns the request's harbor_client id, or "" when the request didn't carry a valid one. The gateway
// sets the cookie on the response in that case, so Ask can answer 401 client_required and the client retries.
func ClientID(r *http.Request) string {
	for _, name := range []string{ClientCookie, LegacyClientCookie} {
		if c, err := r.Cookie(name); err == nil && validClientID(c.Value) {
			return c.Value
		}
	}
	return ""
}

// ClientKey identifies the client for rate limits: the client cookie, or the IP address without one.
func ClientKey(r *http.Request) string {
	if id := ClientID(r); id != "" {
		return "client:" + id
	}
	return "ip:" + RemoteIP(r).String()
}

func validClientID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

func newClientID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func clientCookie(id string) *http.Cookie {
	return &http.Cookie{Name: ClientCookie, Value: id, Path: "/", MaxAge: clientCookieMaxAge, HttpOnly: true,
		SameSite: http.SameSiteStrictMode}
}

// RemoteIP is the address of the TCP peer. Forwarding headers are never trusted.
func RemoteIP(r *http.Request) netip.Addr {
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return ap.Addr().Unmap()
	}
	if a, err := netip.ParseAddr(r.RemoteAddr); err == nil {
		return a.Unmap()
	}
	return netip.Addr{}
}

// FromLAN reports whether the request came from another device rather than the Mac itself.
func FromLAN(r *http.Request) bool { return isLAN(RemoteIP(r)) }

// isLAN treats anything that isn't a loopback address, including an unparseable one, as the LAN.
func isLAN(a netip.Addr) bool { return !a.IsLoopback() }

func addrIP(a net.Addr) netip.Addr {
	if ta, ok := a.(*net.TCPAddr); ok {
		ip, _ := netip.AddrFromSlice(ta.IP)
		return ip.Unmap()
	}
	if ap, err := netip.ParseAddrPort(a.String()); err == nil {
		return ap.Addr().Unmap()
	}
	return netip.Addr{}
}

// SameOrigin reports whether a state-changing request came from the portal itself: Sec-Fetch-Site: same-origin,
// or an Origin whose host and port match the Host header.
func SameOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return true
	}
	o := r.Header.Get("Origin")
	if o == "" || o == "null" {
		return false
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return strings.EqualFold(normHostPort(u.Host, u.Scheme), normHostPort(r.Host, "http"))
}

func normHostPort(hp, scheme string) string {
	host, port, err := net.SplitHostPort(hp)
	if err != nil {
		host, port = strings.Trim(hp, "[]"), ""
	}
	if port == "" {
		port = "80"
		if scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(strings.TrimSuffix(host, "."), port)
}

// Policy is the LAN request rule: the LAN side is read-only apart from Writable path prefixes.
type Policy struct {
	Writable []string
}

// DefaultPolicy lets LAN clients use Ask (sessions, messages, stop, session documents) and nothing else that
// changes state.
var DefaultPolicy = Policy{Writable: []string{"/api/v1/ask/"}}

// Allowed decides whether the client at remoteAddr ("ip:port", as in http.Request.RemoteAddr) may use method on
// path. The Mac itself may use any method the routes accept; LAN clients may use GET, HEAD and OPTIONS anywhere and
// POST, PUT, PATCH and DELETE only under Writable prefixes.
func (p Policy) Allowed(method, path, remoteAddr string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return false
	}
	ip := RemoteIP(&http.Request{RemoteAddr: remoteAddr})
	if !isLAN(ip) {
		return true
	}
	for _, w := range p.Writable {
		if strings.HasPrefix(path, w) {
			return true
		}
	}
	return false
}

// allow lists the methods Allowed accepts for path from a client.
func (p Policy) allow(path, remoteAddr string) string {
	if p.Allowed(http.MethodPost, path, remoteAddr) {
		return "GET, HEAD, OPTIONS, POST, PUT, PATCH, DELETE"
	}
	return "GET, HEAD, OPTIONS"
}

// privateSuffixes are domains that only resolve on a LAN. Requests for any other domain name are refused, so a public
// web page can't reach the gateway through DNS rebinding.
var privateSuffixes = []string{".local", ".localhost", ".lan", ".home", ".home.arpa", ".internal", ".localdomain",
	".intranet", ".private", ".corp", ".box", ".router", ".gateway"}

func (g *Gateway) knownHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == "" || host == "localhost" || !strings.Contains(host, ".") {
		return true
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	for _, s := range privateSuffixes {
		if strings.HasSuffix(host, s) {
			return true
		}
	}
	for _, e := range g.o.ExtraHosts {
		e = strings.ToLower(e)
		if host == strings.TrimPrefix(e, ".") || (strings.HasPrefix(e, ".") && strings.HasSuffix(host, e)) {
			return true
		}
	}
	return false
}
