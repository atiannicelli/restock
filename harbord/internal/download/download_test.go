package download

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

func testData(n int) []byte {
	r := rand.New(rand.NewPCG(1, 2))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func sum256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func testDownloader(t *testing.T) *Downloader {
	t.Helper()
	d := New(&core.Env{HTTP: http.DefaultClient})
	d.Limiter = NewLimiter(0)
	d.BaseDelay = time.Millisecond
	d.MaxDelay = 5 * time.Millisecond
	d.ProgressInterval = 0
	return d
}

// serve serves data with ETag support via http.ServeContent; cut makes the first n responses stop half way.
func serve(data []byte, etag string, cut *atomic.Int32, log *[]string, mu *sync.Mutex) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*log = append(*log, r.Header.Get("Range")+"|"+r.Header.Get("If-Range"))
		mu.Unlock()
		w.Header().Set("ETag", etag)
		if cut != nil && cut.Add(-1) >= 0 {
			w.Header().Set("Content-Length", "1000000000")
			w.WriteHeader(http.StatusOK)
			w.Write(data[:len(data)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		http.ServeContent(w, r, "f.bin", time.Unix(1700000000, 0), bytes.NewReader(data))
	}
}

func TestResumeAfterCut(t *testing.T) {
	data := testData(300 << 10)
	var cut atomic.Int32
	cut.Store(1)
	var log []string
	var mu sync.Mutex
	srv := httptest.NewServer(serve(data, `"v1"`, &cut, &log, &mu))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "f.bin")
	f := core.RemoteFile{Name: "f.bin", URL: srv.URL, Bytes: -1, Checksum: &core.Checksum{Algorithm: "sha256", Value: sum256(data)}}
	var progressCalls int
	res, err := testDownloader(t).Download(context.Background(), f, dest, func(done, total int64, _ string) { progressCalls++ })
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) || res.Bytes != int64(len(data)) || res.Hashes["sha256"] != sum256(data) {
		t.Fatalf("content mismatch: %d bytes, res=%+v", len(got), res)
	}
	if len(log) != 2 || log[1] != "bytes="+itoa(len(data)/2)+"-|\"v1\"" {
		t.Fatalf("requests = %q", log)
	}
	if progressCalls == 0 {
		t.Fatal("no progress reported")
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Fatal(".part left behind")
	}
	if _, err := os.Stat(dest + ".part.meta"); !os.IsNotExist(err) {
		t.Fatal(".part.meta left behind")
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestIfRangeMismatchRestarts(t *testing.T) {
	data := testData(100 << 10)
	var log []string
	var mu sync.Mutex
	srv := httptest.NewServer(serve(data, `"v2"`, nil, &log, &mu))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "f.bin")
	os.WriteFile(dest+".part", []byte("stale bytes from v1"), 0o644)
	meta, _ := json.Marshal(partMeta{URL: srv.URL, ETag: `"v1"`})
	os.WriteFile(dest+".part.meta", meta, 0o644)

	f := core.RemoteFile{Name: "f.bin", URL: srv.URL, Bytes: int64(len(data))}
	if _, err := testDownloader(t).Download(context.Background(), f, dest, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("content mismatch")
	}
	if len(log) != 1 || log[0] != `bytes=19-|"v1"` {
		t.Fatalf("requests = %q", log)
	}
}

func TestResumedCorruptPartRestartsOnce(t *testing.T) {
	data := testData(50 << 10)
	var log []string
	var mu sync.Mutex
	srv := httptest.NewServer(serve(data, `"v1"`, nil, &log, &mu))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "f.bin")
	bad := append([]byte{}, data[:1000]...)
	bad[10] ^= 0xff
	os.WriteFile(dest+".part", bad, 0o644)
	meta, _ := json.Marshal(partMeta{URL: srv.URL, ETag: `"v1"`})
	os.WriteFile(dest+".part.meta", meta, 0o644)
	f := core.RemoteFile{Name: "f.bin", URL: srv.URL, Bytes: -1, Checksum: &core.Checksum{Algorithm: "sha256", Value: sum256(data)}}
	if _, err := testDownloader(t).Download(context.Background(), f, dest, nil); err != nil {
		t.Fatal(err)
	}
	if len(log) != 2 || log[0] != `bytes=1000-|"v1"` || log[1] != "|" {
		t.Fatalf("requests = %q", log)
	}
}

func TestMirrorFallback(t *testing.T) {
	data := testData(10 << 10)
	var hits atomic.Int32
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer bad.Close()
	var log []string
	var mu sync.Mutex
	good := httptest.NewServer(serve(data, `"x"`, nil, &log, &mu))
	defer good.Close()
	dest := filepath.Join(t.TempDir(), "f.bin")
	f := core.RemoteFile{Name: "f.bin", URL: bad.URL, Mirrors: []string{good.URL}, Bytes: int64(len(data)),
		Checksum: &core.Checksum{Algorithm: "sha256", Value: sum256(data)}}
	res, err := testDownloader(t).Download(context.Background(), f, dest, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.URL != good.URL || hits.Load() != 1 {
		t.Fatalf("url=%s hits=%d", res.URL, hits.Load())
	}
}

func TestChecksumMismatch(t *testing.T) {
	data := testData(10 << 10)
	var log []string
	var mu sync.Mutex
	srv := httptest.NewServer(serve(data, `"x"`, nil, &log, &mu))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "f.bin")
	for _, alg := range []string{"sha256", "sha1", "md5", "blake3"} {
		f := core.RemoteFile{Name: "f.bin", URL: srv.URL, Bytes: -1, Checksum: &core.Checksum{Algorithm: alg, Value: "00"}}
		_, err := testDownloader(t).Download(context.Background(), f, dest, nil)
		if !errors.Is(err, core.ErrChecksum) {
			t.Fatalf("%s: err = %v", alg, err)
		}
		for _, p := range []string{dest, dest + ".part", dest + ".part.meta"} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("%s: %s left behind", alg, p)
			}
		}
	}
	f := core.RemoteFile{Name: "f.bin", URL: srv.URL, Bytes: int64(len(data)) + 1}
	if _, err := testDownloader(t).Download(context.Background(), f, dest, nil); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("size mismatch: err = %v", err)
	}
}

func TestOtherAlgorithms(t *testing.T) {
	data := []byte("hello world")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data) }))
	defer srv.Close()
	want := map[string]string{
		"sha1":   "2aae6c35c94fcfb415dbe95f408b9ce91ee846ed",
		"md5":    "5eb63bbbe01eeed093cb22bb8f5acdc3",
		"blake3": "d74981efa70a0c880b8d8c1985d075dbcbf679b99a5f9914e5aaf96b831a9e24",
	}
	for alg, sum := range want {
		dest := filepath.Join(t.TempDir(), "f")
		res, err := testDownloader(t).Download(context.Background(),
			core.RemoteFile{Name: "f", URL: srv.URL, Bytes: -1, Checksum: &core.Checksum{Algorithm: alg, Value: sum}}, dest, nil)
		if err != nil {
			t.Fatalf("%s: %v", alg, err)
		}
		if res.Hashes[alg] != sum || res.Hashes["sha256"] == "" {
			t.Fatalf("%s: hashes %v", alg, res.Hashes)
		}
	}
}

func TestNotFoundAndCredentials(t *testing.T) {
	codes := map[int]error{http.StatusNotFound: core.ErrNotFound, http.StatusGone: core.ErrNotFound, http.StatusUnauthorized: core.ErrCredentials}
	for code, want := range codes {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
		dest := filepath.Join(t.TempDir(), "f")
		_, err := testDownloader(t).Download(context.Background(), core.RemoteFile{Name: "f", URL: srv.URL, Mirrors: []string{srv.URL + "/m"}, Bytes: -1}, dest, nil)
		srv.Close()
		if !errors.Is(err, want) {
			t.Fatalf("%d: err = %v", code, err)
		}
	}
}

func TestRetriesServerErrors(t *testing.T) {
	data := testData(1000)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= 3 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write(data)
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "f")
	if _, err := testDownloader(t).Download(context.Background(), core.RemoteFile{Name: "f", URL: srv.URL, Bytes: -1}, dest, nil); err != nil {
		t.Fatal(err)
	}
	d := testDownloader(t)
	d.Retries = 1
	n.Store(0)
	if _, err := d.Download(context.Background(), core.RemoteFile{Name: "f", URL: srv.URL, Bytes: -1}, filepath.Join(t.TempDir(), "g"), nil); err == nil {
		t.Fatal("expected giving up after one retry")
	}
}

func TestOfflineNotRetried(t *testing.T) {
	var n atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		n.Add(1)
		return nil, core.ErrOffline
	})}
	d := testDownloader(t)
	d.Client = client
	_, err := d.Download(context.Background(), core.RemoteFile{Name: "f", URL: "http://127.0.0.1:1/x", Bytes: -1}, filepath.Join(t.TempDir(), "f"), nil)
	if !errors.Is(err, core.ErrOffline) || n.Load() != 1 {
		t.Fatalf("err=%v calls=%d", err, n.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBandwidthLimit(t *testing.T) {
	data := testData(300 << 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data) }))
	defer srv.Close()
	d := testDownloader(t)
	d.Limiter = NewLimiter(200 << 10)
	start := time.Now()
	if _, err := d.Download(context.Background(), core.RemoteFile{Name: "f", URL: srv.URL, Bytes: -1}, filepath.Join(t.TempDir(), "f"), nil); err != nil {
		t.Fatal(err)
	}
	el := time.Since(start)
	// 300 KiB at 200 KiB/s with a 25 KiB burst takes about 1.375 s.
	if el < time.Second || el > 5*time.Second {
		t.Fatalf("took %s", el)
	}
	d.Limiter.SetLimit(0)
	start = time.Now()
	if _, err := d.Download(context.Background(), core.RemoteFile{Name: "f", URL: srv.URL, Bytes: -1}, filepath.Join(t.TempDir(), "g"), nil); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("unlimited download was throttled")
	}
}

func TestExistingDestAccepted(t *testing.T) {
	data := []byte("done already")
	dest := filepath.Join(t.TempDir(), "f")
	os.WriteFile(dest, data, 0o644)
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected request")
		return nil, nil
	})}
	d := testDownloader(t)
	d.Client = client
	res, err := d.Download(context.Background(), core.RemoteFile{Name: "f", URL: "http://127.0.0.1:1/f", Bytes: int64(len(data)),
		Checksum: &core.Checksum{Algorithm: "sha256", Value: sum256(data)}}, dest, nil)
	if err != nil || res.Bytes != int64(len(data)) {
		t.Fatal(res, err)
	}
}

func TestProbeFallsBackToRange(t *testing.T) {
	data := testData(4321)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("ETag", `W/"abc"`)
		http.ServeContent(w, r, "f", time.Unix(1700000000, 0), bytes.NewReader(data))
	}))
	defer srv.Close()
	info, err := Probe(context.Background(), http.DefaultClient, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if info.Bytes != 4321 || !info.AcceptRanges || CleanETag(info.ETag) != "abc" {
		t.Fatalf("%+v", info)
	}
	if v := VersionFromValidators("", info.LastModified); v != "20231114T221320Z" {
		t.Fatalf("version %q", v)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if d := ParseRetryAfter("7", now); d != 7*time.Second {
		t.Fatal(d)
	}
	if d := ParseRetryAfter(now.Add(time.Minute).Format(http.TimeFormat), now); d != time.Minute {
		t.Fatal(d)
	}
}
