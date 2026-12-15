// Package documents stores uploaded documents, extracts and chunks their text, embeds the chunks with a local
// embedding model and searches them with a hybrid of FTS5 keyword ranking and vector similarity.
//
// Library documents come from the admin and every Ask session can search them. Session documents belong to one
// Ask session; the ask package checks session ownership before calling the Serve* session handlers here.
package documents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ollamaapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

const (
	ScopeLibrary = "library"
	ScopeSession = "session"

	StateProcessing = "processing"
	StateReady      = "ready"
	StateFailed     = "failed"

	// AdminMaxBytes is the admin upload limit per file.
	AdminMaxBytes int64 = 200_000_000
	// MaxTitle is the longest title an upload may set.
	MaxTitle = 200

	defaultUploadMaxBytes    int64 = 25_000_000
	defaultUploadsPerSession       = 5
	defaultUploadsPerHour          = 20
)

// Document is the stored record of an uploaded document.
type Document struct {
	ID             string    `json:"id"`
	Scope          string    `json:"scope"`
	SessionID      *string   `json:"session_id"`
	ClientID       string    `json:"client_id,omitempty"`
	Title          string    `json:"title"`
	TitleSet       bool      `json:"title_set,omitempty"`
	Filename       string    `json:"filename"`
	MediaType      string    `json:"media_type"`
	Bytes          int64     `json:"bytes"`
	Pages          *int      `json:"pages"`
	State          string    `json:"state"`
	Chunks         int       `json:"chunks"`
	Error          *string   `json:"error"`
	UploadedAt     time.Time `json:"uploaded_at"`
	EmbeddingModel string    `json:"embedding_model,omitempty"`
	File           string    `json:"file"`
}

// PortalDocument is the portal Document schema.
type PortalDocument struct {
	ID         string    `json:"id"`
	Scope      string    `json:"scope"`
	SessionID  *string   `json:"session_id"`
	Title      string    `json:"title"`
	Filename   string    `json:"filename"`
	MediaType  string    `json:"media_type"`
	Bytes      int64     `json:"bytes"`
	Pages      *int      `json:"pages"`
	State      string    `json:"state"`
	Error      *string   `json:"error"`
	UploadedAt time.Time `json:"uploaded_at"`
	URL        string    `json:"url"`
}

// AdminDocument is the admin Document schema.
type AdminDocument struct {
	ID         string    `json:"id"`
	Scope      string    `json:"scope"`
	Title      string    `json:"title"`
	Filename   string    `json:"filename"`
	MediaType  string    `json:"media_type"`
	Bytes      int64     `json:"bytes"`
	Pages      *int      `json:"pages"`
	State      string    `json:"state"`
	Chunks     int       `json:"chunks"`
	Error      *string   `json:"error"`
	UploadedAt time.Time `json:"uploaded_at"`
}

// ContentURL is the portal URL of the original file, under the portal API prefix (for example "/api/v1").
func (d *Document) ContentURL(prefix string) string {
	if d.Scope == ScopeSession && d.SessionID != nil {
		return prefix + "/ask/sessions/" + *d.SessionID + "/documents/" + d.ID + "/content"
	}
	return prefix + "/documents/" + d.ID + "/content"
}

// PageURL is ContentURL with #page=N for PDFs.
func (d *Document) PageURL(prefix string, page int) string {
	u := d.ContentURL(prefix)
	if page > 0 && d.MediaType == "application/pdf" {
		u += fmt.Sprintf("#page=%d", page)
	}
	return u
}

func (d *Document) Portal(prefix string) PortalDocument {
	return PortalDocument{
		ID: d.ID, Scope: d.Scope, SessionID: d.SessionID, Title: d.Title, Filename: d.Filename,
		MediaType: d.MediaType, Bytes: d.Bytes, Pages: d.Pages, State: d.State, Error: d.Error,
		UploadedAt: d.UploadedAt, URL: d.ContentURL(prefix),
	}
}

func (d *Document) Admin() AdminDocument {
	return AdminDocument{
		ID: d.ID, Scope: d.Scope, Title: d.Title, Filename: d.Filename, MediaType: d.MediaType, Bytes: d.Bytes,
		Pages: d.Pages, State: d.State, Chunks: d.Chunks, Error: d.Error, UploadedAt: d.UploadedAt,
	}
}

// Config is the part of the admin AI settings documents need, read on every request.
type Config struct {
	AllowUploads      bool
	UploadMaxBytes    int64
	UploadsPerSession int
	// EmbeddingModel is the Ollama name of the stocked embedding model, or "" when none is stocked.
	EmbeddingModel string
}

// Options configure a Service.
type Options struct {
	DB *store.DB
	// Dir holds the original files, one directory per document (<state>/documents).
	Dir     string
	Chatter ollamaapi.Chatter
	Config  func(ctx context.Context) Config
	// URLPrefix is the portal API prefix used in document URLs. Default "/api/v1".
	URLPrefix string
	// AdminMaxBytes defaults to 200 MB.
	AdminMaxBytes int64
	// UploadsPerHour limits portal uploads per client. Default 20.
	UploadsPerHour int
	// Workers is how many documents are processed at once. Default 1.
	Workers int
	// Textutil is the macOS converter used for docx and rtf. Default /usr/bin/textutil.
	Textutil string
	Log      *slog.Logger
	Now      func() time.Time
}

// Service manages documents.
type Service struct {
	opts Options
	db   *store.DB
	log  *slog.Logger

	// uploadMu serialises the per-session count check with the insert.
	uploadMu sync.Mutex
	// writeMu serialises deletes with committing a processed document.
	writeMu sync.Mutex

	limiter *clientLimiter

	qmu     sync.Mutex
	pending []string
	queued  map[string]bool
	wake    chan struct{}

	runMu  sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New creates the service and its tables.
func New(opts Options) (*Service, error) {
	if opts.DB == nil {
		return nil, errors.New("documents: DB is required")
	}
	if opts.Dir == "" {
		return nil, errors.New("documents: Dir is required")
	}
	if opts.URLPrefix == "" {
		opts.URLPrefix = "/api/v1"
	}
	if opts.AdminMaxBytes <= 0 {
		opts.AdminMaxBytes = AdminMaxBytes
	}
	if opts.UploadsPerHour <= 0 {
		opts.UploadsPerHour = defaultUploadsPerHour
	}
	if opts.Workers <= 0 {
		opts.Workers = 1
	}
	if opts.Textutil == "" {
		opts.Textutil = "/usr/bin/textutil"
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Config == nil {
		opts.Config = func(context.Context) Config { return Config{} }
	}
	if err := createTables(opts.DB); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, err
	}
	return &Service{
		opts:    opts,
		db:      opts.DB,
		log:     opts.Log.With("component", "documents"),
		limiter: newClientLimiter(opts.UploadsPerHour, time.Hour),
		queued:  map[string]bool{},
		wake:    make(chan struct{}, 1),
	}, nil
}

func (s *Service) config(ctx context.Context) Config {
	c := s.opts.Config(ctx)
	if c.UploadMaxBytes <= 0 {
		c.UploadMaxBytes = defaultUploadMaxBytes
	}
	if c.UploadsPerSession <= 0 {
		c.UploadsPerSession = defaultUploadsPerSession
	}
	return c
}

// URLPrefix is the portal API prefix used in document URLs.
func (s *Service) URLPrefix() string { return s.opts.URLPrefix }

// Start processes documents left processing by a previous run and starts the workers. It returns at once.
func (s *Service) Start(ctx context.Context) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.cancel != nil {
		return
	}
	ctx, s.cancel = context.WithCancel(ctx)
	docs, err := store.List[Document](ctx, s.db, store.KindDocument, store.Query{
		Where: "json_extract(data, '$.state') = ?", Args: []any{StateProcessing},
	})
	if err != nil {
		s.log.Warn("list processing documents", "err", err)
	}
	for _, d := range docs {
		s.enqueue(d.ID)
	}
	for range s.opts.Workers {
		s.wg.Add(1)
		go s.worker(ctx)
	}
	s.wg.Add(1)
	go s.backfillLoop(ctx)
}

// Close stops the workers and waits for them.
func (s *Service) Close() {
	s.runMu.Lock()
	cancel := s.cancel
	s.runMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

func (s *Service) enqueue(id string) {
	s.qmu.Lock()
	if !s.queued[id] {
		s.queued[id] = true
		s.pending = append(s.pending, id)
	}
	s.qmu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) next() (string, bool) {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	if len(s.pending) == 0 {
		return "", false
	}
	id := s.pending[0]
	s.pending = s.pending[1:]
	delete(s.queued, id)
	return id, true
}

func (s *Service) worker(ctx context.Context) {
	defer s.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		if id, ok := s.next(); ok {
			s.process(ctx, id)
			// Another worker may be waiting on the single wake token.
			select {
			case s.wake <- struct{}{}:
			default:
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		}
	}
}

func (s *Service) backfillLoop(ctx context.Context) {
	defer s.wg.Done()
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		if n, err := s.Backfill(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("embedding backfill", "err", err)
		} else if n > 0 {
			s.log.Info("embedded document chunks", "chunks", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Get returns a document, or a not_found problem.
func (s *Service) Get(ctx context.Context, id string) (*Document, error) {
	if !ids.Valid(ids.Document, id) {
		return nil, problem.NotFound("document not found")
	}
	var d Document
	if err := s.db.Get(ctx, store.KindDocument, id, &d); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, problem.NotFound("document not found")
		}
		return nil, err
	}
	return &d, nil
}

// ListLibrary returns library documents, newest first. With readyOnly it skips documents still processing or
// failed; q filters on title and file name.
func (s *Service) ListLibrary(ctx context.Context, q string, readyOnly bool) ([]Document, error) {
	where := "json_extract(data, '$.scope') = ?"
	args := []any{ScopeLibrary}
	if readyOnly {
		where += " AND json_extract(data, '$.state') = ?"
		args = append(args, StateReady)
	}
	docs, err := store.List[Document](ctx, s.db, store.KindDocument, store.Query{Where: where, Args: args, Desc: true})
	if err != nil {
		return nil, err
	}
	if q = strings.ToLower(strings.TrimSpace(q)); q != "" {
		out := docs[:0]
		for _, d := range docs {
			if strings.Contains(strings.ToLower(d.Title), q) || strings.Contains(strings.ToLower(d.Filename), q) {
				out = append(out, d)
			}
		}
		docs = out
	}
	return docs, nil
}

// ListSession returns a session's documents, oldest first.
func (s *Service) ListSession(ctx context.Context, sessionID string) ([]Document, error) {
	return store.List[Document](ctx, s.db, store.KindDocument, store.Query{
		Where: "json_extract(data, '$.session_id') = ?", Args: []any{sessionID},
	})
}

// PortalDocuments returns a session's documents in the portal schema.
func (s *Service) PortalDocuments(ctx context.Context, sessionID string) ([]PortalDocument, error) {
	docs, err := s.ListSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]PortalDocument, 0, len(docs))
	for i := range docs {
		out = append(out, docs[i].Portal(s.opts.URLPrefix))
	}
	return out, nil
}

// Delete removes a document, its chunks and its file.
func (s *Service) Delete(ctx context.Context, id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.SQL().ExecContext(ctx, `DELETE FROM doc_chunks WHERE document_id = ?`, id); err != nil {
		return err
	}
	if err := s.db.Delete(ctx, store.KindDocument, id); err != nil {
		return err
	}
	if ids.Valid(ids.Document, id) {
		if err := os.RemoveAll(filepath.Join(s.opts.Dir, id)); err != nil {
			s.log.Warn("remove document files", "id", id, "err", err)
		}
	}
	return nil
}

// DeleteSession removes every document of a session.
func (s *Service) DeleteSession(ctx context.Context, sessionID string) error {
	docs, err := s.ListSession(ctx, sessionID)
	if err != nil {
		return err
	}
	for _, d := range docs {
		if err := s.Delete(ctx, d.ID); err != nil {
			return err
		}
	}
	return nil
}

// HasDocuments reports whether search_my_docs has anything to search for the session: ready library documents
// or the session's own ready documents. sessionID may be empty.
func (s *Service) HasDocuments(ctx context.Context, sessionID string) bool {
	var ok bool
	err := s.db.SQL().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM doc_chunks WHERE scope = 'library' OR (? != '' AND session_id = ?))`,
		sessionID, sessionID).Scan(&ok)
	return err == nil && ok
}

func (s *Service) put(ctx context.Context, d *Document) error {
	return s.db.Put(ctx, store.KindDocument, d.ID, d)
}

func (s *Service) path(d *Document) string {
	return filepath.Join(s.opts.Dir, d.ID, d.File)
}

func sortByTitle(docs []Document) {
	sort.SliceStable(docs, func(i, j int) bool {
		a, b := strings.ToLower(docs[i].Title), strings.ToLower(docs[j].Title)
		if a != b {
			return a < b
		}
		return docs[i].ID < docs[j].ID
	})
}
