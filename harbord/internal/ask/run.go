package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ollamaapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

var (
	errStopped  = errors.New("stopped")
	errDeleted  = errors.New("session deleted")
	defaultCtx  = 8192
	historyMsgs = 20
)

// messageRequest is a validated MessageCreate.
type messageRequest struct {
	content string
	// tools is the requested tools; all means the client didn't send the field.
	tools []string
	all   bool
	think bool
}

type event struct {
	id   int
	typ  string
	data []byte
}

// run is one answer, queued or generating, with its event log.
type run struct {
	id, sessionID, userMsgID string
	model                    Model
	req                      messageRequest
	history                  []ollamaapi.Message
	ctx                      context.Context
	cancel                   context.CancelCauseFunc
	done                     chan struct{}
	started                  time.Time

	// Guarded by Service.mu.
	deleted  bool
	stopping bool

	mu       sync.Mutex
	events   []event
	notify   chan struct{}
	finished bool
	msg      Message
	content  strings.Builder
	thinking strings.Builder
	cites    citations
	usage    Usage
}

func (r *run) emit(typ string, fields map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emitLocked(typ, fields)
}

func (r *run) emitLocked(typ string, fields map[string]any) {
	if r.finished {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	fields["type"] = typ
	fields["message_id"] = r.id
	b, err := json.Marshal(fields)
	if err != nil {
		return
	}
	r.events = append(r.events, event{id: len(r.events) + 1, typ: typ, data: b})
	close(r.notify)
	r.notify = make(chan struct{})
	if typ == "done" || typ == "error" {
		r.finished = true
	}
}

// since returns the events after id, a channel closed on the next event, and whether the log is complete.
func (r *run) since(id int) ([]event, <-chan struct{}, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id < 0 {
		id = 0
	}
	var out []event
	if id < len(r.events) {
		out = append(out, r.events[id:]...)
	}
	return out, r.notify, r.finished
}

// snapshot is the live assistant message.
func (r *run) snapshot() Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.msg
	m.Content = r.content.String()
	if t := r.thinking.String(); t != "" {
		m.Thinking = &t
	}
	m.Citations = append([]Citation{}, r.cites.list...)
	m.ToolCalls = append([]ToolCall{}, r.msg.ToolCalls...)
	return m
}

func (r *run) token(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.content.WriteString(text)
	r.emitLocked("token", map[string]any{"text": text})
}

func (r *run) think(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.thinking.WriteString(text)
	r.emitLocked("thinking", map[string]any{"text": text})
}

func (r *run) contentSoFar() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.content.String()
}

func (r *run) toolCall(tc ToolCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msg.ToolCalls = append(r.msg.ToolCalls, tc)
	r.emitLocked("tool_call", map[string]any{"call": tc})
}

func (r *run) toolResult(tc ToolCall, sources []Citation) []Citation {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.msg.ToolCalls {
		if r.msg.ToolCalls[i].ID == tc.ID {
			r.msg.ToolCalls[i] = tc
		}
	}
	r.emitLocked("tool_result", map[string]any{"call": tc})
	numbered := make([]Citation, 0, len(sources))
	for _, c := range sources {
		c, isNew := r.cites.add(c)
		numbered = append(numbered, c)
		if isNew {
			r.emitLocked("citation", map[string]any{"citation": c})
		}
	}
	return numbered
}

func (s *Service) depthLocked() int {
	n := len(s.active)
	for _, w := range s.waiting {
		n += len(w)
	}
	for _, r := range s.active {
		if r == nil {
			n--
		}
	}
	return n
}

func (s *Service) waitingLocked() int {
	n := 0
	for _, w := range s.waiting {
		n += len(w)
	}
	return n
}

// announceLocked sends each waiting run its position.
func (s *Service) announceLocked(model string) {
	depth := s.depthLocked()
	for i, w := range s.waiting[model] {
		w.emit("queued", map[string]any{"position": i + 1, "depth": depth})
	}
}

func unavailable(reason string) error {
	detail := map[string]string{
		ReasonNoModel:      "No chat model is stocked.",
		ReasonNoToolsModel: "No stocked chat model can use tools.",
		ReasonServiceDown:  "Ollama isn't running.",
	}[reason]
	return problem.New(http.StatusServiceUnavailable, "section_unavailable", detail).
		With("section", "ask").With("reason", reason)
}

// submit stores the question and an empty answer, then starts or queues the answer.
func (s *Service) submit(ctx context.Context, sess *session, req messageRequest) (*run, error) {
	st := s.settings(ctx)
	m, reason := s.chatModel(ctx)
	if reason != "" {
		return nil, unavailable(reason)
	}
	prior, err := s.messages(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	n := s.contextLength(st, *m)
	if n <= 0 {
		n = defaultCtx
	}
	now := s.now()
	user := storedMessage{SessionID: sess.ID, Message: Message{ID: ids.New(ids.Message), Role: "user",
		Content: req.content, State: StateComplete, CreatedAt: now, FinishedAt: &now,
		Citations: []Citation{}, ToolCalls: []ToolCall{}}}
	model := m.Name
	r := &run{
		id: ids.New(ids.Message), sessionID: sess.ID, userMsgID: user.ID, model: *m, req: req,
		history: history(prior, n*2), done: make(chan struct{}), notify: make(chan struct{}),
	}
	r.msg = Message{ID: r.id, Role: "assistant", State: StateQueued, Model: &model, CreatedAt: now,
		Citations: []Citation{}, ToolCalls: []ToolCall{}}
	r.ctx, r.cancel = context.WithCancelCause(s.base)

	s.mu.Lock()
	if s.sessions[sess.ID] != nil {
		s.mu.Unlock()
		r.cancel(nil)
		return nil, problem.Conflict("session_busy", "This chat is already answering a question.")
	}
	startNow := s.active[model] == nil
	if !startNow && s.waitingLocked() >= st.MaxQueue {
		s.mu.Unlock()
		r.cancel(nil)
		e := problem.New(http.StatusServiceUnavailable, "queue_full", "Ask is busy; try again in a minute.")
		e.RetryAfter = 30
		return nil, e
	}
	if startNow {
		r.msg.State = StateGenerating
	}
	asst := storedMessage{SessionID: sess.ID, Message: r.msg}
	err = s.db.Put(ctx, store.KindAskMessage, messageKey(sess.ID, user.ID), &user)
	if err == nil {
		err = s.db.Put(ctx, store.KindAskMessage, messageKey(sess.ID, r.id), &asst)
	}
	if err == nil {
		_, err = s.updateSessionLocked(ctx, sess.ID, func(se *session) {
			if !se.TitleSet && se.MessageCount == 0 {
				se.Title = firstLine(req.content, 60)
			}
			se.MessageCount += 2
			se.UpdatedAt = now
		})
	}
	if err != nil {
		s.mu.Unlock()
		r.cancel(nil)
		_ = s.db.Delete(context.WithoutCancel(ctx), store.KindAskMessage, messageKey(sess.ID, user.ID))
		_ = s.db.Delete(context.WithoutCancel(ctx), store.KindAskMessage, messageKey(sess.ID, r.id))
		return nil, err
	}
	s.sessions[sess.ID] = r
	s.runs[r.id] = r
	if startNow {
		s.active[model] = r
		s.launchLocked(r)
	} else {
		s.waiting[model] = append(s.waiting[model], r)
		s.announceLocked(model)
	}
	s.mu.Unlock()
	return r, nil
}

func (s *Service) launchLocked(r *run) {
	r.mu.Lock()
	r.msg.State = StateGenerating
	r.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		r.started = time.Now()
		r.emit("start", map[string]any{"user_message_id": r.userMsgID, "model": r.model.Name})
		s.finalize(r, s.orchestrate(r))
	}()
}

// stopRun cancels the session's answer, or takes it out of the queue, and waits for it to be saved when wait is set.
func (s *Service) stopRun(sessionID string, wait bool) {
	s.mu.Lock()
	r := s.sessions[sessionID]
	if r == nil {
		s.mu.Unlock()
		return
	}
	first := !r.stopping
	r.stopping = true
	queued := s.active[r.model.Name] != r
	if queued && first {
		w := s.waiting[r.model.Name]
		for i, x := range w {
			if x == r {
				s.waiting[r.model.Name] = append(w[:i:i], w[i+1:]...)
				break
			}
		}
	}
	s.mu.Unlock()
	r.cancel(errStopped)
	if queued && first {
		s.finalize(r, nil)
	}
	if wait {
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
		}
	}
}

// finalize saves the answer, frees its queue slot, ends its stream and starts the next queued answer.
func (s *Service) finalize(r *run, err error) {
	ctx := context.Background()
	now := s.now()
	cause := context.Cause(r.ctx)
	var prob *problem.Error
	state := StateComplete
	switch {
	case errors.Is(cause, errStopped):
		state = StateStopped
	case errors.Is(cause, errDeleted):
		state = StateStopped
	case r.ctx.Err() != nil:
		state, prob = StateFailed, problem.New(http.StatusServiceUnavailable, "section_unavailable",
			"harbord stopped before the answer finished.").With("section", "ask").With("reason", ReasonServiceDown)
	case err != nil:
		state = StateFailed
		var pe *problem.Error
		if errors.As(err, &pe) {
			prob = pe
		} else {
			s.log.Warn("Ask answer failed", "message", r.id, "model", r.model.Name, "err", err)
			prob = problem.New(http.StatusServiceUnavailable, "section_unavailable",
				"The AI model stopped responding: "+err.Error()).With("section", "ask").With("reason", ReasonServiceDown)
		}
	}

	r.mu.Lock()
	msg := r.msg
	msg.State, msg.FinishedAt = state, &now
	msg.Content = r.content.String()
	if t := r.thinking.String(); t != "" {
		msg.Thinking = &t
	}
	msg.Citations = r.cites.used(msg.Content)
	msg.ToolCalls = append([]ToolCall{}, r.msg.ToolCalls...)
	for i := range msg.ToolCalls {
		if msg.ToolCalls[i].State == "running" {
			e := "stopped"
			msg.ToolCalls[i].State, msg.ToolCalls[i].Error = "error", &e
		}
	}
	if !r.started.IsZero() {
		u := r.usage
		u.DurationMs = time.Since(r.started).Milliseconds()
		if u.DurationMs > 0 {
			u.TokensPerSecond = float64(u.CompletionTokens) / (float64(u.DurationMs) / 1000)
		}
		msg.Usage = &u
	}
	if prob != nil {
		msg.Error = prob.Body()
	}
	lastID := len(r.events) + 1
	r.mu.Unlock()

	s.mu.Lock()
	if !r.deleted {
		sm := storedMessage{Message: msg, SessionID: r.sessionID, LastEventID: lastID}
		if err := s.db.Put(ctx, store.KindAskMessage, messageKey(r.sessionID, r.id), &sm); err != nil {
			s.log.Error("saving Ask answer", "message", r.id, "err", err)
		}
		_, err := s.updateSessionLocked(ctx, r.sessionID, func(se *session) {
			if msg.Content != "" {
				p := firstLine(reCiteMarks.ReplaceAllString(msg.Content, ""), 120)
				se.Preview = &p
			}
			se.UpdatedAt = now
		})
		if err != nil {
			s.log.Warn("updating Ask session", "session", r.sessionID, "err", err)
		}
	}
	if s.sessions[r.sessionID] == r {
		delete(s.sessions, r.sessionID)
	}
	delete(s.runs, r.id)
	model := r.model.Name
	var next *run
	if s.active[model] == r {
		delete(s.active, model)
		if w := s.waiting[model]; len(w) > 0 {
			next, s.waiting[model] = w[0], w[1:]
			s.active[model] = next
		}
	}
	if len(s.waiting[model]) == 0 {
		delete(s.waiting, model)
	}
	s.announceLocked(model)
	if prob != nil {
		r.emit("error", map[string]any{"problem": msg.Error})
	} else {
		r.emit("done", map[string]any{"message": msg})
	}
	close(r.done)
	r.cancel(nil)
	if next != nil {
		s.launchLocked(next)
	}
	s.mu.Unlock()
}

var reCiteMarks = regexp.MustCompile(`\s?\[\d{1,3}\]`)

// history returns the earlier turns of the conversation that fit in about budget characters.
func history(prior []storedMessage, budget int) []ollamaapi.Message {
	var out []ollamaapi.Message
	used := 0
	for i := len(prior) - 1; i >= 0 && len(out) < historyMsgs; i-- {
		m := prior[i]
		if m.State != StateComplete && m.State != StateStopped {
			continue
		}
		text := m.Content
		if m.Role == "assistant" {
			text = reCiteMarks.ReplaceAllString(text, "")
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		if used+len(text) > budget {
			break
		}
		used += len(text)
		out = append(out, ollamaapi.Message{Role: m.Role, Content: text})
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func systemPrompt(st Settings, tools []ollamaapi.Tool, now time.Time) string {
	var b strings.Builder
	b.WriteString("You are the assistant in Snug Harbor, an offline library on this computer. The internet may be down, " +
		"so you can only use the books, maps and documents stored here.\n\n")
	if len(tools) > 0 {
		b.WriteString("Rules:\n" +
			"- Look things up with your tools before answering questions about facts, health, safety, places or the user's documents.\n" +
			"- Answer from the tool results. Every source in a result has a number like [1]. Cite each fact with the number of " +
			"its source in square brackets, for example [1] or [2][3]. Only use numbers that appear in tool results.\n" +
			"- If the tools don't have the answer, say plainly that you couldn't find it offline instead of guessing, and " +
			"suggest what to look up.\n")
		b.WriteString("\nTools:\n")
		for _, t := range tools {
			b.WriteString("- " + t.Function.Name + ": " + t.Function.Description + "\n")
		}
	} else {
		b.WriteString("You have no offline sources for this answer. Answer from what you know, say that you couldn't " +
			"check it against offline sources, and don't invent citations.\n")
	}
	b.WriteString("\nFor medical or emergency questions, give clear practical steps and say when to get professional help. " +
		"Answer in the language of the question, in Markdown, and keep it short.\n")
	fmt.Fprintf(&b, "\nToday is %s.\n", now.Format("Monday 2 January 2006"))
	if x := strings.TrimSpace(st.ExtraInstructions); x != "" {
		b.WriteString("\n" + x + "\n")
	}
	return b.String()
}

// orchestrate runs the chat loop: up to MaxToolRounds rounds of tool calls, then a final answer.
func (s *Service) orchestrate(r *run) error {
	ctx := r.ctx
	st := s.settings(ctx)
	if s.opts.Chatter == nil {
		return errNoChatter
	}
	numCtx := s.contextLength(st, r.model)
	if numCtx <= 0 {
		numCtx = defaultCtx
	}
	maxChars := min(max(numCtx*4/3, 2000), 24000)
	tools := s.chatTools(ctx, r.sessionID, r.req.tools, r.req.all)
	offered := map[string]bool{}
	for _, t := range tools {
		offered[t.Function.Name] = true
	}
	msgs := append([]ollamaapi.Message{{Role: "system", Content: systemPrompt(st, tools, s.now())}}, r.history...)
	msgs = append(msgs, ollamaapi.Message{Role: "user", Content: r.req.content})
	var think *bool
	if r.model.has("thinking") {
		t := r.req.think
		think = &t
	}
	showThinking := think != nil && *think
	calls := 0
	for round := 1; ; round++ {
		useTools := len(tools) > 0 && round <= st.MaxToolRounds
		req := ollamaapi.ChatRequest{Model: r.model.Name, Messages: msgs, Stream: true, Think: think,
			KeepAlive: st.KeepAlive.String(), Options: map[string]any{"num_ctx": numCtx}}
		if useTools {
			req.Tools = tools
		}
		var content, thinking strings.Builder
		var toolCalls []ollamaapi.ToolCall
		sep := strings.TrimSpace(r.contentSoFar()) != ""
		err := s.opts.Chatter.Chat(ctx, req, func(c ollamaapi.ChatChunk) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if t := c.Message.Thinking; t != "" && showThinking {
				thinking.WriteString(t)
				r.think(t)
			}
			if t := c.Message.Content; t != "" {
				if sep {
					if strings.TrimSpace(t) == "" {
						return nil
					}
					if !strings.HasSuffix(r.contentSoFar(), "\n\n") {
						r.token("\n\n")
					}
					sep = false
				}
				content.WriteString(t)
				r.token(t)
			}
			toolCalls = append(toolCalls, c.Message.ToolCalls...)
			if c.Done {
				r.mu.Lock()
				r.usage.PromptTokens += c.PromptEvalCount
				r.usage.CompletionTokens += c.EvalCount
				r.mu.Unlock()
			}
			return nil
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if len(toolCalls) == 0 || !useTools {
			return nil
		}
		msgs = append(msgs, ollamaapi.Message{Role: "assistant", Content: content.String(),
			Thinking: thinking.String(), ToolCalls: toolCalls})
		for _, c := range toolCalls {
			name := c.Function.Name
			if !offered[name] {
				msgs = append(msgs, ollamaapi.Message{Role: "tool", ToolName: name,
					Content: fmt.Sprintf("Error: there is no tool called %q.", name)})
				continue
			}
			calls++
			args := c.Function.Arguments
			if args == nil {
				args = map[string]any{}
			}
			tc := ToolCall{ID: fmt.Sprintf("call_%d", calls), Name: name, Arguments: args, Round: round, State: "running"}
			r.toolCall(tc)
			t0 := time.Now()
			res, err := s.runTool(ctx, r.sessionID, name, args, maxChars)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			tc.DurationMs = durationMs(time.Since(t0))
			var text string
			if err != nil {
				msg := err.Error()
				tc.State, tc.Error = "error", &msg
				text = "Error: " + msg
				r.toolResult(tc, nil)
			} else {
				tc.State = "ok"
				tc.Summary = strPtr(res.summary)
				cnt := res.count
				tc.ResultCount = &cnt
				text = toolText(res, r.toolResult(tc, res.sources))
			}
			msgs = append(msgs, ollamaapi.Message{Role: "tool", ToolName: name, Content: text})
		}
		if round == st.MaxToolRounds {
			msgs = append(msgs, ollamaapi.Message{Role: "system",
				Content: "You have used all your tool calls. Answer now from the results above, with citations."})
		}
	}
}
