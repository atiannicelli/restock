package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

const kiwixRetryAfter = 30

// kiwixProxy passes /library/* to kiwix-serve unchanged (it runs with --urlRootLocation /library).
func (g *Gateway) kiwixProxy() http.Handler {
	target := &url.URL{Scheme: "http", Host: g.o.KiwixAddr}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// kiwix-serve doesn't need the portal's cookie.
			pr.Out.Header.Del("Cookie")
		},
		Transport: transport,
		ModifyResponse: func(resp *http.Response) error {
			// The gateway has already set these on the response.
			for _, k := range []string{"X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options", "Set-Cookie"} {
				resp.Header.Del(k)
			}
			return nil
		},
		ErrorHandler: g.kiwixDown,
	}
}

func (g *Gateway) kiwixDown(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
		return
	}
	g.log.Warn("gateway: kiwix-serve unavailable", "path", r.URL.Path, "err", err)
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusServiceUnavailable)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(libraryDownPage))
		}
		return
	}
	p := problem.New(http.StatusServiceUnavailable, "section_unavailable",
		"The library's server isn't running right now. Try again in a minute.").
		With("section", "library").With("reason", "service_down")
	p.RetryAfter = kiwixRetryAfter
	problem.Write(w, r, p)
}

const libraryDownPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<meta http-equiv="refresh" content="30">
<title>The library is starting</title>
<style>body{font:17px -apple-system,system-ui,sans-serif;margin:3em auto;max-width:34em;padding:0 1em;color:#222}
a{color:#0a58ca}</style></head>
<body><h1>The library isn't available right now</h1>
<p>Snug Harbor's library server is starting or restarting. This page tries again every 30 seconds.</p>
<p>If it stays like this, check the Snug Harbor app on the Mac. <a href="/">Back to Snug Harbor</a></p>
</body></html>
`
