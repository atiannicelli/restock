package kolibri

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

const testChannelID = "f9d3e0e46ea25789bbed672ff6a399ed"

type fakeStudio struct {
	channelID     string
	version       int
	name          string
	lastPublished string
	dbBytes       []byte
	files         map[string][]byte // "<id>.<ext>" -> content
	served        map[string]*atomic.Int32
	missingDB     bool
	missingChan   bool
}

func newFakeStudio(t *testing.T, payloads map[string][]byte) (*fakeStudio, *httptest.Server) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), testChannelID+".sqlite3")
	db, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE content_channelmetadata (id TEXT PRIMARY KEY, name TEXT, version INTEGER);
		CREATE TABLE content_localfile (id TEXT PRIMARY KEY, available INTEGER, file_size INTEGER, extension TEXT);
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO content_channelmetadata VALUES (?, ?, ?)`, testChannelID, "Test Channel", 26); err != nil {
		t.Fatal(err)
	}
	fs := &fakeStudio{
		channelID:     testChannelID,
		version:       26,
		name:          "Test Channel",
		lastPublished: "2026-01-23T03:28:45.466741Z",
		files:         map[string][]byte{},
		served:        map[string]*atomic.Int32{},
	}
	for ext, data := range payloads {
		sum := md5.Sum(data)
		id := hex.EncodeToString(sum[:])
		if _, err := db.Exec(`INSERT INTO content_localfile VALUES (?, 1, ?, ?)`, id, len(data), ext); err != nil {
			t.Fatal(err)
		}
		key := id + "." + ext
		fs.files[key] = data
		fs.served[key] = &atomic.Int32{}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	fs.dbBytes = b

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/public/v1/channels/lookup/"+fs.channelID:
			if fs.missingChan {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("[]"))
				return
			}
			var pubSize int64
			for _, data := range fs.files {
				pubSize += int64(len(data))
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]studioChannel{{
				ID:                 fs.channelID,
				Name:               fs.name,
				Version:            fs.version,
				PublishedSize:      float64(pubSize),
				TotalResourceCount: len(fs.files),
				LastPublished:      fs.lastPublished,
			}})
		case r.URL.Path == "/content/databases/"+fs.channelID+".sqlite3":
			if fs.missingDB {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", fmt.Sprint(len(fs.dbBytes)))
			if r.Method == http.MethodHead {
				return
			}
			_, _ = w.Write(fs.dbBytes)
		case strings.HasPrefix(r.URL.Path, "/content/storage/"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/content/storage/"), "/")
			if len(parts) != 3 {
				http.NotFound(w, r)
				return
			}
			data, ok := fs.files[parts[2]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			fs.served[parts[2]].Add(1)
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			if r.Method == http.MethodHead {
				return
			}
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return fs, srv
}

func makeReq(studioURL, channelID string) core.Request {
	cfg, _ := json.Marshal(Config{StudioURL: studioURL, ChannelID: channelID})
	return core.Request{Config: cfg}
}

func TestCheckResolveFetchVerifyBuild(t *testing.T) {
	payloads := map[string][]byte{
		"epub": []byte("storybook one content"),
		"vtt":  []byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nHello\n"),
		"png":  []byte("\x89PNG\r\n\x1a\nfake-png-bytes"),
	}
	fs, srv := newFakeStudio(t, payloads)
	env := &core.Env{HTTP: srv.Client()}
	req := makeReq(srv.URL, testChannelID)
	ctx := context.Background()

	var ad Adapter
	v, err := ad.Check(ctx, env, req)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if v.ID != "v26" {
		t.Errorf("version ID = %q, want v26", v.ID)
	}
	if v.PublishedAt == nil || v.PublishedAt.Year() != 2026 {
		t.Errorf("PublishedAt = %v", v.PublishedAt)
	}
	if len(v.Files) != 1 || v.Files[0].Name != dbRelPath(testChannelID) || v.Files[0].Bytes != int64(len(fs.dbBytes)) {
		t.Errorf("Files = %+v", v.Files)
	}

	// Simulate JSON round-trip of Version (int64 in Meta becomes float64).
	raw, _ := json.Marshal(v)
	var v2 core.Version
	_ = json.Unmarshal(raw, &v2)

	sz, err := (StudioResolver{}).Resolve(ctx, env, req, &v2)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	var wantContent int64
	for _, b := range payloads {
		wantContent += int64(len(b))
	}
	wantTotal := wantContent + int64(len(fs.dbBytes))
	if sz.Accuracy != "exact" || sz.DownloadBytes != wantTotal {
		t.Errorf("Size = %+v, want exact %d", sz, wantTotal)
	}

	staging := t.TempDir()
	var lastDone, lastTotal int64
	progress := func(done, total int64, _ string) {
		lastDone, lastTotal = done, total
	}
	if err := ad.Fetch(ctx, env, req, &v2, staging, progress); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if lastDone != wantTotal || lastTotal != wantTotal {
		t.Errorf("progress = %d/%d, want %d/%d", lastDone, lastTotal, wantTotal, wantTotal)
	}

	// A resumed Fetch skips already-verified files without hitting Studio again.
	if err := ad.Fetch(ctx, env, req, &v2, staging, nil); err != nil {
		t.Fatalf("resumed Fetch: %v", err)
	}
	for key, count := range fs.served {
		if got := count.Load(); got != 1 {
			t.Errorf("%s served %d times, want 1", key, got)
		}
	}

	if err := ad.Verify(ctx, env, req, &v2, staging); err != nil {
		t.Fatalf("Verify: %v", err)
	}

	// Removing verified.json forces Verify to re-hash from disk.
	if err := os.Remove(filepath.Join(staging, verifiedFile)); err != nil {
		t.Fatal(err)
	}
	if err := ad.Verify(ctx, env, req, &v2, staging); err != nil {
		t.Fatalf("Verify from disk: %v", err)
	}

	if err := ad.Build(ctx, env, req, &v2, staging, nil); err != nil {
		t.Fatalf("Build: %v", err)
	}
	out := filepath.Join(staging, outDir)
	for key, want := range fs.files {
		p := filepath.Join(out, "content", "storage", key[0:1], key[1:2], key)
		got, err := os.ReadFile(p)
		if err != nil || string(got) != string(want) {
			t.Errorf("file %s = %q (%v), want %q", key, got, err, want)
		}
	}
}

func TestVerifyCatchesCorruptionAndMissingFiles(t *testing.T) {
	payloads := map[string][]byte{"epub": []byte("hello kolibri")}
	fs, srv := newFakeStudio(t, payloads)
	env := &core.Env{HTTP: srv.Client()}
	req := makeReq(srv.URL, testChannelID)
	ctx := context.Background()

	var ad Adapter
	v, err := ad.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	staging := t.TempDir()
	if err := ad.Fetch(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(staging, verifiedFile))

	var key string
	for k := range fs.files {
		key = k
	}
	p := filepath.Join(staging, outDir, "content", "storage", key[0:1], key[1:2], key)

	// Same length, wrong bytes -> ErrChecksum.
	if err := os.WriteFile(p, []byte("HELLO KOLIBRI"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ad.Verify(ctx, env, req, v, staging); !errors.Is(err, core.ErrChecksum) {
		t.Errorf("corrupt file err = %v, want ErrChecksum", err)
	}

	// Missing file -> ErrFormat.
	_ = os.Remove(p)
	if err := ad.Verify(ctx, env, req, v, staging); !errors.Is(err, core.ErrFormat) {
		t.Errorf("missing file err = %v, want ErrFormat", err)
	}

	// Corrupt sqlite DB -> ErrFormat.
	dbDest := filepath.Join(staging, outDir, dbRelPath(testChannelID))
	if err := os.WriteFile(dbDest, []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ad.Verify(ctx, env, req, v, staging); !errors.Is(err, core.ErrFormat) {
		t.Errorf("corrupt db err = %v, want ErrFormat", err)
	}
}

func TestNotFoundAndBadConfig(t *testing.T) {
	fs, srv := newFakeStudio(t, map[string][]byte{"epub": []byte("x")})
	env := &core.Env{HTTP: srv.Client()}
	ctx := context.Background()
	var ad Adapter

	if _, err := ad.Check(ctx, env, makeReq(srv.URL, "not-a-hex-id")); err == nil {
		t.Error("expected error for invalid channel_id")
	}

	fs.missingChan = true
	if _, err := ad.Check(ctx, env, makeReq(srv.URL, testChannelID)); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("missing channel err = %v, want ErrNotFound", err)
	}

	fs.missingChan = false
	fs.missingDB = true
	if _, err := ad.Check(ctx, env, makeReq(srv.URL, testChannelID)); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("missing db err = %v, want ErrNotFound", err)
	}
}
