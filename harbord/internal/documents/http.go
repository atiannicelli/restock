package documents

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/time/rate"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// multipartOverhead is allowed on top of the file size for the multipart framing and the title.
const multipartOverhead = 1 << 20

// MountPortal registers the portal library document routes (GET /documents, /documents/{document_id} and
// /documents/{document_id}/content) under prefix, for example "/api/v1".
func (s *Service) MountPortal(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/documents", s.portalList)
	mux.HandleFunc("GET "+prefix+"/documents/{document_id}", s.portalGet)
	mux.HandleFunc("GET "+prefix+"/documents/{document_id}/content", s.portalContent)
}

// MountAdmin registers the admin document routes under prefix, for example "/v1".
func (s *Service) MountAdmin(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/documents", s.adminList)
	mux.HandleFunc("POST "+prefix+"/documents", s.adminUpload)
	mux.HandleFunc("GET "+prefix+"/documents/{document_id}", s.adminGet)
	mux.HandleFunc("DELETE "+prefix+"/documents/{document_id}", s.adminDelete)
}

func (s *Service) portalList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if utf8.RuneCountInString(q) > 200 {
		api.Error(w, r, problem.InvalidParams("q is too long", problem.FieldError{Pointer: "q", Message: "at most 200 characters"}))
		return
	}
	docs, err := s.ListLibrary(r.Context(), q, true)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	sortByTitle(docs)
	out := make([]PortalDocument, 0, len(docs))
	for i := range docs {
		out = append(out, docs[i].Portal(s.opts.URLPrefix))
	}
	api.OK(w, map[string]any{"documents": out})
}

func (s *Service) library(ctx context.Context, id string) (*Document, error) {
	d, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if d.Scope != ScopeLibrary {
		return nil, problem.NotFound("document not found")
	}
	return d, nil
}

func (s *Service) portalGet(w http.ResponseWriter, r *http.Request) {
	d, err := s.library(r.Context(), r.PathValue("document_id"))
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, d.Portal(s.opts.URLPrefix))
}

func (s *Service) portalContent(w http.ResponseWriter, r *http.Request) {
	d, err := s.library(r.Context(), r.PathValue("document_id"))
	if err != nil {
		api.Error(w, r, err)
		return
	}
	s.serveContent(w, r, d)
}

func (s *Service) adminList(w http.ResponseWriter, r *http.Request) {
	docs, err := s.ListLibrary(r.Context(), "", false)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	out := make([]AdminDocument, 0, len(docs))
	for i := range docs {
		out = append(out, docs[i].Admin())
	}
	api.OK(w, map[string]any{"documents": out})
}

func (s *Service) adminGet(w http.ResponseWriter, r *http.Request) {
	d, err := s.library(r.Context(), r.PathValue("document_id"))
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, d.Admin())
}

func (s *Service) adminDelete(w http.ResponseWriter, r *http.Request) {
	d, err := s.library(r.Context(), r.PathValue("document_id"))
	if err != nil {
		api.Error(w, r, err)
		return
	}
	if err := s.Delete(r.Context(), d.ID); err != nil {
		api.Error(w, r, err)
		return
	}
	api.NoContent(w)
}

func (s *Service) adminUpload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.config(ctx).EmbeddingModel == "" {
		api.Error(w, r, problem.Conflict("embedding_model_missing",
			"Stock an embedding model (for example nomic-embed-text) before uploading documents."))
		return
	}
	id := ids.New(ids.Document)
	rec, err := s.receive(w, r, id, s.opts.AdminMaxBytes)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	d := s.newDocument(id, ScopeLibrary, nil, "", rec)
	if err := s.put(ctx, d); err != nil {
		_ = os.RemoveAll(filepath.Join(s.opts.Dir, id))
		api.Error(w, r, err)
		return
	}
	s.log.Info("library document uploaded", "document", id, "filename", d.Filename, "bytes", d.Bytes)
	s.enqueue(id)
	api.JSON(w, http.StatusCreated, d.Admin())
}

// UploadsAllowed reports whether portal clients may upload, and the uploads_disabled reason when they can't
// ("disabled" or "no_embedding_model").
func (s *Service) UploadsAllowed(ctx context.Context) (bool, string) {
	c := s.config(ctx)
	switch {
	case !c.AllowUploads:
		return false, "disabled"
	case c.EmbeddingModel == "":
		return false, "no_embedding_model"
	}
	return true, ""
}

// Limits returns the portal upload limits: bytes per file and files per session.
func (s *Service) Limits(ctx context.Context) (maxBytes int64, maxFiles int) {
	c := s.config(ctx)
	return c.UploadMaxBytes, c.UploadsPerSession
}

// ServeSessionList writes a session's documents. The caller has checked that the client owns the session.
func (s *Service) ServeSessionList(w http.ResponseWriter, r *http.Request, sessionID string) {
	docs, err := s.PortalDocuments(r.Context(), sessionID)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, map[string]any{"documents": docs})
}

// ServeSessionUpload attaches an uploaded document to a session. The caller has checked that the client owns the
// session; clientID is used for the per-client upload rate limit.
func (s *Service) ServeSessionUpload(w http.ResponseWriter, r *http.Request, clientID, sessionID string) {
	ctx := r.Context()
	cfg := s.config(ctx)
	if ok, reason := s.UploadsAllowed(ctx); !ok {
		detail := "The admin hasn't allowed document uploads from the network."
		if reason == "no_embedding_model" {
			detail = "Document uploads need an embedding model, and none is stocked."
		}
		api.Error(w, r, problem.New(http.StatusForbidden, "uploads_disabled", detail).With("reason", reason))
		return
	}
	if ok, wait := s.limiter.allow(clientID); !ok {
		e := problem.New(http.StatusTooManyRequests, "rate_limited", "Too many uploads; try again later.")
		e.RetryAfter = int(wait.Seconds()) + 1
		api.Error(w, r, e)
		return
	}
	if n, err := s.countSession(ctx, sessionID); err != nil {
		api.Error(w, r, err)
		return
	} else if n >= cfg.UploadsPerSession {
		api.Error(w, r, documentLimit(cfg.UploadsPerSession))
		return
	}
	id := ids.New(ids.Document)
	rec, err := s.receive(w, r, id, cfg.UploadMaxBytes)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	s.uploadMu.Lock()
	n, err := s.countSession(ctx, sessionID)
	if err == nil && n >= cfg.UploadsPerSession {
		err = documentLimit(cfg.UploadsPerSession)
	}
	sid := sessionID
	d := s.newDocument(id, ScopeSession, &sid, clientID, rec)
	if err == nil {
		err = s.put(ctx, d)
	}
	s.uploadMu.Unlock()
	if err != nil {
		_ = os.RemoveAll(filepath.Join(s.opts.Dir, id))
		api.Error(w, r, err)
		return
	}
	s.log.Info("session document uploaded", "document", id, "session", sessionID, "bytes", d.Bytes)
	s.enqueue(id)
	api.JSON(w, http.StatusCreated, d.Portal(s.opts.URLPrefix))
}

func documentLimit(n int) error {
	return problem.Conflict("document_limit", "This chat already has the most documents allowed.").With("max_files", n)
}

func (s *Service) countSession(ctx context.Context, sessionID string) (int, error) {
	return s.db.Count(ctx, store.KindDocument, "json_extract(data, '$.session_id') = ?", sessionID)
}

func (s *Service) sessionDoc(ctx context.Context, sessionID, docID string) (*Document, error) {
	d, err := s.Get(ctx, docID)
	if err != nil {
		return nil, err
	}
	if d.Scope != ScopeSession || d.SessionID == nil || *d.SessionID != sessionID {
		return nil, problem.NotFound("document not found")
	}
	return d, nil
}

// ServeSessionGet writes one of a session's documents.
func (s *Service) ServeSessionGet(w http.ResponseWriter, r *http.Request, sessionID, docID string) {
	d, err := s.sessionDoc(r.Context(), sessionID, docID)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, d.Portal(s.opts.URLPrefix))
}

// ServeSessionDelete removes one of a session's documents.
func (s *Service) ServeSessionDelete(w http.ResponseWriter, r *http.Request, sessionID, docID string) {
	d, err := s.sessionDoc(r.Context(), sessionID, docID)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	if err := s.Delete(r.Context(), d.ID); err != nil {
		api.Error(w, r, err)
		return
	}
	api.NoContent(w)
}

// ServeSessionContent writes the original file of one of a session's documents.
func (s *Service) ServeSessionContent(w http.ResponseWriter, r *http.Request, sessionID, docID string) {
	d, err := s.sessionDoc(r.Context(), sessionID, docID)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	s.serveContent(w, r, d)
}

// serveContent sends the original file with its own media type so browsers can show PDFs inline and follow
// #page=N links. Uploaded HTML is sandboxed so its scripts can't run on the portal's origin.
func (s *Service) serveContent(w http.ResponseWriter, r *http.Request, d *Document) {
	f, err := os.Open(s.path(d))
	if err != nil {
		api.Error(w, r, problem.NotFound("the document's file is missing"))
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		api.Error(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", d.MediaType)
	disp := mime.FormatMediaType("inline", map[string]string{"filename": d.Filename})
	if disp == "" {
		disp = "inline"
	}
	h.Set("Content-Disposition", disp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache")
	if d.MediaType == mediaHTML {
		h.Set("Content-Security-Policy", "sandbox")
	}
	http.ServeContent(w, r, "", st.ModTime(), f)
}

func (s *Service) newDocument(id, scope string, sessionID *string, clientID string, rec *received) *Document {
	title := rec.Title
	if title == "" {
		title = titleFromFilename(rec.Filename)
	}
	return &Document{
		ID: id, Scope: scope, SessionID: sessionID, ClientID: clientID, Title: title, TitleSet: rec.Title != "",
		Filename: rec.Filename, MediaType: rec.MediaType, Bytes: rec.Bytes, State: StateProcessing,
		UploadedAt: s.opts.Now().UTC(), File: rec.File,
	}
}

type received struct {
	Filename  string
	MediaType string
	Title     string
	File      string
	Bytes     int64
}

func tooLarge(max int64) error {
	return problem.Newf(http.StatusRequestEntityTooLarge, "file_too_large", "The file is larger than the %d-byte limit.", max).
		With("max_bytes", max)
}

func unsupported(detail string) error {
	return problem.New(http.StatusUnsupportedMediaType, "unsupported_media_type", detail)
}

func bodyError(err error, max int64) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return tooLarge(max)
	}
	return problem.BadRequest("malformed multipart body: " + err.Error())
}

// receive streams a multipart upload with a `file` part and an optional `title` part into <Dir>/<id>/. Nothing is
// buffered on disk outside that directory, and the directory is removed when the upload is refused.
func (s *Service) receive(w http.ResponseWriter, r *http.Request, id string, maxBytes int64) (rec *received, err error) {
	if mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type")); perr != nil || mt != "multipart/form-data" {
		return nil, unsupported("Send the file as multipart/form-data with a `file` part.")
	}
	if r.ContentLength > maxBytes+multipartOverhead {
		return nil, tooLarge(maxBytes)
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+multipartOverhead)
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, unsupported("Send the file as multipart/form-data with a `file` part.")
	}
	dir := filepath.Join(s.opts.Dir, id)
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	rec = &received{}
	for {
		part, perr := mr.NextPart()
		if errors.Is(perr, io.EOF) {
			break
		}
		if perr != nil {
			return nil, bodyError(perr, maxBytes)
		}
		switch part.FormName() {
		case "file":
			if rec.File != "" {
				part.Close()
				return nil, problem.InvalidParams("send one file per upload", problem.FieldError{Pointer: "/file", Message: "only one file is allowed"})
			}
			if err := s.receiveFile(part, dir, maxBytes, rec); err != nil {
				part.Close()
				return nil, err
			}
		case "title":
			b, rerr := io.ReadAll(io.LimitReader(part, 4*MaxTitle+1))
			if rerr != nil {
				part.Close()
				return nil, bodyError(rerr, maxBytes)
			}
			t := strings.TrimSpace(string(b))
			if !utf8.ValidString(t) || utf8.RuneCountInString(t) > MaxTitle {
				part.Close()
				return nil, problem.InvalidParams("title is too long", problem.FieldError{Pointer: "/title", Message: "at most 200 characters"})
			}
			rec.Title = t
		default:
			if _, cerr := io.Copy(io.Discard, part); cerr != nil {
				part.Close()
				return nil, bodyError(cerr, maxBytes)
			}
		}
		part.Close()
	}
	if rec.File == "" {
		return nil, problem.InvalidParams("a file is required", problem.FieldError{Pointer: "/file", Message: "required"})
	}
	return rec, nil
}

func (s *Service) receiveFile(part *multipart.Part, dir string, maxBytes int64, rec *received) error {
	name := cleanFilename(part.FileName())
	media := mediaTypeFor(name, part.Header.Get("Content-Type"))
	if media == "" {
		return unsupported("Upload a PDF, Word (.docx), RTF, HTML, Markdown, CSV or plain text file.")
	}
	ext := extByMedia[media]
	if name == "" {
		name = "document" + ext
	}
	head := make([]byte, 8192)
	n, err := io.ReadFull(part, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return bodyError(err, maxBytes)
	}
	head = head[:n]
	if n == 0 {
		return problem.InvalidParams("the file is empty", problem.FieldError{Pointer: "/file", Message: "empty file"})
	}
	if !sniff(media, head) {
		return unsupported("The file's contents don't match its " + strings.TrimPrefix(ext, ".") + " extension.")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file := "original" + ext
	f, err := os.OpenFile(filepath.Join(dir, file), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	written, err := io.Copy(f, io.MultiReader(bytes.NewReader(head), io.LimitReader(part, maxBytes+1-int64(n))))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return bodyError(err, maxBytes)
	}
	if written > maxBytes {
		return tooLarge(maxBytes)
	}
	rec.File, rec.Filename, rec.MediaType, rec.Bytes = file, name, media, written
	return nil
}

// clientLimiter is a token bucket per client id.
type clientLimiter struct {
	mu    sync.Mutex
	lim   rate.Limit
	burst int
	per   time.Duration
	m     map[string]*limEntry
}

type limEntry struct {
	l    *rate.Limiter
	seen time.Time
}

func newClientLimiter(n int, per time.Duration) *clientLimiter {
	return &clientLimiter{lim: rate.Every(per / time.Duration(n)), burst: n, per: per, m: map[string]*limEntry{}}
}

// allow takes a token for key, or reports how long until one is free.
func (c *clientLimiter) allow(key string) (bool, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.m) > 10000 {
		for k, e := range c.m {
			if now.Sub(e.seen) > c.per {
				delete(c.m, k)
			}
		}
	}
	e := c.m[key]
	if e == nil {
		e = &limEntry{l: rate.NewLimiter(c.lim, c.burst)}
		c.m[key] = e
	}
	e.seen = now
	res := e.l.ReserveN(now, 1)
	if d := res.DelayFrom(now); d > 0 {
		res.CancelAt(now)
		return false, d
	}
	return true, 0
}
