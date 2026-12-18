package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// App is a web app with its own accounts that the gateway passes a path prefix to, such as Jellyfin at /media/. The
// app runs on loopback with the prefix as its base URL, so paths pass through unchanged.
//
// App paths have their own rules: LAN clients may use any method, the same-origin rule doesn't apply (the app's
// native clients send no Origin, and the app authenticates every request itself), OPTIONS and WebSocket upgrades
// reach the app, and request bodies are limited by MaxBody. Everything else, including the LAN gate and the host
// check, is the same as for the rest of the gateway.
type App struct {
	// Addr is the app's loopback host:port.
	Addr string
	// Section is the portal section the app serves, such as "media", for errors.
	Section string
	// Title names the app on the page shown while it isn't running, such as "Media".
	Title string
	// MaxBody limits request bodies. 0 means Options.MaxBodyBytes.
	MaxBody int64
	// SameOriginFrame allows the app to embed its own pages in an iframe (e.g. Kolibri's EPUB/HTML5 viewer sandbox).
	SameOriginFrame bool
	// HTMLReplace rewrites literal substrings in text/html 200 responses from the app (used to clear Kolibri's
	// loopback __zipContentPort so browsers use window.location.origin + /learn-zip/ on any host or IP).
	HTMLReplace map[string]string
}

const appRetryAfter = 30

func (g *Gateway) app(path string) (App, bool) {
	for prefix, a := range g.o.Apps {
		if strings.HasPrefix(path, prefix) || path+"/" == prefix {
			return a, true
		}
	}
	return App{}, false
}

// appProxy passes requests to an App.
func (g *Gateway) appProxy(a App) http.Handler {
	target := &url.URL{Scheme: "http", Host: a.Addr}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// The app sees the name the client used, and the client's address from X-Forwarded-For (the app trusts
			// it from 127.0.0.1 only).
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			dropCookie(pr.Out, ClientCookie)
			dropCookie(pr.Out, LegacyClientCookie)
			if len(a.HTMLReplace) > 0 && !strings.Contains(pr.In.URL.Path, "/static/") && !strings.Contains(pr.In.URL.Path, "/content/") {
				pr.Out.Header.Del("Accept-Encoding")
			}
		},
		Transport: transport,
		// Video and music stream; send what arrives without waiting for a full buffer.
		FlushInterval: 100 * time.Millisecond,
		ModifyResponse: func(resp *http.Response) error {
			for _, k := range []string{"X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options"} {
				resp.Header.Del(k)
			}
			if len(a.HTMLReplace) > 0 && resp.StatusCode == http.StatusOK &&
				strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") &&
				resp.Header.Get("Content-Encoding") == "" {
				const maxHTML = 4 << 20
				body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTML+1))
				if err != nil {
					return err
				}
				_ = resp.Body.Close()
				if len(body) <= maxHTML {
					for old, rep := range a.HTMLReplace {
						body = bytes.ReplaceAll(body, []byte(old), []byte(rep))
					}
					resp.Body = io.NopCloser(bytes.NewReader(body))
					resp.ContentLength = int64(len(body))
					resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
				} else {
					resp.Body = io.NopCloser(bytes.NewReader(body))
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) { g.appDown(w, r, a, err) },
	}
}

// dropCookie removes one cookie from the request and keeps the others.
func dropCookie(r *http.Request, name string) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range cookies {
		if c.Name != name {
			r.AddCookie(c)
		}
	}
}

func (g *Gateway) appDown(w http.ResponseWriter, r *http.Request, a App, err error) {
	if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
		return
	}
	g.log.Warn("gateway: app unavailable", "section", a.Section, "path", r.URL.Path, "err", err)
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", fmt.Sprint(appRetryAfter))
		w.WriteHeader(http.StatusServiceUnavailable)
		if r.Method != http.MethodHead {
			_, _ = fmt.Fprintf(w, appDownPage, html.EscapeString(a.Title), html.EscapeString(a.Title))
		}
		return
	}
	p := problem.New(http.StatusServiceUnavailable, "section_unavailable",
		a.Title+" isn't running right now. Try again in a minute.").
		With("section", a.Section).With("reason", "service_down")
	p.RetryAfter = appRetryAfter
	problem.Write(w, r, p)
}

const appDownPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<meta http-equiv="refresh" content="30">
<title>%s is starting</title>
<style>body{font:17px -apple-system,system-ui,sans-serif;margin:3em auto;max-width:34em;padding:0 1em;color:#222}
a{color:#0a58ca}</style></head>
<body><h1>%s isn't available right now</h1>
<p>It's starting or restarting, or it hasn't been set up yet. This page tries again every 30 seconds.</p>
<p>If it stays like this, check the Snug Harbor app on the Mac. <a href="/">Back to Snug Harbor</a></p>
</body></html>
`
