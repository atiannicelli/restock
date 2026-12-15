package ask

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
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

// ClientCookie is the cookie the gateway gives every browser; Ask sessions belong to it.
const ClientCookie = "harbor_client"

// LegacyClientCookie is the cookie's name before the rename; it is read, never set.
const LegacyClientCookie = "resupply_client"

func cookieClientID(r *http.Request) string {
	for _, name := range []string{ClientCookie, LegacyClientCookie} {
		if id := validCookieValue(r, name); id != "" {
			return id
		}
	}
	return ""
}

func validCookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil || len(c.Value) == 0 || len(c.Value) > 128 {
		return ""
	}
	for _, ch := range c.Value {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return ""
		}
	}
	return c.Value
}

// Mount registers the portal Ask routes under prefix (for example "/api/v1"): /ask, /ask/sessions… and the session
// document routes, which delegate to Options.Documents after checking that the client owns the session.
func (s *Service) Mount(mux *http.ServeMux, prefix string) {
	p := prefix + "/ask"
	mux.HandleFunc("GET "+p, s.getInfo)
	mux.HandleFunc("GET "+p+"/sessions", s.client(s.listSessionsHandler))
	mux.HandleFunc("POST "+p+"/sessions", s.client(s.createSessionHandler(prefix)))
	sp := p + "/sessions/{session_id}"
	mux.HandleFunc("GET "+sp, s.owned(s.getSessionHandler))
	mux.HandleFunc("PATCH "+sp, s.owned(s.patchSessionHandler))
	mux.HandleFunc("DELETE "+sp, s.owned(s.deleteSessionHandler))
	mux.HandleFunc("POST "+sp+"/messages", s.owned(s.postMessage))
	mux.HandleFunc("GET "+sp+"/messages/{message_id}/events", s.owned(s.reattach))
	mux.HandleFunc("POST "+sp+"/stop", s.owned(s.stopHandler))
	mux.HandleFunc("GET "+sp+"/documents", s.owned(s.listDocs))
	mux.HandleFunc("POST "+sp+"/documents", s.owned(s.uploadDoc))
	mux.HandleFunc("GET "+sp+"/documents/{document_id}", s.owned(s.getDoc))
	mux.HandleFunc("DELETE "+sp+"/documents/{document_id}", s.owned(s.deleteDoc))
	mux.HandleFunc("GET "+sp+"/documents/{document_id}/content", s.owned(s.docContent))
}

type clientHandler func(w http.ResponseWriter, r *http.Request, clientID string)

type ownedHandler func(w http.ResponseWriter, r *http.Request, clientID string, sess *session)

func (s *Service) client(h clientHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := s.opts.ClientID(r)
		if id == "" {
			api.Error(w, r, problem.New(http.StatusUnauthorized, "client_required",
				"Ask needs the harbor_client cookie; retry with the cookie this response set."))
			return
		}
		h(w, r, id)
	}
}

func (s *Service) owned(h ownedHandler) http.HandlerFunc {
	return s.client(func(w http.ResponseWriter, r *http.Request, clientID string) {
		sess, err := s.getSession(r.Context(), clientID, r.PathValue("session_id"))
		if err != nil {
			api.Error(w, r, err)
			return
		}
		h(w, r, clientID, sess)
	})
}

func (s *Service) getInfo(w http.ResponseWriter, r *http.Request) {
	api.OK(w, s.Info(r.Context()))
}

func (s *Service) listSessionsHandler(w http.ResponseWriter, r *http.Request, clientID string) {
	limit, err := api.IntParam(r, "limit", 20, 1, 100)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	offset, err := api.IntParam(r, "offset", 0, 0, 10000)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	list, err := s.listSessions(r.Context(), clientID)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	out := []SessionSummary{}
	for i := offset; i < len(list) && i < offset+limit; i++ {
		out = append(out, s.summary(&list[i]))
	}
	var next *int
	if offset+limit < len(list) {
		n := offset + limit
		next = &n
	}
	api.OK(w, map[string]any{"sessions": out, "total": len(list), "next_offset": next})
}

func (s *Service) createSessionHandler(prefix string) clientHandler {
	return func(w http.ResponseWriter, r *http.Request, clientID string) {
		var body struct {
			Title *string `json:"title"`
		}
		if err := api.Decode(r, &body, true); err != nil {
			api.Error(w, r, err)
			return
		}
		title := ""
		if body.Title != nil {
			t, err := validTitle(*body.Title, "/title", false)
			if err != nil {
				api.Error(w, r, err)
				return
			}
			title = t
		}
		if ok, wait := s.sessLim.allow(clientID); !ok {
			api.Error(w, r, rateLimited(wait, "Too many new chats; try again in a moment."))
			return
		}
		sess, err := s.createSession(r.Context(), clientID, title)
		if err != nil {
			api.Error(w, r, err)
			return
		}
		full, err := s.fullSession(r.Context(), sess)
		if err != nil {
			api.Error(w, r, err)
			return
		}
		w.Header().Set("Location", prefix+"/ask/sessions/"+sess.ID)
		api.JSON(w, http.StatusCreated, full)
	}
}

func (s *Service) getSessionHandler(w http.ResponseWriter, r *http.Request, _ string, sess *session) {
	full, err := s.fullSession(r.Context(), sess)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, full)
}

func (s *Service) patchSessionHandler(w http.ResponseWriter, r *http.Request, _ string, sess *session) {
	var body struct {
		Title *string `json:"title"`
	}
	if err := api.Decode(r, &body, false); err != nil {
		api.Error(w, r, err)
		return
	}
	if body.Title == nil {
		api.Error(w, r, problem.InvalidParams("title is required",
			problem.FieldError{Pointer: "/title", Message: "is required"}))
		return
	}
	title, err := validTitle(*body.Title, "/title", true)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	updated, err := s.updateSession(r.Context(), sess.ID, func(se *session) {
		se.Title, se.TitleSet, se.UpdatedAt = title, true, s.now()
	})
	if err != nil {
		api.Error(w, r, err)
		return
	}
	full, err := s.fullSession(r.Context(), updated)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	api.OK(w, full)
}

func (s *Service) deleteSessionHandler(w http.ResponseWriter, r *http.Request, _ string, sess *session) {
	if err := s.deleteSession(r.Context(), sess.ID); err != nil {
		api.Error(w, r, err)
		return
	}
	api.NoContent(w)
}

func (s *Service) stopHandler(w http.ResponseWriter, r *http.Request, _ string, sess *session) {
	s.stopRun(sess.ID, true)
	api.NoContent(w)
}

// parseMessage validates a MessageCreate body.
func parseMessage(r *http.Request) (messageRequest, error) {
	var body struct {
		Content *string          `json:"content"`
		Tools   *json.RawMessage `json:"tools"`
		Think   *bool            `json:"think"`
	}
	if err := api.Decode(r, &body, false); err != nil {
		return messageRequest{}, err
	}
	var errs []problem.FieldError
	req := messageRequest{all: true}
	switch {
	case body.Content == nil:
		errs = append(errs, problem.FieldError{Pointer: "/content", Message: "is required"})
	case strings.TrimSpace(*body.Content) == "":
		errs = append(errs, problem.FieldError{Pointer: "/content", Message: "must not be empty"})
	case utf8.RuneCountInString(*body.Content) > maxContent:
		errs = append(errs, problem.FieldError{Pointer: "/content", Message: "must be at most 8000 characters"})
	default:
		req.content = strings.TrimSpace(*body.Content)
	}
	if body.Tools != nil && string(*body.Tools) != "null" {
		var tools []string
		if err := json.Unmarshal(*body.Tools, &tools); err != nil {
			errs = append(errs, problem.FieldError{Pointer: "/tools", Message: "must be an array of tool names"})
		} else {
			seen := map[string]bool{}
			req.all, req.tools = false, []string{}
			for i, t := range tools {
				switch {
				case !validTool(t):
					errs = append(errs, problem.FieldError{Pointer: fmt.Sprintf("/tools/%d", i), Message: "unknown tool"})
				case seen[t]:
					errs = append(errs, problem.FieldError{Pointer: fmt.Sprintf("/tools/%d", i), Message: "duplicate tool"})
				default:
					seen[t] = true
					req.tools = append(req.tools, t)
				}
			}
		}
	}
	if body.Think != nil {
		req.think = *body.Think
	}
	if len(errs) > 0 {
		return req, problem.InvalidParams("invalid message", errs...)
	}
	return req, nil
}

func rateLimited(wait time.Duration, detail string) error {
	e := problem.New(http.StatusTooManyRequests, "rate_limited", detail)
	e.RetryAfter = int(wait/time.Second) + 1
	return e
}

func (s *Service) postMessage(w http.ResponseWriter, r *http.Request, clientID string, sess *session) {
	req, err := parseMessage(r)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	if ok, reason := s.Available(r.Context()); !ok {
		api.Error(w, r, unavailable(reason))
		return
	}
	if ok, wait := s.msgLim.allow(clientID); !ok {
		api.Error(w, r, rateLimited(wait, "Too many questions; try again in a moment."))
		return
	}
	run, err := s.submit(r.Context(), sess, req)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	s.stream(w, r, run, 0)
}

func (s *Service) reattach(w http.ResponseWriter, r *http.Request, _ string, sess *session) {
	mid := r.PathValue("message_id")
	if !ids.Valid(ids.Message, mid) {
		api.Error(w, r, problem.NotFound("No such message."))
		return
	}
	after, _ := strconv.Atoi(strings.TrimSpace(r.Header.Get("Last-Event-ID")))
	s.mu.Lock()
	run := s.runs[mid]
	s.mu.Unlock()
	if run != nil && run.sessionID == sess.ID {
		s.stream(w, r, run, after)
		return
	}
	var m storedMessage
	if err := s.db.Get(r.Context(), store.KindAskMessage, messageKey(sess.ID, mid), &m); err != nil || m.Role != "assistant" {
		api.Error(w, r, problem.NotFound("No such message."))
		return
	}
	if m.State == StateQueued || m.State == StateGenerating {
		m.State, m.Error = StateFailed, interrupted().Body()
	}
	id := max(m.LastEventID, 1)
	fields := map[string]any{"type": "done", "message_id": m.ID, "message": m.Message}
	if m.State == StateFailed && m.Error != nil {
		fields = map[string]any{"type": "error", "message_id": m.ID, "problem": m.Error}
	}
	data, err := json.Marshal(fields)
	if err != nil {
		api.Error(w, r, err)
		return
	}
	startStream(w)
	writeEvent(w, event{id: id, typ: fields["type"].(string), data: data})
	_ = http.NewResponseController(w).Flush()
}

func startStream(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
}

func writeEvent(w io.Writer, e event) error {
	_, err := fmt.Fprintf(w, "event: %s\nid: %d\ndata: %s\n\n", e.typ, e.id, e.data)
	return err
}

// stream writes run's events after id and follows it live until it finishes or the client goes away. The answer
// keeps generating when the client disconnects.
func (s *Service) stream(w http.ResponseWriter, r *http.Request, run *run, after int) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	startStream(w)
	_ = rc.Flush()
	tick := time.NewTicker(s.opts.Heartbeat)
	defer tick.Stop()
	cursor := after
	for {
		evs, changed, finished := run.since(cursor)
		for _, e := range evs {
			if err := writeEvent(w, e); err != nil {
				return
			}
			cursor = e.id
		}
		if len(evs) > 0 {
			if err := rc.Flush(); err != nil {
				return
			}
		}
		if finished {
			return
		}
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		case <-tick.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

func (s *Service) listDocs(w http.ResponseWriter, r *http.Request, _ string, sess *session) {
	if s.opts.Documents == nil {
		api.OK(w, map[string]any{"documents": []any{}})
		return
	}
	s.opts.Documents.ServeSessionList(w, r, sess.ID)
}

func (s *Service) uploadDoc(w http.ResponseWriter, r *http.Request, clientID string, sess *session) {
	if s.opts.Documents == nil {
		api.Error(w, r, problem.New(http.StatusForbidden, "uploads_disabled",
			"The admin hasn't allowed document uploads from the network.").With("reason", "disabled"))
		return
	}
	s.opts.Documents.ServeSessionUpload(w, r, clientID, sess.ID)
}

func (s *Service) getDoc(w http.ResponseWriter, r *http.Request, _ string, sess *session) {
	if s.opts.Documents == nil {
		api.Error(w, r, problem.NotFound("No such document."))
		return
	}
	s.opts.Documents.ServeSessionGet(w, r, sess.ID, r.PathValue("document_id"))
}

func (s *Service) deleteDoc(w http.ResponseWriter, r *http.Request, _ string, sess *session) {
	if s.opts.Documents == nil {
		api.Error(w, r, problem.NotFound("No such document."))
		return
	}
	s.opts.Documents.ServeSessionDelete(w, r, sess.ID, r.PathValue("document_id"))
}

func (s *Service) docContent(w http.ResponseWriter, r *http.Request, _ string, sess *session) {
	if s.opts.Documents == nil {
		api.Error(w, r, problem.NotFound("No such document."))
		return
	}
	s.opts.Documents.ServeSessionContent(w, r, sess.ID, r.PathValue("document_id"))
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
