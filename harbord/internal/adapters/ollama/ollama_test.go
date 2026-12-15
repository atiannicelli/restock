package ollama

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/adaptertest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

// qwenDigest is the sha256 of testdata/qwen3-0.6b.json (Ollama shows it as the model ID 7df6b6e09427).
const qwenDigest = "7df6b6e09427a769808717c0a93cadc4ae99ed4eb8bf5ca557c90846becea435"

type fakeOllama struct {
	mu       sync.Mutex
	models   map[string]string // name -> digest
	pullTo   string
	pulls    []string
	deleted  []string
	genErr   error
	prompted int
}

func (f *fakeOllama) Pull(ctx context.Context, name string, p core.Progress) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulls = append(f.pulls, name)
	if p != nil {
		p(10, 10, "success")
	}
	f.models[name] = f.pullTo
	return nil
}

func (f *fakeOllama) Has(ctx context.Context, name string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.models[name]
	return d, ok, nil
}

func (f *fakeOllama) Delete(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, name)
	delete(f.models, name)
	return nil
}

func (f *fakeOllama) Generate(ctx context.Context, name, prompt string) (string, error) {
	f.prompted++
	return "Hello", f.genErr
}

func registry(t *testing.T) *httptest.Server {
	body, err := os.ReadFile("testdata/qwen3-0.6b.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != ManifestType {
			http.Error(w, "accept", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/v2/library/qwen3/manifests/0.6b", "/v2/someone/qwen3/manifests/0.6b":
			w.Header().Set("Content-Type", ManifestType)
			w.Write(body)
		case "/v2/library/broken/manifests/latest":
			w.Write([]byte(`{"schemaVersion":2,"layers":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCheckPullVerifyRemove(t *testing.T) {
	srv := registry(t)
	env := adaptertest.Env(t, srv.Client())
	ctx := context.Background()
	req := adaptertest.Request(t, Name, map[string]any{"registry": srv.URL, "model": "qwen3", "tag": "0.6b"}, nil)
	a := Adapter{Smoke: true}

	v, err := a.Check(ctx, env, req)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "sha256-"+qwenDigest || v.ContentHash != "sha256:"+qwenDigest || len(v.Files) != 0 {
		t.Fatalf("%+v", v)
	}
	sz, err := (ManifestResolver{}).Resolve(ctx, env, req, v)
	if err != nil || sz.DownloadBytes != 490+522640096+1723+11338+120 || len(sz.Files) != 5 || sz.Accuracy != "exact" {
		t.Fatalf("size %+v %v", sz, err)
	}

	staging := t.TempDir()
	if err := a.Fetch(ctx, env, req, v, staging, nil); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("nil Ollama: %v", err)
	}
	name := strings.TrimPrefix(srv.URL, "http://") + "/library/qwen3:0.6b"
	ol := &fakeOllama{models: map[string]string{name: "aaaa"}, pullTo: qwenDigest}
	env.Ollama = ol
	var progressed bool
	if err := a.Fetch(ctx, env, req, v, staging, func(done, total int64, msg string) { progressed = true }); err != nil {
		t.Fatal(err)
	}
	if len(ol.pulls) != 1 || ol.pulls[0] != name || !progressed {
		t.Fatalf("pulls %v", ol.pulls)
	}
	v = adaptertest.Roundtrip(t, v)
	if err := a.Fetch(ctx, env, req, v, staging, nil); err != nil || len(ol.pulls) != 1 {
		t.Fatalf("second fetch pulled again: %v %v", err, ol.pulls)
	}
	if err := a.Verify(ctx, env, req, v, staging); err != nil || ol.prompted != 1 {
		t.Fatalf("verify %v, %d prompts", err, ol.prompted)
	}
	if err := a.Build(ctx, env, req, v, staging, nil); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(staging); len(entries) != 0 {
		t.Fatalf("staging has files: %v", entries)
	}

	ol.genErr = errors.New(`"qwen3" does not support generate`)
	if err := a.Verify(ctx, env, req, v, staging); err != nil {
		t.Fatalf("embedding model: %v", err)
	}
	ol.genErr = errors.New("model requires more system memory")
	if err := a.Verify(ctx, env, req, v, staging); !errors.Is(err, core.ErrFormat) {
		t.Fatalf("broken model: %v", err)
	}
	ol.models[name] = "sha256:bbbb"
	if err := a.Verify(ctx, env, req, v, staging); !errors.Is(err, core.ErrChecksum) {
		t.Fatalf("digest mismatch: %v", err)
	}

	// The tag has moved on: removing the old version leaves it alone.
	if err := a.RemoveVersion(ctx, env, req, v.ID); err != nil || len(ol.deleted) != 0 {
		t.Fatalf("remove moved tag: %v %v", err, ol.deleted)
	}
	ol.models[name] = "sha256:" + qwenDigest
	if err := a.RemoveVersion(ctx, env, req, v.ID); err != nil || len(ol.deleted) != 1 {
		t.Fatalf("remove: %v %v", err, ol.deleted)
	}
	if err := a.RemoveVersion(ctx, env, req, v.ID); err != nil || len(ol.deleted) != 1 {
		t.Fatalf("remove twice: %v %v", err, ol.deleted)
	}
}

func TestNamesAndErrors(t *testing.T) {
	srv := registry(t)
	env := adaptertest.Env(t, srv.Client())
	ctx := context.Background()
	if n := (&Config{Registry: DefaultRegistry, Model: "qwen3", Tag: "0.6b"}).PullName(); n != "qwen3:0.6b" {
		t.Fatal(n)
	}
	if n := (&Config{Registry: DefaultRegistry, Model: "someone/qwen3", Tag: "q4"}).PullName(); n != "someone/qwen3:q4" {
		t.Fatal(n)
	}
	v, err := (Adapter{}).Check(ctx, env, adaptertest.Request(t, Name, map[string]any{"registry": srv.URL, "model": "someone/qwen3", "tag": "0.6b"}, nil))
	if err != nil || v.ID != "sha256-"+qwenDigest {
		t.Fatalf("namespaced: %+v %v", v, err)
	}
	for model, want := range map[string]error{"missing": core.ErrNotFound, "broken": core.ErrFormat} {
		tag := "latest"
		_, err := (Adapter{}).Check(ctx, env, adaptertest.Request(t, Name, map[string]any{"registry": srv.URL, "model": model, "tag": tag}, nil))
		if !errors.Is(err, want) {
			t.Fatalf("%s: %v", model, err)
		}
	}
	if _, err := (Adapter{}).Check(ctx, env, adaptertest.Request(t, Name, map[string]any{"model": "../x", "tag": "1"}, nil)); err == nil {
		t.Fatal("bad model accepted")
	}
	if err := (Adapter{}).RemoveVersion(ctx, env, adaptertest.Request(t, Name, map[string]any{"model": "x", "tag": "1"}, nil), "v"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("remove without Ollama: %v", err)
	}
}
