package ollama

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/config"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ollamaapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/supervisor"
)

// fakeOllama imitates the Ollama 0.x endpoints the service uses.
type fakeOllama struct {
	mu      sync.Mutex
	models  map[string]string // name -> hex digest
	loaded  []ollamaapi.RunningModel
	calls   []string
	lastGen map[string]any
}

func (f *fakeOllama) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	name, _ := body["model"].(string)
	if name != "" {
		name = NormalizeName(name)
	}
	lines := func(v ...any) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, l := range v {
			b, _ := json.Marshal(l)
			w.Write(append(b, '\n'))
		}
	}
	notFound := func() {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"error":"model '%s' not found"}`, name)
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/version":
		fmt.Fprint(w, `{"version":"0.40.21"}`)
	case "GET /api/tags":
		type m struct {
			Name    string         `json:"name"`
			Model   string         `json:"model"`
			Digest  string         `json:"digest"`
			Size    int64          `json:"size"`
			Details map[string]any `json:"details"`
		}
		out := []m{}
		for n, d := range f.models {
			out = append(out, m{n, n, d, 523000000, map[string]any{"family": "qwen3", "parameter_size": "751.63M", "quantization_level": "Q4_K_M"}})
		}
		json.NewEncoder(w).Encode(map[string]any{"models": out})
	case "POST /api/pull":
		if name == "missing:latest" {
			lines(map[string]any{"status": "pulling manifest"}, map[string]any{"error": "pull model manifest: file does not exist"})
			return
		}
		lines(
			map[string]any{"status": "pulling manifest"},
			map[string]any{"status": "pulling aaa", "digest": "sha256:aaa", "total": 200, "completed": 0},
			map[string]any{"status": "pulling aaa", "digest": "sha256:aaa", "total": 200, "completed": 120},
			map[string]any{"status": "pulling bbb", "digest": "sha256:bbb", "total": 100, "completed": 100},
			map[string]any{"status": "pulling aaa", "digest": "sha256:aaa", "total": 200, "completed": 200},
			map[string]any{"status": "verifying sha256 digest"},
			map[string]any{"status": "writing manifest"},
			map[string]any{"status": "success"},
		)
		f.models[name] = "1f2e3d"
	case "POST /api/show":
		if _, ok := f.models[name]; !ok {
			notFound()
			return
		}
		caps := []string{"completion", "tools", "thinking"}
		if strings.Contains(name, "embed") {
			caps = []string{"embedding"}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"capabilities": caps,
			"details":      map[string]any{"family": "qwen3"},
			"model_info":   map[string]any{"general.architecture": "qwen3", "qwen3.context_length": 40960},
		})
	case "DELETE /api/delete":
		if _, ok := f.models[name]; !ok {
			notFound()
			return
		}
		delete(f.models, name)
	case "POST /api/generate":
		if _, ok := f.models[name]; !ok {
			notFound()
			return
		}
		f.lastGen = body
		fmt.Fprint(w, `{"model":"x","response":"OK","done":true}`)
	case "POST /api/embed":
		in, _ := body["input"].([]any)
		emb := make([][]float32, len(in))
		for i := range emb {
			emb[i] = []float32{0.1, 0.2, float32(i)}
		}
		json.NewEncoder(w).Encode(map[string]any{"embeddings": emb})
	case "GET /api/ps":
		json.NewEncoder(w).Encode(map[string]any{"models": f.loaded})
	case "POST /api/chat":
		if _, ok := f.models[name]; !ok {
			notFound()
			return
		}
		if body["stream"] != true {
			fmt.Fprint(w, `{"model":"x","message":{"role":"assistant","content":"whole"},"done":true,"done_reason":"stop"}`)
			return
		}
		lines(
			map[string]any{"model": name, "message": map[string]any{"role": "assistant", "content": "", "thinking": "Let me search."}, "done": false},
			map[string]any{"model": name, "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
				map[string]any{"function": map[string]any{"name": "search_library", "arguments": map[string]any{"query": "boil water"}}},
			}}, "done": false},
			map[string]any{"model": name, "message": map[string]any{"role": "assistant", "content": "Boil "}, "done": false},
			map[string]any{"model": name, "message": map[string]any{"role": "assistant", "content": "it."}, "done": true, "done_reason": "stop", "eval_count": 3},
		)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeOllama) add(name, digest string) {
	f.mu.Lock()
	f.models[name] = digest
	f.mu.Unlock()
}

func (f *fakeOllama) called(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

type harness struct {
	t    *testing.T
	dir  string
	cfg  *config.Config
	svc  *Service
	fake *fakeOllama

	mu        sync.Mutex
	modelsDir string
}

func newHarness(t *testing.T, linger time.Duration) *harness {
	t.Helper()
	dir := t.TempDir()
	fake := &fakeOllama{models: map[string]string{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := &config.Config{StateDir: filepath.Join(dir, "state"), LogDir: filepath.Join(dir, "logs"), BindHost: "127.0.0.1", OllamaPort: 18998}
	sup := supervisor.New(cfg, nil, nil, nil, supervisor.Options{ProbeInterval: 50 * time.Millisecond, StartPoll: 10 * time.Millisecond, Grace: time.Second})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		sup.Shutdown(ctx)
	})
	h := &harness{t: t, dir: dir, cfg: cfg, fake: fake, modelsDir: filepath.Join(dir, "models-vol", "Snug Harbor", "models")}
	h.svc = New(Options{
		Config: cfg, Supervisor: sup, BaseURL: srv.URL, Linger: linger, StartWait: 10 * time.Second,
		ModelsDir: func() string { h.mu.Lock(); defer h.mu.Unlock(); return h.modelsDir },
	})
	return h
}

func (h *harness) setModelsDir(d string) {
	h.mu.Lock()
	h.modelsDir = d
	h.mu.Unlock()
	h.svc.Refresh(context.Background())
}

// runtime returns a served runtime-ollama entry whose ollama binary is a script that logs and sleeps.
func (h *harness) runtime() core.Served {
	h.t.Helper()
	dir := filepath.Join(h.dir, "vol", "Snug Harbor", "runtime", "runtime-ollama", "0.40.21")
	if err := os.MkdirAll(filepath.Join(dir, "lib", "ollama"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"args: $*\" > \"$HOME/args.txt\"\nenv > \"$HOME/env.tmp\" && mv \"$HOME/env.tmp\" \"$HOME/env.txt\"\n" +
		"echo 'time=2026-10-01T10:00:00.000Z level=INFO source=types.go:131 msg=\"inference compute\" id=0 library=Metal name=Metal description=\"Apple M3\"'\n" +
		"exec sleep 300\n"
	if err := os.WriteFile(filepath.Join(dir, "ollama"), []byte(script), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lib", "ollama", "libggml-base.dylib"), []byte("x"), 0o644); err != nil {
		h.t.Fatal(err)
	}
	v := "0.40.21"
	return core.Served{
		Entry: &model.StoreEntry{ID: "stk_01JD0000000000000000000001", SupplyID: "runtime-ollama", State: model.StoreReady, Version: &v},
		Item:  &manifest.Supply{ID: "runtime-ollama", Category: "runtime", Serve: manifest.Serve{Service: ServiceID}},
		Dir:   dir,
	}
}

func modelEntry(storeID, name string) core.Served {
	v := "sha256:1f2e3d"
	return core.Served{
		Entry: &model.StoreEntry{
			ID: storeID, SupplyID: "ai-" + strings.ReplaceAll(name, ":", "-"), State: model.StoreReady, Version: &v,
			Internal: model.StoreInternal{Meta: map[string]string{"ollama_name": name}},
		},
		Item: &manifest.Supply{ID: "ai-model", Category: "ai", Serve: manifest.Serve{Service: ServiceID}},
	}
}

func waitState(t *testing.T, p *supervisor.Process, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for p.State() != want {
		if time.Now().After(deadline) {
			t.Fatalf("state = %s (%s), want %s", p.State(), reason(p), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func reason(p *supervisor.Process) string {
	if r := p.Status().StateReason; r != nil {
		return *r
	}
	return ""
}

func TestRunsOnlyWithModels(t *testing.T) {
	h := newHarness(t, time.Minute)
	ctx := context.Background()
	p := h.svc.Process()
	waitState(t, p, supervisor.Unavailable)

	h.setModelsDir("")
	rt := h.runtime()
	if err := h.svc.Activate(ctx, rt); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, supervisor.Stopped)
	if r := reason(p); r != reasonModelsOffline {
		t.Errorf("reason = %q", r)
	}
	if err := h.svc.Pull(ctx, "qwen3:0.6b", nil); !errors.Is(err, ErrDown) {
		t.Errorf("pull with the models dock offline: %v", err)
	}

	h.setModelsDir(filepath.Join(h.dir, "models-vol", "Snug Harbor", "models"))
	waitState(t, p, supervisor.Stopped)
	if r := reason(p); r != reasonNoModels {
		t.Errorf("reason = %q", r)
	}
	if err := h.svc.Health(ctx, rt); err != nil {
		t.Errorf("runtime health while idle: %v", err)
	}

	h.fake.add("qwen3:0.6b", "1f2e3d")
	m := modelEntry("stk_01JD0000000000000000000002", "qwen3:0.6b")
	if err := h.svc.Activate(ctx, m); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, supervisor.Running)
	if err := h.svc.Health(ctx, rt); err != nil {
		t.Errorf("runtime health: %v", err)
	}
	st := p.Status()
	if st.Serving != 1 || st.Version == nil || *st.Version != "0.40.21" {
		t.Errorf("status serving=%d version=%v", st.Serving, st.Version)
	}

	home := filepath.Join(h.cfg.StateDir, "ollama")
	var env []byte
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if env, _ = os.ReadFile(filepath.Join(home, "env.txt")); len(env) > 0 || time.Now().After(deadline) {
			break
		}
	}
	for _, want := range []string{
		"OLLAMA_HOST=127.0.0.1:18998", "OLLAMA_MODELS=" + filepath.Join(h.dir, "models-vol", "Snug Harbor", "models"),
		"OLLAMA_MAX_LOADED_MODELS=2", "OLLAMA_NOPRUNE=1", "HOME=" + home,
	} {
		if !slices.Contains(strings.Split(string(env), "\n"), want) {
			t.Errorf("env lacks %s:\n%s", want, env)
		}
	}
	if args, _ := os.ReadFile(filepath.Join(home, "args.txt")); strings.TrimSpace(string(args)) != "args: serve" {
		t.Errorf("args = %q", args)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "models-vol", "Snug Harbor", "models")); err != nil {
		t.Errorf("models dir not created: %v", err)
	}

	// No model loaded: the GPU comes from the inference compute log line.
	var gpu *bool
	for deadline := time.Now().Add(5 * time.Second); gpu == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		_, _, gpu = h.svc.OllamaState(ctx)
	}
	state, version, gpu := h.svc.OllamaState(ctx)
	if state != supervisor.Running || version == nil || *version != "0.40.21" || gpu == nil || !*gpu {
		t.Errorf("OllamaState = %s %v %v", state, version, gpu)
	}

	if err := h.svc.Deactivate(ctx, m); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, supervisor.Stopped)
	if r := reason(p); r != reasonNoModels {
		t.Errorf("reason = %q", r)
	}
	if err := h.svc.Deactivate(ctx, rt); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, supervisor.Unavailable)
	if _, _, err := h.svc.Has(ctx, "qwen3:0.6b"); !errors.Is(err, ErrDown) {
		t.Errorf("has without runtime: %v", err)
	}
}

func TestPullStartsOllama(t *testing.T) {
	h := newHarness(t, 200*time.Millisecond)
	ctx := context.Background()
	p := h.svc.Process()
	if err := h.svc.Activate(ctx, h.runtime()); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, supervisor.Stopped)

	var got [][2]int64
	var msgs []string
	if err := h.svc.Pull(ctx, "qwen3:0.6b", func(done, total int64, msg string) {
		got = append(got, [2]int64{done, total})
		msgs = append(msgs, msg)
	}); err != nil {
		t.Fatal(err)
	}
	last := got[len(got)-1]
	if last != [2]int64{300, 300} || msgs[len(msgs)-1] != "success" {
		t.Errorf("last progress = %v %q", last, msgs[len(msgs)-1])
	}
	for i := 1; i < len(got); i++ {
		if got[i][0] < got[i-1][0] {
			t.Errorf("progress went back: %v", got)
		}
	}
	if p.State() != supervisor.Running {
		t.Errorf("state after pull = %s", p.State())
	}

	digest, ok, err := h.svc.Has(ctx, "Qwen3:0.6b")
	if err != nil || !ok || digest != "sha256:1f2e3d" {
		t.Errorf("Has = %q %v %v", digest, ok, err)
	}
	if _, ok, err := h.svc.Has(ctx, "llama3.2"); ok || err != nil {
		t.Errorf("Has(llama3.2) = %v %v", ok, err)
	}
	if out, err := h.svc.Generate(ctx, "qwen3:0.6b", "Say OK"); err != nil || out != "OK" {
		t.Errorf("Generate = %q %v", out, err)
	}

	err = h.svc.Pull(ctx, "missing", nil)
	if err == nil || !strings.Contains(err.Error(), "file does not exist") {
		t.Errorf("pull missing: %v", err)
	}

	if err := h.svc.Delete(ctx, "qwen3:0.6b"); err != nil {
		t.Error(err)
	}
	if err := h.svc.Delete(ctx, "qwen3:0.6b"); err != nil {
		t.Errorf("delete again: %v", err)
	}

	// With no model stowed, Ollama stops once the linger period passes.
	waitState(t, p, supervisor.Stopped)
	if r := reason(p); r != reasonNoModels {
		t.Errorf("reason = %q", r)
	}
}

func TestModelHealth(t *testing.T) {
	h := newHarness(t, time.Minute)
	ctx := context.Background()
	if err := h.svc.Activate(ctx, h.runtime()); err != nil {
		t.Fatal(err)
	}
	h.fake.add("qwen3:0.6b", "1f2e3d")
	h.fake.add("nomic-embed-text:latest", "4a5b6c")
	chat := modelEntry("stk_01JD0000000000000000000002", "qwen3:0.6b")
	embed := modelEntry("stk_01JD0000000000000000000003", "nomic-embed-text")
	for _, m := range []core.Served{chat, embed} {
		if err := h.svc.Activate(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.svc.Health(ctx, chat); err != nil {
		t.Fatal(err)
	}
	h.fake.mu.Lock()
	gen := h.fake.lastGen
	h.fake.mu.Unlock()
	if opts, _ := gen["options"].(map[string]any); opts["num_predict"] != float64(1) {
		t.Errorf("generate options = %v", gen)
	}
	if h.fake.called("POST /api/embed") != 0 {
		t.Error("chat model health embedded")
	}
	if err := h.svc.Health(ctx, embed); err != nil {
		t.Fatal(err)
	}
	if h.fake.called("POST /api/embed") != 1 {
		t.Error("embedding model health did not embed")
	}
	if err := h.svc.Health(ctx, modelEntry("stk_01JD0000000000000000000004", "gone:1b")); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("health of a missing model: %v", err)
	}
}

func TestChatter(t *testing.T) {
	h := newHarness(t, time.Minute)
	ctx := context.Background()

	if err := h.svc.Chat(ctx, ollamaapi.ChatRequest{Model: "qwen3:0.6b"}, func(ollamaapi.ChatChunk) error { return nil }); !errors.Is(err, ErrDown) {
		t.Errorf("chat while unavailable: %v", err)
	}
	if _, err := h.svc.LoadedModels(ctx); !errors.Is(err, ErrDown) {
		t.Errorf("loaded models while unavailable: %v", err)
	}
	if state, _, _ := h.svc.OllamaState(ctx); state != supervisor.Unavailable {
		t.Errorf("state = %s", state)
	}

	if err := h.svc.Activate(ctx, h.runtime()); err != nil {
		t.Fatal(err)
	}
	h.fake.add("qwen3:0.6b", "1f2e3d")
	if err := h.svc.Activate(ctx, modelEntry("stk_01JD0000000000000000000002", "qwen3:0.6b")); err != nil {
		t.Fatal(err)
	}
	waitState(t, h.svc.Process(), supervisor.Running)

	var chunks []ollamaapi.ChatChunk
	err := h.svc.Chat(ctx, ollamaapi.ChatRequest{
		Model: "qwen3:0.6b", Stream: true, Messages: []ollamaapi.Message{{Role: "user", Content: "How do I purify water?"}},
		Tools: []ollamaapi.Tool{{Type: "function", Function: ollamaapi.ToolFunction{Name: "search_library", Parameters: json.RawMessage(`{"type":"object"}`)}}},
	}, func(c ollamaapi.ChatChunk) error { chunks = append(chunks, c); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 4 || chunks[0].Message.Thinking != "Let me search." || !chunks[3].Done || chunks[3].EvalCount != 3 {
		t.Fatalf("chunks = %+v", chunks)
	}
	if tc := chunks[1].Message.ToolCalls; len(tc) != 1 || tc[0].Function.Name != "search_library" || tc[0].Function.Arguments["query"] != "boil water" {
		t.Errorf("tool calls = %+v", tc)
	}
	stop := errors.New("stop")
	if err := h.svc.Chat(ctx, ollamaapi.ChatRequest{Model: "qwen3:0.6b", Stream: true}, func(ollamaapi.ChatChunk) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("callback error = %v", err)
	}
	if err := h.svc.Chat(ctx, ollamaapi.ChatRequest{Model: "nope"}, func(ollamaapi.ChatChunk) error { return nil }); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("chat with a missing model: %v", err)
	}
	var whole string
	if err := h.svc.Chat(ctx, ollamaapi.ChatRequest{Model: "qwen3:0.6b"}, func(c ollamaapi.ChatChunk) error { whole = c.Message.Content; return nil }); err != nil || whole != "whole" {
		t.Errorf("non-streaming chat = %q %v", whole, err)
	}

	emb, err := h.svc.Embed(ctx, "qwen3:0.6b", []string{"a", "b"})
	if err != nil || len(emb) != 2 || emb[1][2] != 1 {
		t.Errorf("Embed = %v %v", emb, err)
	}

	models, err := h.svc.Models(ctx)
	if err != nil || len(models) != 1 {
		t.Fatalf("Models = %v %v", models, err)
	}
	if m := models[0]; m.Name != "qwen3:0.6b" || m.Digest != "sha256:1f2e3d" || m.ContextLen != 40960 || !slices.Contains(m.Capabilities, "tools") || m.Quantization != "Q4_K_M" {
		t.Errorf("model = %+v", m)
	}
	if _, err := h.svc.Models(ctx); err != nil {
		t.Fatal(err)
	}
	if n := h.fake.called("POST /api/show"); n != 1 {
		t.Errorf("show called %d times, want 1 (cached)", n)
	}

	h.fake.mu.Lock()
	h.fake.loaded = []ollamaapi.RunningModel{{Name: "qwen3:0.6b", Size: 1 << 30, SizeVRAM: 0}}
	h.fake.mu.Unlock()
	names, err := h.svc.LoadedModels(ctx)
	if err != nil || !slices.Equal(names, []string{"qwen3:0.6b"}) {
		t.Errorf("LoadedModels = %v %v", names, err)
	}
	if _, _, gpu := h.svc.OllamaState(ctx); gpu == nil || *gpu {
		t.Errorf("gpu = %v, want false (model loaded in RAM)", gpu)
	}
}

func TestNormalizeName(t *testing.T) {
	for in, want := range map[string]string{
		"qwen3":                               "qwen3:latest",
		"Qwen3:8B":                            "qwen3:8b",
		"registry.ollama.ai/library/qwen3:4b": "qwen3:4b",
		"hf.co/bartowski/Phi-4-GGUF":          "hf.co/bartowski/phi-4-gguf:latest",
		"localhost:5000/ns/model":             "localhost:5000/ns/model:latest",
	} {
		if got := NormalizeName(in); got != want {
			t.Errorf("NormalizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFindBinary(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ollama"), []byte("not executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := findBinary(dir, "ollama"); !errors.Is(err, core.ErrFormat) {
		t.Errorf("non-executable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "ollama"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := findBinary(dir, "ollama"); err != nil || got != filepath.Join(dir, "bin", "ollama") {
		t.Errorf("findBinary = %q %v", got, err)
	}
}
