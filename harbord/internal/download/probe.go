package download

import (
	"context"
	"net/http"
	"strings"
)

// Info is what a probe learned about a remote file.
type Info struct {
	URL          string
	Bytes        int64 // -1 when the server didn't say
	ETag         string
	LastModified string
	ContentType  string
	AcceptRanges bool
}

// Probe reads a remote file's size and validators with HEAD, falling back to a one-byte range GET when the server
// rejects HEAD.
func Probe(ctx context.Context, client *http.Client, url string) (*Info, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		if Retryable(err) {
			return ProbeRange(ctx, client, url)
		}
		return nil, err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return ProbeRange(ctx, client, url)
	}
	if err := CheckResponse(resp); err != nil {
		return nil, err
	}
	return &Info{
		URL:          resp.Request.URL.String(),
		Bytes:        resp.ContentLength,
		ETag:         resp.Header.Get("ETag"),
		LastModified: resp.Header.Get("Last-Modified"),
		ContentType:  resp.Header.Get("Content-Type"),
		AcceptRanges: strings.Contains(resp.Header.Get("Accept-Ranges"), "bytes"),
	}, nil
}

// ProbeRange reads a remote file's size and validators with a "Range: bytes=0-0" GET, for servers that reject HEAD.
func ProbeRange(ctx context.Context, client *http.Client, url string) (*Info, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", "bytes=0-0")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := CheckResponse(resp); err != nil {
		return nil, err
	}
	info := &Info{
		URL:          resp.Request.URL.String(),
		Bytes:        -1,
		ETag:         resp.Header.Get("ETag"),
		LastModified: resp.Header.Get("Last-Modified"),
		ContentType:  resp.Header.Get("Content-Type"),
	}
	if resp.StatusCode == http.StatusPartialContent {
		info.AcceptRanges = true
		if _, total, ok := parseContentRange(resp.Header.Get("Content-Range")); ok {
			info.Bytes = total
		}
	} else {
		info.Bytes = resp.ContentLength
	}
	return info, nil
}

// VersionFromValidators turns an ETag or Last-Modified into a version id (ETag preferred, quotes and W/ dropped).
func VersionFromValidators(etag, lastModified string) string {
	if e := CleanETag(etag); e != "" {
		return e
	}
	if t, err := http.ParseTime(lastModified); err == nil {
		return t.UTC().Format("20060102T150405Z")
	}
	return strings.TrimSpace(lastModified)
}

// CleanETag strips the weak prefix and quotes from an ETag.
func CleanETag(etag string) string {
	e := strings.TrimSpace(etag)
	e = strings.TrimPrefix(e, "W/")
	return strings.Trim(e, `"`)
}
