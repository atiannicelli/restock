package documents

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ollamaapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// fakeEmbedder maps words to a few concept dimensions so tests can tell semantic from keyword matches.
type fakeEmbedder struct {
	mu    sync.Mutex
	calls int
	fail  bool
}

var concepts = []map[string]bool{
	{"water": true, "drinking": true, "supply": true},
	{"purify": true, "purification": true, "disinfect": true, "boil": true, "safe": true},
	{"shelter": true, "cabin": true, "tent": true, "logs": true},
}

func (f *fakeEmbedder) Embed(_ context.Context, _ string, in []string) ([][]float32, error) {
	f.mu.Lock()
	f.calls++
	fail := f.fail
	f.mu.Unlock()
	if fail {
		return nil, fmt.Errorf("embedding model not loaded")
	}
	out := make([][]float32, len(in))
	for i, s := range in {
		v := make([]float32, len(concepts)+1)
		v[len(concepts)] = 0.01
		for _, w := range queryTerms(s) {
			for d, c := range concepts {
				if c[w] {
					v[d]++
				}
			}
		}
		out[i] = v
	}
	return out, nil
}

func (f *fakeEmbedder) setFail(v bool) {
	f.mu.Lock()
	f.fail = v
	f.mu.Unlock()
}

func (f *fakeEmbedder) Chat(context.Context, ollamaapi.ChatRequest, func(ollamaapi.ChatChunk) error) error {
	return fmt.Errorf("not a chat model")
}
func (f *fakeEmbedder) Models(context.Context) ([]ollamaapi.ModelInfo, error)     { return nil, nil }
func (f *fakeEmbedder) Running(context.Context) ([]ollamaapi.RunningModel, error) { return nil, nil }

type fixture struct {
	svc  *Service
	db   *store.DB
	emb  *fakeEmbedder
	dir  string
	cfg  Config
	mu   sync.Mutex
	srv  *httptest.Server
	opts Options
}

func (f *fixture) setConfig(fn func(*Config)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.cfg)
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
	f := &fixture{db: db, emb: &fakeEmbedder{}, dir: dir}
	f.cfg = Config{AllowUploads: true, UploadMaxBytes: 1 << 20, UploadsPerSession: 5, EmbeddingModel: "nomic-embed-text:latest"}
	opts := Options{
		DB: db, Dir: dir, Chatter: f.emb,
		Config: func(context.Context) Config {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.cfg
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mod != nil {
		mod(&opts)
	}
	f.opts = opts
	svc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); svc.Close() })
	svc.Start(ctx)

	mux := http.NewServeMux()
	svc.MountPortal(mux, "/api/v1")
	svc.MountAdmin(mux, "/v1")
	client := func(r *http.Request) string {
		c, err := r.Cookie("harbor_client")
		if err != nil {
			return ""
		}
		return c.Value
	}
	mux.HandleFunc("GET /api/v1/ask/sessions/{session_id}/documents", func(w http.ResponseWriter, r *http.Request) {
		svc.ServeSessionList(w, r, r.PathValue("session_id"))
	})
	mux.HandleFunc("POST /api/v1/ask/sessions/{session_id}/documents", func(w http.ResponseWriter, r *http.Request) {
		svc.ServeSessionUpload(w, r, client(r), r.PathValue("session_id"))
	})
	mux.HandleFunc("GET /api/v1/ask/sessions/{session_id}/documents/{document_id}", func(w http.ResponseWriter, r *http.Request) {
		svc.ServeSessionGet(w, r, r.PathValue("session_id"), r.PathValue("document_id"))
	})
	mux.HandleFunc("DELETE /api/v1/ask/sessions/{session_id}/documents/{document_id}", func(w http.ResponseWriter, r *http.Request) {
		svc.ServeSessionDelete(w, r, r.PathValue("session_id"), r.PathValue("document_id"))
	})
	mux.HandleFunc("GET /api/v1/ask/sessions/{session_id}/documents/{document_id}/content", func(w http.ResponseWriter, r *http.Request) {
		svc.ServeSessionContent(w, r, r.PathValue("session_id"), r.PathValue("document_id"))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func multipartBody(t *testing.T, filename string, content []byte, title string) (io.Reader, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if filename != "" {
		fw, err := w.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		fw.Write(content)
	}
	if title != "" {
		w.WriteField("title", title)
	}
	w.Close()
	return &b, w.FormDataContentType()
}

func (f *fixture) do(t *testing.T, method, path string, body io.Reader, contentType, clientID string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, f.srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if clientID != "" {
		req.AddCookie(&http.Cookie{Name: "harbor_client", Value: clientID})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (f *fixture) upload(t *testing.T, path, filename string, content []byte, title, clientID string) *http.Response {
	t.Helper()
	body, ct := multipartBody(t, filename, content, title)
	return f.do(t, http.MethodPost, path, body, ct, clientID)
}

func decode[T any](t *testing.T, b []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return v
}

func (f *fixture) wait(t *testing.T, id string) *Document {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		d, err := f.svc.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if d.State != StateProcessing {
			return d
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("document %s still processing", id)
	return nil
}

func problemCode(t *testing.T, b []byte) (string, map[string]any) {
	t.Helper()
	m := decode[map[string]any](t, b)
	code, _ := m["code"].(string)
	return code, m
}

func TestNormalizeText(t *testing.T) {
	got := normalizeText("\uFEFFline one  \r\nline two\r\n\r\n\r\n\r\nnext\x00 para\n")
	want := "line one\nline two\n\nnext para"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestExtractPlainFormats(t *testing.T) {
	f := newFixture(t, nil)
	for name, body := range map[string]string{
		"notes.txt": "First line\r\nSecond line",
		"notes.md":  "# Heading\r\n\r\nSome *markdown* text",
		"data.csv":  "name,qty\r\nrice,10\r\nbeans,5",
	} {
		p := filepath.Join(f.dir, name)
		os.WriteFile(p, []byte(body), 0o600)
		ex, err := f.svc.extract(context.Background(), p, mediaTypeFor(name, ""))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(ex.Pages) != 1 || strings.Contains(ex.Pages[0].Text, "\r") || ex.Pages[0].Page != 0 {
			t.Fatalf("%s: %+v", name, ex)
		}
	}
}

func TestExtractHTML(t *testing.T) {
	title, text, err := extractHTML(strings.NewReader(`<!doctype html><html><head><title> First   Aid </title>
		<style>p{color:red}</style><script>alert("x")</script></head>
		<body><h1>Burns</h1><p>Cool the burn
		under running water.</p><noscript>enable js</noscript><ul><li>One</li><li>Two</li></ul>
		<p>Line<br>break</p><table><tr><td>a</td><td>b</td></tr></table></body></html>`))
	if err != nil {
		t.Fatal(err)
	}
	if title != "First Aid" {
		t.Errorf("title %q", title)
	}
	for _, bad := range []string{"alert", "color:red", "enable js"} {
		if strings.Contains(text, bad) {
			t.Errorf("text contains %q: %q", bad, text)
		}
	}
	for _, want := range []string{"Burns\n\nCool the burn under running water.", "One\n\nTwo", "Line\nbreak"} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q: %q", want, text)
		}
	}
}

func TestExtractPDF(t *testing.T) {
	ex, err := extractPDF("testdata/tiny.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if ex.NumPages != 2 || len(ex.Pages) != 2 || ex.Title != "Field Notes" {
		t.Fatalf("got %+v", ex)
	}
	if ex.Pages[0].Page != 1 || !strings.Contains(ex.Pages[0].Text, "Boil water for one minute") {
		t.Errorf("page 1: %+v", ex.Pages[0])
	}
	if ex.Pages[1].Page != 2 || !strings.Contains(ex.Pages[1].Text, "Insulate the floor") {
		t.Errorf("page 2: %+v", ex.Pages[1])
	}
	f := newFixture(t, nil)
	p := filepath.Join(f.dir, "bad.pdf")
	os.WriteFile(p, []byte("%PDF-1.4\nnot really a pdf"), 0o600)
	if _, err := extractPDF(p); err == nil {
		t.Error("broken PDF extracted")
	}
}

func writeDOCX(t *testing.T, path string, paras ...string) {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("[Content_Types].xml")
	io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`)
	w, _ = z.Create("_rels/.rels")
	io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`)
	w, _ = z.Create("word/document.xml")
	io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	for _, p := range paras {
		fmt.Fprintf(w, `<w:p><w:r><w:t>%s</w:t></w:r></w:p>`, p)
	}
	io.WriteString(w, `</w:body></w:document>`)
	z.Close()
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestExtractDOCXAndRTF(t *testing.T) {
	f := newFixture(t, nil)
	p := filepath.Join(f.dir, "plan.docx")
	writeDOCX(t, p, "Emergency plan", "Meet at the school gate.")
	text, err := extractDOCX(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := normalizeText(text); got != "Emergency plan\n\nMeet at the school gate." {
		t.Fatalf("native docx: %q", got)
	}
	ex, err := f.svc.extract(context.Background(), p, mediaDOCX)
	if err != nil || !strings.Contains(ex.Pages[0].Text, "Meet at the school gate.") {
		t.Fatalf("docx: %+v %v", ex, err)
	}
	if _, err := os.Stat(f.svc.opts.Textutil); err != nil {
		t.Skip("textutil not available")
	}
	rp := filepath.Join(f.dir, "note.rtf")
	os.WriteFile(rp, []byte(`{\rtf1\ansi{\fonttbl\f0\fswiss Helvetica;}\f0\pard Keep the radio charged.\par}`), 0o600)
	ex, err = f.svc.extract(context.Background(), rp, mediaRTF)
	if err != nil || !strings.Contains(ex.Pages[0].Text, "Keep the radio charged.") {
		t.Fatalf("rtf: %+v %v", ex, err)
	}
}

func words(n int, prefix string) string {
	w := make([]string, n)
	for i := range w {
		w[i] = fmt.Sprintf("%s%d", prefix, i)
	}
	return strings.Join(w, " ")
}

func TestChunking(t *testing.T) {
	var paras []string
	for i := range 40 {
		paras = append(paras, words(60, fmt.Sprintf("p%dw", i))+".")
	}
	pages := []pageText{{Page: 1, Text: strings.Join(paras[:20], "\n\n")}, {Page: 2, Text: strings.Join(paras[20:], "\n\n")}}
	chunks := chunkPages(pages, chunkTokens, overlapTokens)
	if len(chunks) < 3 {
		t.Fatalf("got %d chunks", len(chunks))
	}
	for i, c := range chunks {
		if n := estimateTokens(c.Text); n > chunkTokens+2 {
			t.Errorf("chunk %d has %d tokens", i, n)
		}
		if i > 0 && chunks[i-1].Page != c.Page && !strings.HasPrefix(c.Text, "p20w0 ") {
			t.Errorf("chunk %d starts page %d with %q", i, c.Page, c.Text[:10])
		}
		if i > 0 && chunks[i-1].Page == c.Page {
			prev := strings.Fields(chunks[i-1].Text)
			first := strings.Fields(c.Text)[0]
			if !strings.Contains(strings.Join(prev[len(prev)/2:], " "), first) {
				t.Errorf("chunk %d doesn't overlap the previous one (starts with %q)", i, first)
			}
		}
	}
	if chunks[0].Page != 1 || chunks[len(chunks)-1].Page != 2 {
		t.Errorf("pages %d..%d", chunks[0].Page, chunks[len(chunks)-1].Page)
	}
	all := strings.Join(func() []string {
		var s []string
		for _, c := range chunks {
			s = append(s, c.Text)
		}
		return s
	}(), " ")
	for _, p := range paras {
		for _, w := range strings.Fields(p) {
			if !strings.Contains(all, w) {
				t.Fatalf("word %q lost", w)
			}
		}
	}

	// One huge paragraph is split at sentences, a huge sentence at words, and a huge word by characters.
	var sents []string
	for i := range 30 {
		sents = append(sents, words(40, fmt.Sprintf("s%dw", i))+".")
	}
	huge := strings.Join(sents, " ") + "\n\n" + words(1500, "x") + "\n\n" + strings.Repeat("z", 10000)
	chunks = chunkPages([]pageText{{Text: huge}}, chunkTokens, overlapTokens)
	for i, c := range chunks {
		if n := estimateTokens(c.Text); n > chunkTokens+2 {
			t.Errorf("huge: chunk %d has %d tokens", i, n)
		}
	}
	if !strings.HasPrefix(chunks[1].Text, "s") || !strings.HasSuffix(strings.Fields(chunks[0].Text)[len(strings.Fields(chunks[0].Text))-1], ".") {
		t.Errorf("sentence split not at a sentence end: %q", chunks[0].Text[len(chunks[0].Text)-20:])
	}
	z := 0
	for _, c := range chunks {
		z += strings.Count(c.Text, "z")
	}
	if z < 10000 {
		t.Errorf("long word lost characters: %d", z)
	}

	// Lines without blank lines between them (CSV) keep their line breaks.
	var rows []string
	for i := range 400 {
		rows = append(rows, fmt.Sprintf("item%d,%d,shelf %d", i, i*3, i%7))
	}
	chunks = chunkPages([]pageText{{Text: strings.Join(rows, "\n")}}, chunkTokens, overlapTokens)
	if len(chunks) < 2 || !strings.Contains(chunks[0].Text, "item0,0,shelf 0\nitem1,3,shelf 1") {
		t.Errorf("csv chunks: %d %q", len(chunks), chunks[0].Text[:40])
	}
	if got := chunkPages([]pageText{{Text: "  \n\n "}}, chunkTokens, overlapTokens); len(got) != 0 {
		t.Errorf("blank text made %d chunks", len(got))
	}
}

func (f *fixture) addLibrary(t *testing.T, filename, text string) string {
	t.Helper()
	resp := f.upload(t, "/v1/documents", filename, []byte(text), "", "")
	body := apitest.Admin(t).Check(t, "/v1", resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload %s: %d %s", filename, resp.StatusCode, body)
	}
	d := decode[AdminDocument](t, body)
	if got := f.wait(t, d.ID); got.State != StateReady {
		t.Fatalf("%s: %+v", filename, got)
	}
	return d.ID
}

func TestHybridSearch(t *testing.T) {
	f := newFixture(t, nil)
	a := f.addLibrary(t, "bleach.txt", "Disinfect your drinking supply with eight drops of bleach per gallon.")
	b := f.addLibrary(t, "hike.txt", "Water is heavy to carry on a long hike.")
	c := f.addLibrary(t, "cabin.txt", "Build a cabin shelter from logs.")
	ctx := context.Background()

	hits, err := f.svc.Search(ctx, "", "purify water", 3)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range hits {
		got = append(got, h.DocumentID)
	}
	if len(got) != 3 || got[0] != b || got[1] != a || got[2] != c {
		t.Fatalf("hybrid order %v, want [%s %s %s]", got, b, a, c)
	}
	if hits[0].Snippet == "" || hits[1].Snippet == "" || !strings.HasPrefix(hits[1].URL, "/api/v1/documents/"+a) {
		t.Errorf("hits %+v", hits)
	}

	// Without an embedding model only keyword matches come back.
	f.setConfig(func(c *Config) { c.EmbeddingModel = "" })
	hits, _ = f.svc.Search(ctx, "", "purify water", 3)
	if len(hits) != 1 || hits[0].DocumentID != b {
		t.Fatalf("keyword only: %+v", hits)
	}
	// A failing embedder falls back to keywords too.
	f.setConfig(func(c *Config) { c.EmbeddingModel = "nomic-embed-text:latest" })
	f.emb.setFail(true)
	hits, _ = f.svc.Search(ctx, "", "purify water", 3)
	if len(hits) != 1 || hits[0].DocumentID != b {
		t.Fatalf("embedder down: %+v", hits)
	}
	f.emb.setFail(false)

	// Session documents are only searched within their session.
	resp := f.upload(t, "/api/v1/ask/sessions/ses_01JDX0000000000000000000AA/documents", "boil.md", []byte("Boil it for a minute to purify."), "", "c1")
	body := apitest.Portal(t).Check(t, "/api/v1", resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	sd := decode[PortalDocument](t, body)
	f.wait(t, sd.ID)
	hits, _ = f.svc.Search(ctx, "ses_01JDX0000000000000000000AA", "boil", 5)
	if len(hits) == 0 || hits[0].DocumentID != sd.ID || hits[0].SessionID != "ses_01JDX0000000000000000000AA" {
		t.Fatalf("session search: %+v", hits)
	}
	for _, sid := range []string{"", "ses_01JDX0000000000000000000BB"} {
		hits, _ = f.svc.Search(ctx, sid, "boil", 5)
		for _, h := range hits {
			if h.DocumentID == sd.ID {
				t.Fatalf("session %q sees another session's document", sid)
			}
		}
	}
	if !f.svc.HasDocuments(ctx, "") {
		t.Error("HasDocuments false with library documents")
	}

	kh, total, err := f.svc.KeywordSearch(ctx, "water", 10)
	if err != nil || total != 1 || len(kh) != 1 || kh[0].DocumentID != b {
		t.Fatalf("keyword search %+v %d %v", kh, total, err)
	}
	if err := apitest.Portal(t).ValidateValue("DocumentHit", kh[0]); err != nil {
		t.Error(err)
	}
	if kh, total, _ = f.svc.KeywordSearch(ctx, "boil", 10); total != 0 || len(kh) != 0 {
		t.Errorf("keyword search sees session documents: %+v", kh)
	}
}

func TestPDFDocumentPages(t *testing.T) {
	f := newFixture(t, nil)
	pdf, err := os.ReadFile("testdata/tiny.pdf")
	if err != nil {
		t.Fatal(err)
	}
	id := f.addLibrary(t, "field-notes.pdf", string(pdf))
	d, _ := f.svc.Get(context.Background(), id)
	if d.Pages == nil || *d.Pages != 2 || d.Title != "Field Notes" || d.MediaType != "application/pdf" {
		t.Fatalf("%+v", d)
	}
	kh, _, _ := f.svc.KeywordSearch(context.Background(), "insulate floor", 5)
	if len(kh) != 1 || kh[0].Page == nil || *kh[0].Page != 2 || !strings.HasSuffix(kh[0].URL, "/content#page=2") {
		t.Fatalf("%+v", kh)
	}
}

func TestPortalUploadLimits(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.UploadsPerHour = 9 })
	c := apitest.Portal(t)
	path := "/api/v1/ask/sessions/ses_01JDX0000000000000000000AA/documents"
	expect := func(resp *http.Response, status int, code string) map[string]any {
		t.Helper()
		body := c.Check(t, "/api/v1", resp)
		if resp.StatusCode != status {
			t.Fatalf("status %d, want %d: %s", resp.StatusCode, status, body)
		}
		if code == "" {
			return nil
		}
		got, m := problemCode(t, body)
		if got != code {
			t.Fatalf("code %q, want %q", got, code)
		}
		return m
	}

	f.setConfig(func(c *Config) { c.AllowUploads = false })
	m := expect(f.upload(t, path, "a.txt", []byte("hi"), "", "c1"), 403, "uploads_disabled")
	if m["reason"] != "disabled" {
		t.Errorf("reason %v", m["reason"])
	}
	f.setConfig(func(c *Config) { c.AllowUploads, c.EmbeddingModel = true, "" })
	m = expect(f.upload(t, path, "a.txt", []byte("hi"), "", "c1"), 403, "uploads_disabled")
	if m["reason"] != "no_embedding_model" {
		t.Errorf("reason %v", m["reason"])
	}
	f.setConfig(func(c *Config) { c.EmbeddingModel, c.UploadMaxBytes, c.UploadsPerSession = "nomic-embed-text", 1000, 2 })

	expect(f.upload(t, path, "big.txt", bytes.Repeat([]byte("a "), 600), "", "c1"), 413, "file_too_large")
	expect(f.upload(t, path, "tool.exe", []byte("MZ"), "", "c1"), 415, "unsupported_media_type")
	expect(f.upload(t, path, "fake.pdf", []byte("hello"), "", "c1"), 415, "unsupported_media_type")
	expect(f.do(t, http.MethodPost, path, strings.NewReader(`{}`), "application/json", "c1"), 415, "unsupported_media_type")
	expect(f.upload(t, path, "", nil, "only a title", "c1"), 422, "invalid_params")
	expect(f.upload(t, path, "a.txt", []byte("hi"), strings.Repeat("t", 201), "c1"), 422, "invalid_params")
	if entries, _ := os.ReadDir(f.dir); len(entries) != 0 {
		t.Errorf("refused uploads left files: %v", entries)
	}

	expect(f.upload(t, path, "one.txt", []byte("first"), "First", "c1"), 201, "")
	expect(f.upload(t, path, "two.txt", []byte("second"), "", "c1"), 201, "")
	expect(f.upload(t, path, "three.txt", []byte("third"), "", "c1"), 409, "document_limit")

	resp := f.upload(t, path, "x.txt", []byte("x"), "", "c1")
	expect(resp, 429, "rate_limited")
	if resp.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	// Another client has its own budget.
	expect(f.upload(t, "/api/v1/ask/sessions/ses_01JDX0000000000000000000BB/documents", "y.txt", []byte("y"), "", "c2"), 201, "")
}

func TestSessionDocumentOwnership(t *testing.T) {
	f := newFixture(t, nil)
	c := apitest.Portal(t)
	sa, sb := "ses_01JDX0000000000000000000AA", "ses_01JDX0000000000000000000BB"
	resp := f.upload(t, "/api/v1/ask/sessions/"+sa+"/documents", "Plan_B.html", []byte("<title>Our plan</title><p>Meet at the bridge.</p><script>x()</script>"), "", "c1")
	body := c.Check(t, "/api/v1", resp)
	d := decode[PortalDocument](t, body)
	if d.Scope != ScopeSession || d.SessionID == nil || *d.SessionID != sa || d.State != StateProcessing ||
		d.Title != "Plan B" || d.URL != "/api/v1/ask/sessions/"+sa+"/documents/"+d.ID+"/content" {
		t.Fatalf("%+v", d)
	}
	done := f.wait(t, d.ID)
	if done.State != StateReady || done.Title != "Our plan" || done.Chunks != 1 {
		t.Fatalf("%+v", done)
	}

	resp = f.do(t, "GET", "/api/v1/ask/sessions/"+sa+"/documents", nil, "", "c1")
	body = c.Check(t, "/api/v1", resp)
	if list := decode[map[string][]PortalDocument](t, body)["documents"]; len(list) != 1 || list[0].State != StateReady {
		t.Fatalf("%s", body)
	}
	resp = f.do(t, "GET", "/api/v1/ask/sessions/"+sa+"/documents/"+d.ID+"/content", nil, "", "c1")
	content, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(content), "Meet at the bridge.") ||
		resp.Header.Get("Content-Type") != "text/html" || resp.Header.Get("Content-Security-Policy") != "sandbox" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("Content-Disposition") != `inline; filename=Plan_B.html` {
		t.Fatalf("content: %d %v", resp.StatusCode, resp.Header)
	}

	for _, p := range []string{
		"/api/v1/ask/sessions/" + sb + "/documents/" + d.ID,
		"/api/v1/ask/sessions/" + sb + "/documents/" + d.ID + "/content",
		"/api/v1/documents/" + d.ID,
		"/api/v1/documents/" + d.ID + "/content",
		"/api/v1/documents/doc_nope",
	} {
		resp := f.do(t, "GET", p, nil, "", "c1")
		c.Check(t, "/api/v1", resp)
		if resp.StatusCode != 404 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	resp = f.do(t, "DELETE", "/api/v1/ask/sessions/"+sb+"/documents/"+d.ID, nil, "", "c1")
	if c.Check(t, "/api/v1", resp); resp.StatusCode != 404 {
		t.Errorf("delete from other session: %d", resp.StatusCode)
	}
	resp = f.do(t, "DELETE", "/api/v1/ask/sessions/"+sa+"/documents/"+d.ID, nil, "", "c1")
	if c.Check(t, "/api/v1", resp); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(f.dir, d.ID)); !os.IsNotExist(err) {
		t.Error("files left after delete")
	}
	if f.svc.HasDocuments(context.Background(), sa) {
		t.Error("chunks left after delete")
	}
}

func TestAdminAndPortalLibraryRoutes(t *testing.T) {
	f := newFixture(t, nil)
	admin, portal := apitest.Admin(t), apitest.Portal(t)

	f.setConfig(func(c *Config) { c.EmbeddingModel = "" })
	resp := f.upload(t, "/v1/documents", "a.txt", []byte("x"), "", "")
	body := admin.Check(t, "/v1", resp)
	if code, _ := problemCode(t, body); resp.StatusCode != 409 || code != "embedding_model_missing" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	f.setConfig(func(c *Config) { c.EmbeddingModel = "nomic-embed-text" })

	zebra := f.addLibrary(t, "zebra.md", "# Zebras\n\nStriped.")
	apple := f.addLibrary(t, "apple.txt", "Apples keep for months in a cool cellar.")
	resp = f.upload(t, "/v1/documents", "scan.pdf", []byte("%PDF-1.4\n% nothing here\n"), "Scanned", "")
	failed := decode[AdminDocument](t, admin.Check(t, "/v1", resp))
	if got := f.wait(t, failed.ID); got.State != StateFailed || got.Error == nil {
		t.Fatalf("%+v", got)
	}

	resp = f.do(t, "GET", "/v1/documents", nil, "", "")
	list := decode[map[string][]AdminDocument](t, admin.Check(t, "/v1", resp))["documents"]
	if len(list) != 3 || list[0].ID != failed.ID || list[0].State != StateFailed || list[2].ID != zebra || list[2].Chunks != 1 {
		t.Fatalf("admin list %+v", list)
	}
	resp = f.do(t, "GET", "/v1/documents/"+apple, nil, "", "")
	if got := decode[AdminDocument](t, admin.Check(t, "/v1", resp)); got.Title != "apple" || got.State != StateReady {
		t.Fatalf("%+v", got)
	}

	resp = f.do(t, "GET", "/api/v1/documents", nil, "", "")
	pl := decode[map[string][]PortalDocument](t, portal.Check(t, "/api/v1", resp))["documents"]
	if len(pl) != 2 || pl[0].ID != apple || pl[1].ID != zebra || pl[0].URL != "/api/v1/documents/"+apple+"/content" {
		t.Fatalf("portal list %+v", pl)
	}
	resp = f.do(t, "GET", "/api/v1/documents?q=ZEB", nil, "", "")
	if pl = decode[map[string][]PortalDocument](t, portal.Check(t, "/api/v1", resp))["documents"]; len(pl) != 1 || pl[0].ID != zebra {
		t.Fatalf("q filter %+v", pl)
	}
	resp = f.do(t, "GET", "/api/v1/documents?q="+strings.Repeat("q", 201), nil, "", "")
	if portal.Check(t, "/api/v1", resp); resp.StatusCode != 422 {
		t.Errorf("long q: %d", resp.StatusCode)
	}
	resp = f.do(t, "GET", "/api/v1/documents/"+apple, nil, "", "")
	if got := decode[PortalDocument](t, portal.Check(t, "/api/v1", resp)); got.ID != apple || got.SessionID != nil {
		t.Fatalf("%+v", got)
	}
	resp = f.do(t, "GET", "/api/v1/documents/"+apple+"/content", nil, "", "")
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || string(b) != "Apples keep for months in a cool cellar." ||
		resp.Header.Get("Content-Type") != "text/plain" || resp.Header.Get("Content-Security-Policy") != "" {
		t.Fatalf("content %d %v", resp.StatusCode, resp.Header)
	}

	resp = f.do(t, "DELETE", "/v1/documents/"+apple, nil, "", "")
	if admin.Check(t, "/v1", resp); resp.StatusCode != 204 {
		t.Fatalf("delete %d", resp.StatusCode)
	}
	for _, p := range []string{"/v1/documents/" + apple, "/v1/documents/" + ids.New(ids.Document)} {
		resp = f.do(t, "GET", p, nil, "", "")
		if admin.Check(t, "/v1", resp); resp.StatusCode != 404 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	resp = f.do(t, "DELETE", "/v1/documents/"+apple, nil, "", "")
	if admin.Check(t, "/v1", resp); resp.StatusCode != 404 {
		t.Errorf("second delete %d", resp.StatusCode)
	}
}

func TestEmbeddingFallbackAndBackfill(t *testing.T) {
	f := newFixture(t, nil)
	f.emb.setFail(true)
	id := f.addLibrary(t, "bleach.txt", "Disinfect your drinking supply with bleach.")
	d, _ := f.svc.Get(context.Background(), id)
	if d.EmbeddingModel != "" {
		t.Fatalf("embedded with a failing model: %+v", d)
	}
	if hits, _ := f.svc.Search(context.Background(), "", "purify", 5); len(hits) != 0 {
		t.Fatalf("semantic hit without embeddings: %+v", hits)
	}
	f.emb.setFail(false)
	n, err := f.svc.Backfill(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("backfill %d %v", n, err)
	}
	d, _ = f.svc.Get(context.Background(), id)
	if d.EmbeddingModel != "nomic-embed-text:latest" {
		t.Fatalf("%+v", d)
	}
	if hits, _ := f.svc.Search(context.Background(), "", "purify", 5); len(hits) != 1 {
		t.Fatalf("no semantic hit after backfill: %+v", hits)
	}
	if n, _ := f.svc.Backfill(context.Background()); n != 0 {
		t.Errorf("second backfill embedded %d", n)
	}
}

func TestRestartResumesProcessing(t *testing.T) {
	f := newFixture(t, nil)
	id := ids.New(ids.Document)
	os.MkdirAll(filepath.Join(f.dir, id), 0o700)
	os.WriteFile(filepath.Join(f.dir, id, "original.txt"), []byte("left over from a crash"), 0o600)
	d := &Document{ID: id, Scope: ScopeLibrary, Title: "t", Filename: "t.txt", MediaType: mediaText, Bytes: 22,
		State: StateProcessing, UploadedAt: time.Now().UTC(), File: "original.txt"}
	if err := f.svc.put(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	svc2, err := New(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); svc2.Close() }()
	svc2.Start(ctx)
	if got := f.wait(t, id); got.State != StateReady {
		t.Fatalf("%+v", got)
	}
}
