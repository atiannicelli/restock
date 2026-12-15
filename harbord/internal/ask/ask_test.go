package ask

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/documents"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ollamaapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// reply scripts one /api/chat response of the fake Ollama.
type reply struct {
	thinking []string
	content  []string
	calls    []ollamaapi.ToolCall
	// hold, when set, keeps the response open after the content until it's closed or the client goes away.
	hold   chan struct{}
	status int
}

func call(name string, args map[string]any) ollamaapi.ToolCall {
	return ollamaapi.ToolCall{Function: ollamaapi.ToolCallFunction{Name: name, Arguments: args}}
}

// fakeOllama serves the parts of Ollama's HTTP API that Ask and documents use.
type fakeOllama struct {
	srv *httptest.Server

	mu     sync.Mutex
	models []ollamaapi.ModelInfo
	down   bool
	reqs   []ollamaapi.ChatRequest
	script []reply
	onChat func(ollamaapi.ChatRequest) reply
}

func newFakeOllama(t *testing.T) *fakeOllama {
	o := &fakeOllama{}
	o.srv = httptest.NewServer(http.HandlerFunc(o.handle))
	t.Cleanup(o.srv.Close)
	return o
}

func (o *fakeOllama) handle(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	down := o.down
	o.mu.Unlock()
	if down {
		http.Error(w, "connection refused", http.StatusBadGateway)
		return
	}
	switch r.URL.Path {
	case "/api/tags":
		o.mu.Lock()
		models := append([]ollamaapi.ModelInfo{}, o.models...)
		o.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"models": models})
	case "/api/ps":
		json.NewEncoder(w).Encode(map[string]any{"models": []any{}})
	case "/api/embed":
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		out := make([][]float32, len(req.Input))
		for i, s := range req.Input {
			out[i] = embed(s)
		}
		json.NewEncoder(w).Encode(map[string]any{"model": req.Model, "embeddings": out})
	case "/api/chat":
		var req ollamaapi.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		o.mu.Lock()
		o.reqs = append(o.reqs, req)
		rep := reply{content: []string{"Nothing more to add."}}
		switch {
		case len(o.script) > 0:
			rep, o.script = o.script[0], o.script[1:]
		case o.onChat != nil:
			rep = o.onChat(req)
		}
		o.mu.Unlock()
		if rep.status != 0 {
			http.Error(w, `{"error":"model runner crashed"}`, rep.status)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		send := func(c ollamaapi.ChatChunk) {
			c.Model = req.Model
			c.Message.Role = "assistant"
			json.NewEncoder(w).Encode(c)
			w.(http.Flusher).Flush()
		}
		for _, t := range rep.thinking {
			send(ollamaapi.ChatChunk{Message: ollamaapi.Message{Thinking: t}})
		}
		for _, t := range rep.content {
			send(ollamaapi.ChatChunk{Message: ollamaapi.Message{Content: t}})
		}
		if len(rep.calls) > 0 {
			send(ollamaapi.ChatChunk{Message: ollamaapi.Message{ToolCalls: rep.calls}})
		}
		if rep.hold != nil {
			select {
			case <-rep.hold:
			case <-r.Context().Done():
				return
			}
		}
		send(ollamaapi.ChatChunk{Done: true, DoneReason: "stop", PromptEvalCount: 120, EvalCount: len(rep.content) + 2})
	default:
		http.NotFound(w, r)
	}
}

func (o *fakeOllama) push(rs ...reply) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.script = append(o.script, rs...)
}

func (o *fakeOllama) requests() []ollamaapi.ChatRequest {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]ollamaapi.ChatRequest{}, o.reqs...)
}

func (o *fakeOllama) set(fn func(o *fakeOllama)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	fn(o)
}

// embed hashes words into a small normalised vector.
func embed(s string) []float32 {
	v := make([]float32, 16)
	for _, w := range strings.Fields(strings.ToLower(s)) {
		h := fnv.New32a()
		h.Write([]byte(strings.Trim(w, ".,;:!?")))
		v[h.Sum32()%16]++
	}
	var n float64
	for _, x := range v {
		n += float64(x * x)
	}
	if n > 0 {
		for i := range v {
			v[i] /= float32(math.Sqrt(n))
		}
	}
	return v
}

// ollamaHTTP is a minimal Chatter over the Ollama HTTP API, so the tests exercise the wire format.
type ollamaHTTP struct{ base string }

func (c ollamaHTTP) post(ctx context.Context, path string, in any) (*http.Response, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, fmt.Errorf("ollama %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

func (c ollamaHTTP) Chat(ctx context.Context, req ollamaapi.ChatRequest, fn func(ollamaapi.ChatChunk) error) error {
	resp, err := c.post(ctx, "/api/chat", req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	for {
		var ch ollamaapi.ChatChunk
		if err := dec.Decode(&ch); err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("ollama closed the stream early")
			}
			return err
		}
		if err := fn(ch); err != nil {
			return err
		}
		if ch.Done {
			return nil
		}
	}
}

func (c ollamaHTTP) Embed(ctx context.Context, model string, input []string) ([][]float32, error) {
	resp, err := c.post(ctx, "/api/embed", map[string]any{"model": model, "input": input})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	return out.Embeddings, json.NewDecoder(resp.Body).Decode(&out)
}

func (c ollamaHTTP) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c ollamaHTTP) Models(ctx context.Context) ([]ollamaapi.ModelInfo, error) {
	var out struct {
		Models []ollamaapi.ModelInfo `json:"models"`
	}
	return out.Models, c.get(ctx, "/api/tags", &out)
}

func (c ollamaHTTP) Running(ctx context.Context) ([]ollamaapi.RunningModel, error) {
	var out struct {
		Models []ollamaapi.RunningModel `json:"models"`
	}
	return out.Models, c.get(ctx, "/api/ps", &out)
}

type fakeLibrary struct {
	mu        sync.Mutex
	available bool
	hits      []LibraryHit
	articles  map[string]Article
	queries   []string
}

func (l *fakeLibrary) Available(context.Context) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.available
}

func (l *fakeLibrary) Search(_ context.Context, q, _ string, limit int) ([]LibraryHit, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.queries = append(l.queries, q)
	return l.hits[:min(limit, len(l.hits))], nil
}

func (l *fakeLibrary) Article(_ context.Context, book, path string) (Article, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, ok := l.articles[book+"/"+path]
	if !ok {
		return Article{}, errors.New("no such article")
	}
	return a, nil
}

type fakePlaces struct {
	mu      sync.Mutex
	places  []Place
	queries []PlaceQuery
}

func (p *fakePlaces) Available(context.Context) bool { return true }

func (p *fakePlaces) Search(_ context.Context, q PlaceQuery) ([]Place, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queries = append(p.queries, q)
	return p.places, nil
}

const placeID = "08f2baa8a10c4b2a0345c3e1b2d4f6a7"

var (
	qwen8  = Model{StoreID: ids.New(ids.Stores), Name: "qwen3:8b", Title: "Qwen3 8B", Family: "qwen3", Capabilities: []string{"completion", "tools", "thinking"}, ContextLength: 40960, RAMBytes: 6e9}
	nomic  = Model{StoreID: ids.New(ids.Stores), Name: "nomic-embed-text:latest", Title: "Nomic Embed Text", Capabilities: []string{"embedding"}, RAMBytes: 3e8}
	gemma3 = Model{StoreID: ids.New(ids.Stores), Name: "gemma3:4b", Title: "Gemma 3 4B", Capabilities: []string{"completion", "vision"}, RAMBytes: 4e9}
)

func installed(ms ...Model) []ollamaapi.ModelInfo {
	var out []ollamaapi.ModelInfo
	for _, m := range ms {
		out = append(out, ollamaapi.ModelInfo{Name: m.Name, Size: m.RAMBytes, Capabilities: m.Capabilities, ContextLen: m.ContextLength})
	}
	return out
}

type fixture struct {
	svc      *Service
	docs     *documents.Service
	db       *store.DB
	ol       *fakeOllama
	lib      *fakeLibrary
	places   *fakePlaces
	srv      *httptest.Server
	contract *apitest.Contract

	mu     sync.Mutex
	stowed []Model
	offset time.Duration
}

func newFixture(t *testing.T, mod func(*Options)) *fixture {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	dir, err := os.MkdirTemp(".", ".test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fixture{db: db, ol: newFakeOllama(t), contract: apitest.Portal(t), stowed: []Model{qwen8, nomic}}
	f.ol.models = installed(qwen8, nomic)
	f.lib = &fakeLibrary{available: true,
		hits: []LibraryHit{{BookID: "wikipedia_en_medicine_maxi", BookTitle: "Wikipedia Medicine", Path: "A/Burn",
			Title: "Burn", Snippet: "A burn is an injury to skin caused by heat."}},
		articles: map[string]Article{"wikipedia_en_medicine_maxi/A/Burn": {Title: "Burn", BookTitle: "Wikipedia Medicine",
			Text: "Cool the burn under cool running water for 20 minutes. Do not use ice."}}}
	dist := 1300.0
	f.places = &fakePlaces{places: []Place{{ID: placeID, Kind: "place", Name: "Montreal General Hospital",
		Category: "hospital", Address: "1650 Cedar Ave", Phone: "+1 514-934-1934",
		Location: Location{Lat: 45.4968, Lon: -73.5885}, DistanceM: &dist}}}
	chatter := ollamaHTTP{base: f.ol.srv.URL}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	f.docs, err = documents.New(documents.Options{DB: db, Dir: dir, Chatter: chatter, Log: log,
		Config: func(ctx context.Context) documents.Config { return f.svc.DocumentsConfig(ctx) }})
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		DB: db, Chatter: chatter, Library: f.lib, Places: f.places, Documents: f.docs,
		Models: func(context.Context) ([]Model, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return append([]Model{}, f.stowed...), nil
		},
		Budget:    func() int64 { return 16 << 30 },
		Heartbeat: 40 * time.Millisecond,
		Log:       log,
		Now: func() time.Time {
			f.mu.Lock()
			defer f.mu.Unlock()
			return time.Now().Add(f.offset)
		},
	}
	if mod != nil {
		mod(&opts)
	}
	f.svc, err = New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); f.docs.Close() })
	f.docs.Start(ctx)
	if err := f.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	f.svc.Mount(mux, "/api/v1")
	f.docs.MountPortal(mux, "/api/v1")
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	t.Cleanup(f.svc.Close)
	return f
}

// refresh drops the cached Ollama model list.
func (f *fixture) refresh() {
	f.svc.cacheMu.Lock()
	f.svc.cacheAt = time.Time{}
	f.svc.cacheMu.Unlock()
}

func (f *fixture) setModels(stowed []Model, inst ...Model) {
	f.mu.Lock()
	f.stowed = stowed
	f.mu.Unlock()
	f.ol.set(func(o *fakeOllama) { o.models = installed(inst...) })
	f.refresh()
}

func (f *fixture) patch(t *testing.T, js string) AiSettings {
	t.Helper()
	a, err := f.svc.PatchAISettings(context.Background(), json.RawMessage(js))
	if err != nil {
		t.Fatalf("patch %s: %v", js, err)
	}
	f.refresh()
	return a
}

func (f *fixture) request(t *testing.T, ctx context.Context, method, path string, body io.Reader, ct, client string, hdr map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, f.srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if client != "" {
		req.AddCookie(&http.Cookie{Name: ClientCookie, Value: client})
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// do sends a JSON request and checks the response against the portal contract.
func (f *fixture) do(t *testing.T, method, path, body, client string) (*http.Response, []byte) {
	t.Helper()
	var rd io.Reader
	ct := ""
	if body != "" {
		rd, ct = strings.NewReader(body), "application/json"
	}
	resp := f.request(t, context.Background(), method, path, rd, ct, client, nil)
	return resp, f.contract.Check(t, "/api/v1", resp)
}

func decode[T any](t *testing.T, b []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return v
}

func wantStatus(t *testing.T, resp *http.Response, body []byte, status int, code string) map[string]any {
	t.Helper()
	if resp.StatusCode != status {
		t.Fatalf("%s %s: status %d, want %d: %s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, status, body)
	}
	if code == "" {
		return nil
	}
	m := decode[map[string]any](t, body)
	if m["code"] != code {
		t.Fatalf("code %v, want %s: %s", m["code"], code, body)
	}
	return m
}

func (f *fixture) newSession(t *testing.T, client string) string {
	t.Helper()
	resp, b := f.do(t, http.MethodPost, "/api/v1/ask/sessions", "", client)
	wantStatus(t, resp, b, http.StatusCreated, "")
	return decode[Session](t, b).ID
}

func (f *fixture) session(t *testing.T, sid, client string) Session {
	t.Helper()
	resp, b := f.do(t, http.MethodGet, "/api/v1/ask/sessions/"+sid, "", client)
	wantStatus(t, resp, b, http.StatusOK, "")
	return decode[Session](t, b)
}

type sseEvent struct {
	typ  string
	id   int
	raw  string
	data map[string]any
}

type sseStream struct {
	f      *fixture
	resp   *http.Response
	events chan sseEvent
	lastID int
	mu     sync.Mutex
	pings  int
}

// open starts a streaming request and checks its status and content type against the contract.
func (f *fixture) open(t *testing.T, method, path, body, client string, lastID int) *sseStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var rd io.Reader
	ct := ""
	if body != "" {
		rd, ct = strings.NewReader(body), "application/json"
	}
	hdr := map[string]string{}
	if lastID > 0 {
		hdr["Last-Event-ID"] = strconv.Itoa(lastID)
	}
	resp := f.request(t, ctx, method, path, rd, ct, client, hdr)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s: status %d: %s", method, path, resp.StatusCode, b)
	}
	if err := f.contract.Validate(method, strings.TrimPrefix(path, "/api/v1"), resp.StatusCode, resp.Header.Get("Content-Type"), nil); err != nil {
		t.Error(err)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q", got)
	}
	s := &sseStream{f: f, resp: resp, events: make(chan sseEvent, 1000), lastID: lastID}
	go func() {
		defer close(s.events)
		br := bufio.NewReader(resp.Body)
		var ev sseEvent
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSuffix(line, "\n")
			switch {
			case line == "":
				if ev.typ != "" {
					s.events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, ":"):
				s.mu.Lock()
				s.pings++
				s.mu.Unlock()
			case strings.HasPrefix(line, "event: "):
				ev.typ = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "id: "):
				ev.id, _ = strconv.Atoi(strings.TrimPrefix(line, "id: "))
			case strings.HasPrefix(line, "data: "):
				ev.raw = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return s
}

// next returns the next event, checking its id and its payload against the AskEvent schema.
func (s *sseStream) next(t *testing.T) sseEvent {
	t.Helper()
	select {
	case e, ok := <-s.events:
		if !ok {
			t.Fatal("stream ended")
		}
		if e.id != s.lastID+1 {
			t.Errorf("event %s id %d, want %d", e.typ, e.id, s.lastID+1)
		}
		s.lastID = e.id
		e.data = decode[map[string]any](t, []byte(e.raw))
		if err := s.f.contract.ValidateValue("AskEvent", e.data); err != nil {
			t.Errorf("%s event: %v\n%s", e.typ, err, e.raw)
		}
		if e.data["type"] != e.typ {
			t.Errorf("event %s has type %v", e.typ, e.data["type"])
		}
		return e
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for an event")
	}
	return sseEvent{}
}

// until reads events up to and including the first of type typ.
func (s *sseStream) until(t *testing.T, typ string) []sseEvent {
	t.Helper()
	var out []sseEvent
	for {
		e := s.next(t)
		out = append(out, e)
		if e.typ == typ {
			return out
		}
	}
}

// rest reads the stream to its end, which must be a done or error event.
func (s *sseStream) rest(t *testing.T) []sseEvent {
	t.Helper()
	var out []sseEvent
	for {
		e := s.next(t)
		out = append(out, e)
		if e.typ == "done" || e.typ == "error" {
			select {
			case extra, ok := <-s.events:
				if ok {
					t.Errorf("event %s after %s", extra.typ, e.typ)
				}
			case <-time.After(5 * time.Second):
				t.Error("stream stayed open after the final event")
			}
			return out
		}
	}
}

func types(evs []sseEvent) string {
	var out []string
	for _, e := range evs {
		out = append(out, e.typ)
	}
	return strings.Join(out, ",")
}

func doneMessage(t *testing.T, e sseEvent) Message {
	t.Helper()
	if e.typ != "done" {
		t.Fatalf("final event %s: %s", e.typ, e.raw)
	}
	b, _ := json.Marshal(e.data["message"])
	return decode[Message](t, b)
}

func (f *fixture) ask(t *testing.T, sid, client, body string) (*sseStream, []sseEvent) {
	t.Helper()
	s := f.open(t, http.MethodPost, "/api/v1/ask/sessions/"+sid+"/messages", body, client, 0)
	return s, s.rest(t)
}

func toolNames(req ollamaapi.ChatRequest) []string {
	var out []string
	for _, t := range req.Tools {
		out = append(out, t.Function.Name)
	}
	return out
}

func TestInfoAndModelChoice(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()

	resp, b := f.do(t, http.MethodGet, "/api/v1/ask", "", "")
	wantStatus(t, resp, b, http.StatusOK, "")
	info := decode[Info](t, b)
	if !info.Available || info.Reason != nil || info.Model == nil || info.Model.Name != "qwen3:8b" {
		t.Fatalf("info: %s", b)
	}
	if *info.Model.ContextLength != 40960 || strings.Join(info.Model.Capabilities, ",") != "completion,tools,thinking" {
		t.Errorf("model: %+v", info.Model)
	}
	avail := map[string]bool{}
	for _, tl := range info.Tools {
		avail[tl.Name] = tl.Available
	}
	if !avail[ToolSearchLibrary] || !avail[ToolReadArticle] || !avail[ToolSearchPlaces] || avail[ToolSearchMyDocs] {
		t.Errorf("tools: %v", avail)
	}
	if info.Uploads.Allowed || *info.Uploads.Reason != "disabled" || info.Uploads.MaxBytes != 25_000_000 ||
		info.Uploads.MaxFiles != 5 || info.Queue.Max != 8 || info.MaxToolRounds != 6 || info.RetentionDays != 30 {
		t.Errorf("info: %s", b)
	}

	qwen14 := Model{StoreID: ids.New(ids.Stores), Name: "qwen3:14b", Capabilities: qwen8.Capabilities, RAMBytes: 9e9}
	qwen32 := Model{StoreID: ids.New(ids.Stores), Name: "qwen3:32b", Capabilities: qwen8.Capabilities, RAMBytes: 20e9}
	all := []Model{qwen8, qwen14, qwen32, nomic, gemma3}
	f.setModels(all, all...)
	if m := f.svc.ChatModel(ctx); m == nil || m.Name != "qwen3:14b" {
		t.Errorf("default chat model %+v, want the largest that fits", m)
	}
	f.patch(t, `{"chat_model": "`+qwen8.StoreID+`"}`)
	if m := f.svc.ChatModel(ctx); m == nil || m.Name != "qwen3:8b" {
		t.Errorf("configured chat model %+v", m)
	}
	f.patch(t, `{"chat_model": "`+gemma3.StoreID+`"}`)
	if m := f.svc.ChatModel(ctx); m == nil || m.Name != "qwen3:14b" {
		t.Errorf("a configured model without tools should fall back, got %+v", m)
	}
	if m := f.svc.EmbeddingChoice(ctx); m == nil || m.StoreID != nomic.StoreID {
		t.Errorf("embedding model %+v", m)
	}

	f.setModels([]Model{qwen8, qwen14}, qwen8)
	if m := f.svc.ChatModel(ctx); m == nil || m.Name != "qwen3:8b" {
		t.Errorf("a model Ollama doesn't have was chosen: %+v", m)
	}

	sid := f.newSession(t, "client-a")
	for _, tc := range []struct {
		stowed, inst  []Model
		down          bool
		reason, admin string
	}{
		{stowed: []Model{gemma3, nomic}, inst: []Model{gemma3, nomic}, reason: ReasonNoToolsModel, admin: "no_tools_model"},
		{stowed: []Model{nomic}, inst: []Model{nomic}, reason: ReasonNoModel, admin: "no_model"},
		{stowed: []Model{qwen8}, inst: []Model{qwen8}, down: true, reason: ReasonServiceDown, admin: "ollama_down"},
	} {
		f.setModels(tc.stowed, tc.inst...)
		f.ol.set(func(o *fakeOllama) { o.down = tc.down })
		resp, b := f.do(t, http.MethodGet, "/api/v1/ask", "", "")
		info := decode[Info](t, b)
		if resp.StatusCode != http.StatusOK || info.Available || info.Reason == nil || *info.Reason != tc.reason {
			t.Errorf("%s: %s", tc.reason, b)
		}
		ok, reason, depth, sessions := f.svc.AskStatus(ctx)
		if ok || reason == nil || *reason != tc.admin || depth != 0 || sessions != 1 {
			t.Errorf("AskStatus %v %v %d %d, want %s", ok, reason, depth, sessions, tc.admin)
		}
		resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions/"+sid+"/messages", `{"content":"hi"}`, "client-a")
		m := wantStatus(t, resp, b, http.StatusServiceUnavailable, "section_unavailable")
		if m["reason"] != tc.reason || m["section"] != "ask" {
			t.Errorf("unavailable problem: %s", b)
		}
	}
	if len(f.ol.requests()) != 0 {
		t.Error("a chat was sent while Ask was unavailable")
	}
	f.ol.set(func(o *fakeOllama) { o.down = false })
	f.refresh()
	if ok, reason, _, _ := f.svc.AskStatus(ctx); !ok || reason != nil {
		t.Errorf("AskStatus after recovery: %v %v", ok, reason)
	}
}

func TestAISettings(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	admin := apitest.Admin(t)

	a, err := f.svc.AISettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.ValidateValue("AiSettings", a); err != nil {
		t.Errorf("defaults: %v", err)
	}
	if a != DefaultAiSettings() || a.Settings() != DefaultSettings() {
		t.Errorf("defaults: %+v", a)
	}

	a = f.patch(t, `{"keep_alive":"PT1H30M","max_queue":4,"allow_uploads":true,"context_length":8192,
		"extra_instructions":"Answer in French.","embedding_model":"`+nomic.StoreID+`"}`)
	if err := admin.ValidateValue("AiSettings", a); err != nil {
		t.Error(err)
	}
	st := f.svc.settings(ctx)
	if st.KeepAlive != 90*time.Minute || st.MaxQueue != 4 || !st.AllowUploads || st.ContextLength != 8192 ||
		st.ExtraInstructions != "Answer in French." || st.EmbeddingModel != nomic.StoreID || st.MaxToolRounds != 6 {
		t.Errorf("settings: %+v", st)
	}
	if got := f.svc.DocumentsConfig(ctx); !got.AllowUploads || got.EmbeddingModel != nomic.Name {
		t.Errorf("documents config: %+v", got)
	}

	a = f.patch(t, `{"context_length":null,"extra_instructions":null}`)
	if a.ContextLength != nil || a.ExtraInstructions != nil || a.MaxQueue != 4 {
		t.Errorf("null should clear only those fields: %+v", a)
	}

	_, err = f.svc.PatchAISettings(ctx, json.RawMessage(`{"max_tool_rounds":0,"keep_alive":"1h","chat_model":"qwen3",
		"upload_max_bytes":5,"allow_uploads":null,"context_length":1024,"color":"red"}`))
	var pe *problem.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid patch: %v", err)
	}
	body := pe.Body()
	if errs, _ := body["errors"].([]problem.FieldError); len(errs) != 7 {
		t.Errorf("field errors: %+v", body["errors"])
	}
	if b, _ := f.svc.AISettings(ctx); b.MaxQueue != 4 || b.MaxToolRounds != 6 {
		t.Errorf("an invalid patch changed the settings: %+v", b)
	}
	if _, err := f.svc.PatchAISettings(ctx, json.RawMessage(`[1]`)); !errors.As(err, &pe) {
		t.Errorf("non-object patch: %v", err)
	}
	if d, err := parseISODuration("P1DT2H3M4S"); err != nil || d != 26*time.Hour+3*time.Minute+4*time.Second {
		t.Errorf("duration %v %v", d, err)
	}
	for _, bad := range []string{"P", "PT", "P1DT", "1h"} {
		if _, err := parseISODuration(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestSessions(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.SessionsPerMinute = 3 })

	resp, b := f.do(t, http.MethodGet, "/api/v1/ask/sessions", "", "")
	wantStatus(t, resp, b, http.StatusUnauthorized, "client_required")
	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions", "", "bad cookie!")
	wantStatus(t, resp, b, http.StatusUnauthorized, "client_required")

	resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions", "", "client-a")
	wantStatus(t, resp, b, http.StatusCreated, "")
	first := decode[Session](t, b)
	if first.Title != "New chat" || first.State != SessionIdle || len(first.Messages) != 0 ||
		resp.Header.Get("Location") != "/api/v1/ask/sessions/"+first.ID ||
		!first.ExpiresAt.Equal(first.UpdatedAt.Add(30*24*time.Hour)) {
		t.Errorf("new session: %s (Location %s)", b, resp.Header.Get("Location"))
	}
	resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions", `{"title":"  Trip prep "}`, "client-a")
	wantStatus(t, resp, b, http.StatusCreated, "")
	if s := decode[Session](t, b); s.Title != "Trip prep" {
		t.Errorf("title %q", s.Title)
	}
	resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions", `{"title":"`+strings.Repeat("x", 201)+`"}`, "client-a")
	wantStatus(t, resp, b, http.StatusUnprocessableEntity, "")
	resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions", `{"name":"x"}`, "client-a")
	wantStatus(t, resp, b, http.StatusUnprocessableEntity, "")
	third := f.newSession(t, "client-a")
	f.newSession(t, "client-b")

	resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions", "", "client-a")
	wantStatus(t, resp, b, http.StatusTooManyRequests, "rate_limited")
	if ra, _ := strconv.Atoi(resp.Header.Get("Retry-After")); ra < 1 {
		t.Errorf("Retry-After %q", resp.Header.Get("Retry-After"))
	}

	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions?limit=2", "", "client-a")
	wantStatus(t, resp, b, http.StatusOK, "")
	page := decode[struct {
		Sessions   []SessionSummary `json:"sessions"`
		Total      int              `json:"total"`
		NextOffset *int             `json:"next_offset"`
	}](t, b)
	if page.Total != 3 || len(page.Sessions) != 2 || page.NextOffset == nil || *page.NextOffset != 2 ||
		page.Sessions[0].ID != third {
		t.Errorf("page 1: %s", b)
	}
	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions?limit=2&offset=2", "", "client-a")
	page = decode[struct {
		Sessions   []SessionSummary `json:"sessions"`
		Total      int              `json:"total"`
		NextOffset *int             `json:"next_offset"`
	}](t, b)
	if len(page.Sessions) != 1 || page.NextOffset != nil || page.Sessions[0].ID != first.ID {
		t.Errorf("page 2: %s", b)
	}
	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions?limit=0", "", "client-a")
	wantStatus(t, resp, b, http.StatusUnprocessableEntity, "")
	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions", "", "client-b")
	if decode[map[string]any](t, b)["total"] != float64(1) {
		t.Errorf("client b: %s", b)
	}

	path := "/api/v1/ask/sessions/" + first.ID
	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		resp, b = f.do(t, method, path, `{"title":"mine now"}`, "client-b")
		wantStatus(t, resp, b, http.StatusNotFound, "not_found")
	}
	resp, b = f.do(t, http.MethodPost, path+"/messages", `{"content":"hi"}`, "client-b")
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")
	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions/nope", "", "client-a")
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")

	resp, b = f.do(t, http.MethodPatch, path, `{"title":"   "}`, "client-a")
	wantStatus(t, resp, b, http.StatusUnprocessableEntity, "")
	resp, b = f.do(t, http.MethodPatch, path, `{}`, "client-a")
	wantStatus(t, resp, b, http.StatusUnprocessableEntity, "")
	resp, b = f.do(t, http.MethodPatch, path, `{"title":"Water"}`, "client-a")
	wantStatus(t, resp, b, http.StatusOK, "")
	if s := decode[Session](t, b); s.Title != "Water" || !s.UpdatedAt.After(first.UpdatedAt) {
		t.Errorf("renamed: %s", b)
	}

	resp, b = f.do(t, http.MethodDelete, path, "", "client-a")
	wantStatus(t, resp, b, http.StatusNoContent, "")
	resp, b = f.do(t, http.MethodGet, path, "", "client-a")
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")
}

func TestAnswerWithTools(t *testing.T) {
	f := newFixture(t, nil)
	sid := f.newSession(t, "client-a")
	f.ol.push(
		reply{calls: []ollamaapi.ToolCall{call(ToolSearchLibrary, map[string]any{"query": "burn first aid"})}},
		reply{calls: []ollamaapi.ToolCall{call(ToolReadArticle, map[string]any{"book": "wikipedia_en_medicine_maxi", "path": "A/Burn"}),
			call("browse_web", map[string]any{"url": "https://example.com"})}},
		reply{content: []string{"Cool the burn under running water ", "for 20 minutes [1]."}},
	)
	_, evs := f.ask(t, sid, "client-a", `{"content":"How do I treat a burn?"}`)
	if got := types(evs); got != "start,tool_call,tool_result,citation,tool_call,tool_result,token,token,done" {
		t.Fatalf("events: %s", got)
	}
	if evs[0].data["model"] != "qwen3:8b" {
		t.Errorf("start: %s", evs[0].raw)
	}
	if c := evs[3].data["citation"].(map[string]any); c["n"] != float64(1) || c["kind"] != "library" ||
		c["url"] != "/library/content/wikipedia_en_medicine_maxi/A/Burn" ||
		c["book_id"] != "wikipedia_en_medicine_maxi" {
		t.Errorf("citation: %s", evs[3].raw)
	}
	if c := evs[2].data["call"].(map[string]any); c["state"] != "ok" || c["result_count"] != float64(1) || c["id"] != "call_1" {
		t.Errorf("tool_result: %s", evs[2].raw)
	}
	msg := doneMessage(t, evs[len(evs)-1])
	if msg.State != StateComplete || msg.Content != "Cool the burn under running water for 20 minutes [1]." ||
		len(msg.Citations) != 1 || len(msg.ToolCalls) != 2 || msg.ToolCalls[1].Name != ToolReadArticle ||
		msg.ToolCalls[1].Round != 2 || msg.Usage == nil || msg.Usage.CompletionTokens == 0 || msg.Thinking != nil {
		t.Errorf("done message: %s", evs[len(evs)-1].raw)
	}

	reqs := f.ol.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d chat requests", len(reqs))
	}
	r0 := reqs[0]
	if got := strings.Join(toolNames(r0), ","); got != "search_library,read_article,search_places" {
		t.Errorf("tools offered: %s", got)
	}
	if r0.Think == nil || *r0.Think || r0.KeepAlive != "30m0s" || r0.Options["num_ctx"] != float64(40960) || !r0.Stream {
		t.Errorf("request: think %v keep_alive %q options %v", r0.Think, r0.KeepAlive, r0.Options)
	}
	if r0.Messages[0].Role != "system" || !strings.Contains(r0.Messages[0].Content, "square brackets") ||
		r0.Messages[len(r0.Messages)-1].Content != "How do I treat a burn?" {
		t.Errorf("prompt: %+v", r0.Messages)
	}
	if last := reqs[1].Messages[len(reqs[1].Messages)-1]; last.Role != "tool" || !strings.Contains(last.Content, "[1] Burn (Wikipedia Medicine)") ||
		!strings.Contains(last.Content, "path: A/Burn") {
		t.Errorf("search result for the model: %+v", last)
	}
	m2 := reqs[2].Messages
	if a, b := m2[len(m2)-2], m2[len(m2)-1]; !strings.Contains(a.Content, "Do not use ice") || !strings.Contains(b.Content, `no tool called "browse_web"`) {
		t.Errorf("round 2 results: %+v / %+v", a, b)
	}

	s := f.session(t, sid, "client-a")
	if s.Title != "How do I treat a burn?" || s.MessageCount != 2 || len(s.Messages) != 2 || s.State != SessionIdle ||
		s.Preview == nil || *s.Preview != "Cool the burn under running water for 20 minutes." ||
		s.Messages[0].Role != "user" || s.Messages[1].ID != msg.ID || s.Messages[1].State != StateComplete {
		t.Errorf("session: %+v", s)
	}

	f.ol.push(reply{content: []string{"Yes, cool water [1]."}})
	_, evs = f.ask(t, sid, "client-a", `{"content":"And for a scald?","tools":[]}`)
	if got := types(evs); got != "start,token,done" {
		t.Errorf("events: %s", got)
	}
	if m := doneMessage(t, evs[len(evs)-1]); len(m.Citations) != 0 {
		t.Errorf("citations without tools: %+v", m.Citations)
	}
	r3 := f.ol.requests()[3]
	if len(r3.Tools) != 0 || !strings.Contains(r3.Messages[0].Content, "no offline sources") {
		t.Errorf("tools [] should send no tools: %v", toolNames(r3))
	}
	var hist []string
	for _, m := range r3.Messages[1:] {
		hist = append(hist, m.Role+": "+m.Content)
	}
	if got := strings.Join(hist, " | "); got != "user: How do I treat a burn? | assistant: Cool the burn under running water for 20 minutes. | user: And for a scald?" {
		t.Errorf("history: %s", got)
	}
	if s := f.session(t, sid, "client-a"); s.Title != "How do I treat a burn?" || s.MessageCount != 4 {
		t.Errorf("session after follow-up: %+v", s.SessionSummary)
	}

	for _, body := range []string{`{}`, `{"content":"  "}`, `{"content":"x","tools":["search_web"]}`,
		`{"content":"x","tools":["search_library","search_library"]}`, `{"content":"` + strings.Repeat("a", 8001) + `"}`,
		`{"content":"x","colour":1}`} {
		resp, b := f.do(t, http.MethodPost, "/api/v1/ask/sessions/"+sid+"/messages", body, "client-a")
		wantStatus(t, resp, b, http.StatusUnprocessableEntity, "")
	}
}

func TestThinkingAndRoundLimit(t *testing.T) {
	f := newFixture(t, nil)
	f.patch(t, `{"max_tool_rounds":2}`)
	f.ol.set(func(o *fakeOllama) {
		o.onChat = func(req ollamaapi.ChatRequest) reply {
			if len(req.Tools) > 0 {
				return reply{thinking: []string{"Look it up."},
					calls: []ollamaapi.ToolCall{call(ToolSearchPlaces, map[string]any{"group": "hospital", "near": "45.5, -73.6"})}}
			}
			return reply{thinking: []string{"Answer now."}, content: []string{"Go to Montreal General Hospital [1]."}}
		}
	})
	sid := f.newSession(t, "client-a")
	_, evs := f.ask(t, sid, "client-a", `{"content":"Nearest hospital?","think":true}`)
	if got := types(evs); got != "start,thinking,tool_call,tool_result,citation,thinking,tool_call,tool_result,thinking,token,done" {
		t.Fatalf("events: %s", got)
	}
	c := evs[4].data["citation"].(map[string]any)
	if c["kind"] != "place" || c["place_id"] != placeID || c["url"] != "/#/maps?place="+placeID ||
		c["location"] == nil || !strings.Contains(c["snippet"].(string), "1.3 km away") {
		t.Errorf("place citation: %s", evs[4].raw)
	}
	msg := doneMessage(t, evs[len(evs)-1])
	if msg.Thinking == nil || *msg.Thinking != "Look it up.Look it up.Answer now." || len(msg.ToolCalls) != 2 ||
		msg.ToolCalls[1].Round != 2 || len(msg.Citations) != 1 {
		t.Errorf("done: %s", evs[len(evs)-1].raw)
	}
	reqs := f.ol.requests()
	if len(reqs) != 3 || len(reqs[2].Tools) != 0 || len(reqs[1].Tools) == 0 {
		t.Fatalf("%d requests; the last one must have no tools", len(reqs))
	}
	if last := reqs[2].Messages[len(reqs[2].Messages)-1]; last.Role != "system" || !strings.Contains(last.Content, "used all your tool calls") {
		t.Errorf("final nudge: %+v", last)
	}
	for _, r := range reqs {
		if r.Think == nil || !*r.Think {
			t.Errorf("think not sent")
		}
	}
	f.places.mu.Lock()
	q := f.places.queries[0]
	f.places.mu.Unlock()
	if q.Group != "hospital" || q.NearPoint == nil || q.NearPoint.Lat != 45.5 || q.Limit != 5 {
		t.Errorf("place query: %+v", q)
	}

	f.setModels([]Model{gemma3, {Name: "llama3.1:8b", Capabilities: []string{"completion", "tools"}, RAMBytes: 5e9}},
		gemma3, Model{Name: "llama3.1:8b", Capabilities: []string{"completion", "tools"}})
	_, evs = f.ask(t, sid, "client-a", `{"content":"Again?","think":true,"tools":[]}`)
	if r := f.ol.requests()[3]; r.Think != nil || r.Model != "llama3.1:8b" {
		t.Errorf("think sent to a model without thinking: %v %s", r.Think, r.Model)
	}
	if types(evs) != "start,token,done" {
		t.Errorf("events: %s", types(evs))
	}
}

func TestQueueStopAndBusy(t *testing.T) {
	f := newFixture(t, nil)
	f.patch(t, `{"max_queue":1}`)
	hold := make(chan struct{})
	defer func() {
		select {
		case <-hold:
		default:
			close(hold)
		}
	}()
	f.ol.push(reply{content: []string{"Partial "}, hold: hold})
	s1, s2, s3 := f.newSession(t, "client-a"), f.newSession(t, "client-b"), f.newSession(t, "client-c")

	st1 := f.open(t, http.MethodPost, "/api/v1/ask/sessions/"+s1+"/messages", `{"content":"first"}`, "client-a", 0)
	st1.until(t, "token")

	resp, b := f.do(t, http.MethodPost, "/api/v1/ask/sessions/"+s1+"/messages", `{"content":"again"}`, "client-a")
	wantStatus(t, resp, b, http.StatusConflict, "session_busy")

	st2 := f.open(t, http.MethodPost, "/api/v1/ask/sessions/"+s2+"/messages", `{"content":"second"}`, "client-b", 0)
	q := st2.next(t)
	if q.typ != "queued" || q.data["position"] != float64(1) || q.data["depth"] != float64(2) {
		t.Fatalf("queued: %s %s", q.typ, q.raw)
	}

	resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions/"+s3+"/messages", `{"content":"third"}`, "client-c")
	wantStatus(t, resp, b, http.StatusServiceUnavailable, "queue_full")
	if resp.Header.Get("Retry-After") != "30" {
		t.Errorf("Retry-After %q", resp.Header.Get("Retry-After"))
	}

	_, b = f.do(t, http.MethodGet, "/api/v1/ask", "", "")
	if info := decode[Info](t, b); info.Queue.Depth != 2 || info.Queue.Max != 1 {
		t.Errorf("queue: %+v", info.Queue)
	}
	if _, _, depth, _ := f.svc.AskStatus(context.Background()); depth != 2 {
		t.Errorf("AskStatus depth %d", depth)
	}
	if s := f.session(t, s1, "client-a"); s.State != SessionGenerating || s.Messages[1].State != StateGenerating ||
		s.Messages[1].Content != "Partial " {
		t.Errorf("generating session: %+v", s)
	}
	if s := f.session(t, s2, "client-b"); s.State != SessionQueued || s.Messages[1].State != StateQueued {
		t.Errorf("queued session: %+v", s)
	}
	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions", "", "client-b")
	if !strings.Contains(string(b), `"state":"queued"`) {
		t.Errorf("list: %s", b)
	}

	resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions/"+s2+"/stop", "", "client-b")
	wantStatus(t, resp, b, http.StatusNoContent, "")
	evs := st2.rest(t)
	if m := doneMessage(t, evs[len(evs)-1]); m.State != StateStopped || m.Content != "" || m.FinishedAt == nil {
		t.Errorf("stopped while queued: %+v", m)
	}

	resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions/"+s1+"/stop", "", "client-a")
	wantStatus(t, resp, b, http.StatusNoContent, "")
	evs = st1.rest(t)
	m := doneMessage(t, evs[len(evs)-1])
	if m.State != StateStopped || m.Content != "Partial " || m.Usage == nil {
		t.Errorf("stopped while generating: %+v", m)
	}
	if s := f.session(t, s1, "client-a"); s.State != SessionIdle || s.Messages[1].State != StateStopped ||
		s.Messages[1].Content != "Partial " {
		t.Errorf("after stop: %+v", s.Messages[1])
	}
	resp, b = f.do(t, http.MethodPost, "/api/v1/ask/sessions/"+s1+"/stop", "", "client-a")
	wantStatus(t, resp, b, http.StatusNoContent, "")

	_, evs = f.ask(t, s3, "client-c", `{"content":"third"}`)
	if m := doneMessage(t, evs[len(evs)-1]); m.State != StateComplete {
		t.Errorf("after the queue drained: %+v", m)
	}
	_, evs = f.ask(t, s1, "client-a", `{"content":"after a stop"}`)
	if r := f.ol.requests(); !strings.Contains(fmt.Sprint(r[len(r)-1].Messages), "Partial") {
		t.Errorf("a stopped answer should stay in the history")
	}
}

func TestQueueOrderAndHeartbeat(t *testing.T) {
	f := newFixture(t, nil)
	hold := make(chan struct{})
	f.ol.push(reply{content: []string{"One."}, hold: hold}, reply{content: []string{"Two."}}, reply{content: []string{"Three."}})
	a, b, c := f.newSession(t, "client-a"), f.newSession(t, "client-b"), f.newSession(t, "client-c")
	sa := f.open(t, http.MethodPost, "/api/v1/ask/sessions/"+a+"/messages", `{"content":"1"}`, "client-a", 0)
	sa.until(t, "token")
	sb := f.open(t, http.MethodPost, "/api/v1/ask/sessions/"+b+"/messages", `{"content":"2"}`, "client-b", 0)
	sb.next(t)
	sc := f.open(t, http.MethodPost, "/api/v1/ask/sessions/"+c+"/messages", `{"content":"3"}`, "client-c", 0)
	if e := sc.next(t); e.data["position"] != float64(2) || e.data["depth"] != float64(3) {
		t.Errorf("third in line: %s", e.raw)
	}
	if e := sb.next(t); e.typ != "queued" || e.data["position"] != float64(1) || e.data["depth"] != float64(3) {
		t.Errorf("second in line, re-announced: %s", e.raw)
	}
	time.Sleep(150 * time.Millisecond)
	sa.mu.Lock()
	pings := sa.pings
	sa.mu.Unlock()
	if pings == 0 {
		t.Error("no heartbeat while generating")
	}
	close(hold)
	if m := doneMessage(t, sa.rest(t)[0]); m.Content != "One." {
		t.Errorf("a: %+v", m)
	}
	evs := sb.rest(t)
	if types(evs) != "start,token,done" || doneMessage(t, evs[2]).Content != "Two." {
		t.Errorf("b: %s", types(evs))
	}
	evs = sc.rest(t)
	if types(evs) != "queued,start,token,done" || evs[0].data["position"] != float64(1) || doneMessage(t, evs[3]).Content != "Three." {
		t.Errorf("c: %s", types(evs))
	}
}

func TestReattach(t *testing.T) {
	f := newFixture(t, nil)
	hold := make(chan struct{})
	f.ol.push(reply{content: []string{"Hello "}, hold: hold})
	sid := f.newSession(t, "client-a")
	st := f.open(t, http.MethodPost, "/api/v1/ask/sessions/"+sid+"/messages", `{"content":"hi"}`, "client-a", 0)
	evs := st.until(t, "token")
	mid := evs[0].data["message_id"].(string)
	path := "/api/v1/ask/sessions/" + sid + "/messages/" + mid + "/events"

	again := f.open(t, http.MethodGet, path, "", "client-a", 1)
	if e := again.next(t); e.typ != "token" || e.id != 2 {
		t.Errorf("resumed at %s %d", e.typ, e.id)
	}
	fromStart := f.open(t, http.MethodGet, path, "", "client-a", 0)
	if e := fromStart.next(t); e.typ != "start" {
		t.Errorf("from the start: %s", e.typ)
	}
	resp, b := f.do(t, http.MethodGet, path, "", "client-b")
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")

	close(hold)
	final := st.rest(t)[0]
	if e := again.rest(t)[0]; e.id != final.id || e.typ != "done" {
		t.Errorf("resumed stream ended with %s %d, want done %d", e.typ, e.id, final.id)
	}
	fromStart.rest(t)

	after := f.open(t, http.MethodGet, path, "", "client-a", final.id-1)
	if e := after.rest(t); len(e) != 1 || e[0].id != final.id || doneMessage(t, e[0]).Content != "Hello " {
		t.Errorf("finished message: %s", types(e))
	}
	resp, b = f.do(t, http.MethodGet, path, "", "client-a")
	wantStatus(t, resp, b, http.StatusOK, "")

	s := f.session(t, sid, "client-a")
	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions/"+sid+"/messages/"+s.Messages[0].ID+"/events", "", "client-a")
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")
	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions/"+sid+"/messages/msg_nope/events", "", "client-a")
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")
}

func TestFailureRecoveryAndRateLimit(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.MessagesPerMinute = 2 })
	ctx := context.Background()
	sid := f.newSession(t, "client-a")
	f.ol.push(reply{status: http.StatusInternalServerError})
	_, evs := f.ask(t, sid, "client-a", `{"content":"hi"}`)
	if types(evs) != "start,error" {
		t.Fatalf("events: %s", types(evs))
	}
	p := evs[1].data["problem"].(map[string]any)
	if p["code"] != "section_unavailable" || !strings.Contains(p["detail"].(string), "model runner crashed") {
		t.Errorf("problem: %s", evs[1].raw)
	}
	s := f.session(t, sid, "client-a")
	if m := s.Messages[1]; m.State != StateFailed || m.Error["code"] != "section_unavailable" {
		t.Errorf("failed message: %+v", m)
	}
	mid := s.Messages[1].ID
	after := f.open(t, http.MethodGet, "/api/v1/ask/sessions/"+sid+"/messages/"+mid+"/events", "", "client-a", evs[1].id-1)
	if e := after.rest(t); e[0].typ != "error" {
		t.Errorf("re-attach to a failed answer: %s", types(e))
	}

	_, evs = f.ask(t, sid, "client-a", `{"content":"retry"}`)
	if doneMessage(t, evs[len(evs)-1]).State != StateComplete {
		t.Error("second answer")
	}
	resp, b := f.do(t, http.MethodPost, "/api/v1/ask/sessions/"+sid+"/messages", `{"content":"third"}`, "client-a")
	wantStatus(t, resp, b, http.StatusTooManyRequests, "rate_limited")
	if ra, _ := strconv.Atoi(resp.Header.Get("Retry-After")); ra < 1 || ra > 60 {
		t.Errorf("Retry-After %q", resp.Header.Get("Retry-After"))
	}

	// An answer left generating by a crash fails on the next start.
	now := time.Now().UTC()
	crashed := storedMessage{SessionID: sid, Message: Message{ID: ids.New(ids.Message), Role: "assistant",
		State: StateGenerating, CreatedAt: now, Citations: []Citation{}, ToolCalls: []ToolCall{}}}
	if err := f.db.Put(ctx, store.KindAskMessage, messageKey(sid, crashed.ID), &crashed); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.recover(ctx); err != nil {
		t.Fatal(err)
	}
	s = f.session(t, sid, "client-a")
	if m := s.Messages[len(s.Messages)-1]; m.ID != crashed.ID || m.State != StateFailed || m.Error["code"] != "internal" {
		t.Errorf("recovered: %+v", m)
	}
	st := f.open(t, http.MethodGet, "/api/v1/ask/sessions/"+sid+"/messages/"+crashed.ID+"/events", "", "client-a", 0)
	if e := st.rest(t); e[0].typ != "error" || e[0].id != 1 {
		t.Errorf("recovered events: %s", types(e))
	}
}

func TestDeleteWhileGeneratingAndClose(t *testing.T) {
	f := newFixture(t, nil)
	hold := make(chan struct{})
	defer close(hold)
	f.ol.push(reply{content: []string{"Working"}, hold: hold}, reply{content: []string{"Queued"}, hold: hold})
	a, b := f.newSession(t, "client-a"), f.newSession(t, "client-b")
	sa := f.open(t, http.MethodPost, "/api/v1/ask/sessions/"+a+"/messages", `{"content":"1"}`, "client-a", 0)
	sa.until(t, "token")
	sb := f.open(t, http.MethodPost, "/api/v1/ask/sessions/"+b+"/messages", `{"content":"2"}`, "client-b", 0)
	sb.next(t)

	resp, body := f.do(t, http.MethodDelete, "/api/v1/ask/sessions/"+a, "", "client-a")
	wantStatus(t, resp, body, http.StatusNoContent, "")
	if m := doneMessage(t, sa.rest(t)[0]); m.State != StateStopped {
		t.Errorf("deleted: %+v", m)
	}
	if n, _ := f.db.Count(context.Background(), store.KindAskMessage, "json_extract(data, '$.session_id') = ?", a); n != 0 {
		t.Errorf("%d messages left after delete", n)
	}
	if e := sb.until(t, "token"); e[len(e)-1].data["text"] != "Queued" {
		t.Errorf("next answer: %+v", e)
	}

	f.svc.Close()
	evs := sb.rest(t)
	if p, _ := evs[len(evs)-1].data["problem"].(map[string]any); p == nil || p["code"] != "section_unavailable" {
		t.Errorf("answer at shutdown: %s", evs[len(evs)-1].raw)
	}
	var m storedMessage
	if err := f.db.Get(context.Background(), store.KindAskMessage, messageKey(b, evs[0].data["message_id"].(string)), &m); err != nil || m.State != StateFailed {
		t.Errorf("saved at shutdown: %+v %v", m.State, err)
	}
}

func multipartBody(t *testing.T, filename, content string) (io.Reader, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	fw, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	fw.Write([]byte(content))
	w.Close()
	return &b, w.FormDataContentType()
}

func (f *fixture) upload(t *testing.T, sid, client, filename, content string) (*http.Response, []byte) {
	t.Helper()
	body, ct := multipartBody(t, filename, content)
	resp := f.request(t, context.Background(), http.MethodPost, "/api/v1/ask/sessions/"+sid+"/documents", body, ct, client, nil)
	return resp, f.contract.Check(t, "/api/v1", resp)
}

func (f *fixture) waitDoc(t *testing.T, id string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		d, err := f.docs.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if d.State == documents.StateReady {
			return
		}
		if d.State != documents.StateProcessing {
			t.Fatalf("document %s: %s", id, d.State)
		}
	}
	t.Fatalf("document %s still processing", id)
}

func TestSessionDocuments(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	sid := f.newSession(t, "client-a")
	docs := "/api/v1/ask/sessions/" + sid + "/documents"
	text := "Water purification. Boil drinking water for one minute to make it safe. Store it in clean containers."

	resp, b := f.upload(t, sid, "client-a", "water.txt", text)
	if m := wantStatus(t, resp, b, http.StatusForbidden, "uploads_disabled"); m["reason"] != "disabled" {
		t.Errorf("disabled: %s", b)
	}
	f.patch(t, `{"allow_uploads":true}`)
	_, b = f.do(t, http.MethodGet, "/api/v1/ask", "", "")
	if info := decode[Info](t, b); !info.Uploads.Allowed || info.Uploads.Reason != nil {
		t.Errorf("uploads: %+v", info.Uploads)
	}
	resp, b = f.upload(t, sid, "client-b", "water.txt", text)
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")
	resp, b = f.upload(t, sid, "client-a", "water.txt", text)
	wantStatus(t, resp, b, http.StatusCreated, "")
	docID := decode[map[string]any](t, b)["id"].(string)
	f.waitDoc(t, docID)

	resp, b = f.do(t, http.MethodGet, docs, "", "client-a")
	wantStatus(t, resp, b, http.StatusOK, "")
	if !strings.Contains(string(b), docID) {
		t.Errorf("list: %s", b)
	}
	resp, b = f.do(t, http.MethodGet, docs, "", "client-b")
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")
	resp, b = f.do(t, http.MethodGet, docs+"/"+docID, "", "client-a")
	wantStatus(t, resp, b, http.StatusOK, "")
	resp = f.request(t, ctx, http.MethodGet, docs+"/"+docID+"/content", nil, "", "client-a", nil)
	if got, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || string(got) != text {
		t.Errorf("content %d: %s", resp.StatusCode, got)
	}
	resp, b = f.do(t, http.MethodGet, docs+"/"+docID+"/content", "", "client-b")
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")

	f.ol.push(
		reply{calls: []ollamaapi.ToolCall{call(ToolSearchMyDocs, map[string]any{"query": "boil water"})}},
		reply{content: []string{"Boil it for one minute [1]."}},
	)
	_, evs := f.ask(t, sid, "client-a", `{"content":"How long do I boil water?"}`)
	if got := types(evs); got != "start,tool_call,tool_result,citation,token,done" {
		t.Fatalf("events: %s", got)
	}
	c := evs[3].data["citation"].(map[string]any)
	if c["kind"] != "document" || c["document_id"] != docID || c["source_title"] != "water.txt" ||
		!strings.HasPrefix(c["url"].(string), docs+"/"+docID+"/content") {
		t.Errorf("document citation: %s", evs[3].raw)
	}
	if got := strings.Join(toolNames(f.ol.requests()[0]), ","); !strings.Contains(got, ToolSearchMyDocs) {
		t.Errorf("search_my_docs not offered: %s", got)
	}
	if last := f.ol.requests()[1].Messages; !strings.Contains(last[len(last)-1].Content, "Boil drinking water for one minute") {
		t.Errorf("passage for the model: %s", last[len(last)-1].Content)
	}
	if s := f.session(t, sid, "client-a"); s.Documents == nil || !strings.Contains(fmt.Sprint(s.Documents), docID) {
		t.Errorf("session documents: %+v", s.Documents)
	}

	other := f.newSession(t, "client-a")
	f.ol.push(reply{content: []string{"ok"}})
	f.ask(t, other, "client-a", `{"content":"hi"}`)
	if got := strings.Join(toolNames(f.ol.requests()[2]), ","); strings.Contains(got, ToolSearchMyDocs) {
		t.Errorf("search_my_docs offered in a session without documents: %s", got)
	}

	resp, b = f.do(t, http.MethodDelete, "/api/v1/ask/sessions/"+sid, "", "client-a")
	wantStatus(t, resp, b, http.StatusNoContent, "")
	if _, err := f.docs.Get(ctx, docID); err == nil {
		t.Error("session document survived the session")
	}
}

func TestSweep(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	f.patch(t, `{"allow_uploads":true}`)
	old := f.newSession(t, "client-a")
	f.ask(t, old, "client-a", `{"content":"hi"}`)
	resp, b := f.upload(t, old, "client-a", "notes.md", "# Notes\nSome notes about the generator.")
	wantStatus(t, resp, b, http.StatusCreated, "")
	docID := decode[map[string]any](t, b)["id"].(string)
	f.waitDoc(t, docID)

	f.mu.Lock()
	f.offset = 20 * 24 * time.Hour
	f.mu.Unlock()
	recent := f.newSession(t, "client-a")
	if n, err := f.svc.Sweep(ctx); err != nil || n != 0 {
		t.Fatalf("early sweep: %d %v", n, err)
	}
	f.mu.Lock()
	f.offset = 31 * 24 * time.Hour
	f.mu.Unlock()
	if n, err := f.svc.Sweep(ctx); err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	resp, b = f.do(t, http.MethodGet, "/api/v1/ask/sessions/"+old, "", "client-a")
	wantStatus(t, resp, b, http.StatusNotFound, "not_found")
	f.session(t, recent, "client-a")
	if n, _ := f.db.Count(ctx, store.KindAskMessage, ""); n != 0 {
		t.Errorf("%d messages left", n)
	}
	if _, err := f.docs.Get(ctx, docID); err == nil {
		t.Error("document of an expired session survived")
	}
	f.patch(t, `{"session_retention_days":5}`)
	if n, _ := f.svc.Sweep(ctx); n != 1 {
		t.Errorf("shorter retention swept %d", n)
	}
}

func TestPlaceCitations(t *testing.T) {
	addrID := "18f2baa8a10c4b2a0345c3e1b2d4f6a7"
	places := &fakePlaces{places: []Place{
		{ID: placeID, Kind: "place", Name: "Montreal General Hospital", Category: "hospital",
			Location: Location{Lat: 45.4968, Lon: -73.5885}},
		{ID: addrID, Kind: "address", Address: "1650 Cedar Ave & Pine, Montréal", Location: Location{Lat: 45.5, Lon: -73.6}},
		{ID: "x", Kind: "place", Name: "Override", URL: "/#/maps?bbox=1,2,3,4&label=Here", Location: Location{Lat: 1, Lon: 2}},
	}}
	s := &Service{opts: Options{Places: places}}
	res, err := s.searchPlaces(context.Background(), map[string]any{"query": "hospital"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/#/maps?place=" + placeID,
		"/#/maps?lat=45.5&lon=-73.6&zoom=18&label=1650%20Cedar%20Ave%20%26%20Pine%2C%20Montr%C3%A9al",
		"/#/maps?bbox=1,2,3,4&label=Here",
	}
	contract := apitest.Portal(t)
	for i, c := range res.sources {
		if c.URL != want[i] {
			t.Errorf("%s url = %s, want %s", c.Kind, c.URL, want[i])
		}
		c.N = i + 1
		if err := contract.ValidateValue("Citation", c); err != nil {
			t.Errorf("%s: %v", c.Kind, err)
		}
	}
	if res.sources[1].Kind != "address" || *res.sources[1].PlaceID != addrID {
		t.Errorf("address citation: %+v", res.sources[1])
	}
}

func TestCitations(t *testing.T) {
	var cs citations
	lib := func(u, title string) Citation {
		return Citation{Kind: "library", Title: title, URL: u, BookID: strPtr("book")}
	}
	a, isNew := cs.add(lib("/library/content/book/A/X", "X"))
	if a.N != 1 || !isNew {
		t.Fatal(a)
	}
	if b, isNew := cs.add(lib("/library/content/book/A/X#Section", "X, Section")); b.N != 1 || isNew {
		t.Errorf("same article, other anchor: %+v", b)
	}
	cs.add(lib("/library/content/book/A/Y", "Y"))
	cs.add(Citation{Kind: "place", Title: "P", URL: "/p", PlaceID: strPtr(placeID)})
	if got := cs.used("See [3] and [1]."); len(got) != 2 || got[0].N != 1 || got[1].N != 3 {
		t.Errorf("used: %+v", got)
	}
	if got := cs.used("No marks."); len(got) != 3 {
		t.Errorf("unreferenced answers keep every source: %d", len(got))
	}
	if b, p, ok := articleFromURL("/library/content/wikipedia_en/A/Water_purification?x=1"); !ok || b != "wikipedia_en" || p != "A/Water_purification" {
		t.Errorf("articleFromURL: %s %s %v", b, p, ok)
	}
	if b, p, ok := articleFromURL("/#/library/read?url=%2Flibrary%2Fcontent%2Fwikipedia_en%2FA%2FWater_purification&title=Water"); !ok ||
		b != "wikipedia_en" || p != "A/Water_purification" {
		t.Errorf("articleFromURL(reader route): %s %s %v", b, p, ok)
	}
	if got := libraryURL("book", "A/Café au lait"); got != "/library/content/book/A/Caf%C3%A9%20au%20lait" {
		t.Errorf("libraryURL: %s", got)
	}
	if got := history([]storedMessage{
		{Message: Message{Role: "user", Content: "q1", State: StateComplete}},
		{Message: Message{Role: "assistant", Content: "a1 [1].", State: StateComplete}},
		{Message: Message{Role: "user", Content: "q2", State: StateComplete}},
		{Message: Message{Role: "assistant", Content: "", State: StateFailed}},
		{Message: Message{Role: "user", Content: strings.Repeat("x", 56), State: StateComplete}},
	}, 60); len(got) != 2 || got[0].Content != "q2" {
		t.Errorf("history budget: %+v", got)
	}
}

// The daemon starts Ask from its boot goroutine and Stop can arrive at any moment, so Start and Close must be safe to
// run together, and a Start that loses the race must start nothing.
func TestStartAndCloseCanRace(t *testing.T) {
	for i := 0; i < 200; i++ {
		f := newFixture(t, nil)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = f.svc.Start(context.Background()) }()
		go func() { defer wg.Done(); f.svc.Close() }()
		wg.Wait()
		f.svc.Close() // a second Close is fine, and waits for anything Start did get going
	}
}
