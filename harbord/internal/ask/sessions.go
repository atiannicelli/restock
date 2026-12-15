package ask

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// Session states.
const (
	SessionIdle       = "idle"
	SessionQueued     = "queued"
	SessionGenerating = "generating"
)

// Message states.
const (
	StateQueued     = "queued"
	StateGenerating = "generating"
	StateComplete   = "complete"
	StateStopped    = "stopped"
	StateFailed     = "failed"
)

const (
	maxTitle   = 200
	maxContent = 8000
	defTitle   = "New chat"
)

// session is the stored Ask session.
type session struct {
	ID           string    `json:"id"`
	ClientID     string    `json:"client_id"`
	Title        string    `json:"title"`
	TitleSet     bool      `json:"title_set,omitempty"`
	MessageCount int       `json:"message_count"`
	Preview      *string   `json:"preview"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// SessionSummary is the AskSessionSummary response.
type SessionSummary struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	State        string    `json:"state"`
	MessageCount int       `json:"message_count"`
	Preview      *string   `json:"preview"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Session is the AskSession response.
type Session struct {
	SessionSummary
	Messages  []Message `json:"messages"`
	Documents any       `json:"documents"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Usage is an answer's token counts and speed.
type Usage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	DurationMs       int64   `json:"duration_ms"`
	TokensPerSecond  float64 `json:"tokens_per_second"`
}

// Message is the Message response.
type Message struct {
	ID         string         `json:"id"`
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	Thinking   *string        `json:"thinking,omitempty"`
	State      string         `json:"state"`
	Model      *string        `json:"model,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
	FinishedAt *time.Time     `json:"finished_at"`
	Citations  []Citation     `json:"citations"`
	ToolCalls  []ToolCall     `json:"tool_calls"`
	Usage      *Usage         `json:"usage,omitempty"`
	Error      map[string]any `json:"error,omitempty"`
}

// storedMessage is a Message as stored under <session_id>/<message_id>.
type storedMessage struct {
	Message
	SessionID string `json:"session_id"`
	// LastEventID is the id of the answer's final done or error event.
	LastEventID int `json:"last_event_id,omitempty"`
}

func messageKey(sessionID, messageID string) string { return sessionID + "/" + messageID }

func notFound() error { return problem.NotFound("No such Ask session.") }

func (s *Service) getSession(ctx context.Context, clientID, id string) (*session, error) {
	if !ids.Valid(ids.Session, id) {
		return nil, notFound()
	}
	var sess session
	if err := s.db.Get(ctx, store.KindAskSession, id, &sess); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, notFound()
		}
		return nil, err
	}
	if sess.ClientID != clientID {
		return nil, notFound()
	}
	return &sess, nil
}

func (s *Service) messages(ctx context.Context, sessionID string) ([]storedMessage, error) {
	msgs, err := store.List[storedMessage](ctx, s.db, store.KindAskMessage, store.Query{Prefix: sessionID + "/"})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].ID < msgs[j].ID })
	return msgs, nil
}

func (s *Service) summary(sess *session) SessionSummary {
	state := SessionIdle
	s.mu.Lock()
	if r := s.sessions[sess.ID]; r != nil {
		state = SessionGenerating
		if s.active[r.model.Name] != r {
			state = SessionQueued
		}
	}
	s.mu.Unlock()
	return SessionSummary{ID: sess.ID, Title: sess.Title, State: state, MessageCount: sess.MessageCount,
		Preview: sess.Preview, CreatedAt: sess.CreatedAt, UpdatedAt: sess.UpdatedAt}
}

func (s *Service) retention(ctx context.Context) time.Duration {
	return time.Duration(s.settings(ctx).SessionRetentionDays) * 24 * time.Hour
}

// fullSession returns the AskSession for sess, with the live state of an answer in progress.
func (s *Service) fullSession(ctx context.Context, sess *session) (*Session, error) {
	stored, err := s.messages(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	out := &Session{SessionSummary: s.summary(sess), Messages: make([]Message, 0, len(stored)),
		ExpiresAt: sess.UpdatedAt.Add(s.retention(ctx))}
	s.mu.Lock()
	live := s.sessions[sess.ID]
	s.mu.Unlock()
	for _, m := range stored {
		if live != nil && live.id == m.ID {
			out.Messages = append(out.Messages, live.snapshot())
			continue
		}
		out.Messages = append(out.Messages, m.Message)
	}
	out.Documents = []any{}
	if s.opts.Documents != nil {
		docs, err := s.opts.Documents.PortalDocuments(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		out.Documents = docs
	}
	return out, nil
}

func validTitle(title, pointer string, required bool) (string, error) {
	t := strings.TrimSpace(title)
	if utf8.RuneCountInString(title) > maxTitle {
		return "", problem.InvalidParams("title is too long",
			problem.FieldError{Pointer: pointer, Message: "must be at most 200 characters"})
	}
	if required && t == "" {
		return "", problem.InvalidParams("title is required",
			problem.FieldError{Pointer: pointer, Message: "must not be empty"})
	}
	return t, nil
}

func (s *Service) createSession(ctx context.Context, clientID, title string) (*session, error) {
	now := s.now()
	sess := &session{ID: ids.New(ids.Session), ClientID: clientID, Title: defTitle, CreatedAt: now, UpdatedAt: now}
	if title != "" {
		sess.Title, sess.TitleSet = title, true
	}
	if err := s.db.Put(ctx, store.KindAskSession, sess.ID, sess); err != nil {
		return nil, err
	}
	return sess, nil
}

// listSessions returns the client's sessions, most recently used first.
func (s *Service) listSessions(ctx context.Context, clientID string) ([]session, error) {
	list, err := store.List[session](ctx, s.db, store.KindAskSession, store.Query{
		Where: "json_extract(data, '$.client_id') = ?", Args: []any{clientID}})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].UpdatedAt.Equal(list[j].UpdatedAt) {
			return list[i].UpdatedAt.After(list[j].UpdatedAt)
		}
		return list[i].ID > list[j].ID
	})
	return list, nil
}

// updateSession applies fn to the stored session under s.mu.
func (s *Service) updateSession(ctx context.Context, id string, fn func(*session)) (*session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateSessionLocked(ctx, id, fn)
}

func (s *Service) updateSessionLocked(ctx context.Context, id string, fn func(*session)) (*session, error) {
	var sess session
	if err := s.db.Get(ctx, store.KindAskSession, id, &sess); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, notFound()
		}
		return nil, err
	}
	fn(&sess)
	if err := s.db.Put(ctx, store.KindAskSession, id, &sess); err != nil {
		return nil, err
	}
	return &sess, nil
}

// deleteSession deletes the session with its messages and documents, and stops its answer without saving it.
func (s *Service) deleteSession(ctx context.Context, id string) error {
	s.mu.Lock()
	r := s.sessions[id]
	if r != nil {
		r.deleted = true
	}
	err := s.db.DeletePrefix(ctx, store.KindAskMessage, id+"/")
	if err == nil {
		err = s.db.Delete(ctx, store.KindAskSession, id)
	}
	s.mu.Unlock()
	if r != nil {
		r.cancel(errDeleted)
		s.stopRun(id, true)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if s.opts.Documents != nil {
		if err := s.opts.Documents.DeleteSession(ctx, id); err != nil {
			s.log.Warn("deleting session documents", "session", id, "err", err)
		}
	}
	return nil
}

// Sweep deletes sessions unused for longer than the retention period, returning how many it deleted.
func (s *Service) Sweep(ctx context.Context) (int, error) {
	cutoff := s.now().Add(-s.retention(ctx))
	list, err := store.List[session](ctx, s.db, store.KindAskSession, store.Query{
		Where: "json_extract(data, '$.updated_at') < ?", Args: []any{cutoff.Format(time.RFC3339Nano)}})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, sess := range list {
		if !sess.UpdatedAt.Before(cutoff) {
			continue
		}
		s.mu.Lock()
		busy := s.sessions[sess.ID] != nil
		s.mu.Unlock()
		if busy {
			continue
		}
		if err := s.deleteSession(ctx, sess.ID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// recover fails answers a previous daemon left queued or generating.
func (s *Service) recover(ctx context.Context) error {
	list, err := store.List[storedMessage](ctx, s.db, store.KindAskMessage, store.Query{
		Where: "json_extract(data, '$.state') IN ('queued', 'generating')"})
	if err != nil {
		return err
	}
	for _, m := range list {
		s.mu.Lock()
		live := s.runs[m.ID] != nil
		s.mu.Unlock()
		if live {
			continue
		}
		now := s.now()
		m.State, m.FinishedAt = StateFailed, &now
		m.Error = interrupted().Body()
		if m.LastEventID == 0 {
			m.LastEventID = 1
		}
		if err := s.db.Put(ctx, store.KindAskMessage, messageKey(m.SessionID, m.ID), &m); err != nil {
			return err
		}
		s.log.Info("marked interrupted Ask answer as failed", "message", m.ID)
	}
	return nil
}

func interrupted() *problem.Error {
	return problem.New(http.StatusInternalServerError, "internal", "harbord restarted before the answer finished.")
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return trimText(strings.Join(strings.Fields(s), " "), n)
}
