// Package ask is the portal's Ask chat: a local Ollama model that answers from the stores through tools, with
// numbered citations, a FIFO generation queue, server-sent events and sessions owned by the browser's cookie.
package ask

import (
	"context"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/documents"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ollamaapi"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/sysinfo"
)

// Unavailable reasons reported by Info and in section_unavailable problems.
const (
	ReasonNoModel      = "no_model"
	ReasonNoToolsModel = "no_tools_model"
	ReasonServiceDown  = "service_down"
)

// Settings is the part of the admin AiSettings that Ask and documents use.
type Settings struct {
	// ChatModel and EmbeddingModel are store ids; "" picks the default.
	ChatModel            string
	EmbeddingModel       string
	KeepAlive            time.Duration
	MaxToolRounds        int
	MaxQueue             int
	AllowUploads         bool
	UploadMaxBytes       int64
	UploadsPerSession    int
	SessionRetentionDays int
	// ContextLength overrides the model's context length when > 0.
	ContextLength     int
	ExtraInstructions string
}

// DefaultSettings returns the AiSettings defaults.
func DefaultSettings() Settings {
	return Settings{
		KeepAlive:            30 * time.Minute,
		MaxToolRounds:        6,
		MaxQueue:             8,
		UploadMaxBytes:       25_000_000,
		UploadsPerSession:    5,
		SessionRetentionDays: 30,
	}
}

func (s Settings) withDefaults() Settings {
	d := DefaultSettings()
	if s.KeepAlive == 0 {
		s.KeepAlive = d.KeepAlive
	}
	if s.MaxToolRounds <= 0 {
		s.MaxToolRounds = d.MaxToolRounds
	}
	if s.MaxQueue <= 0 {
		s.MaxQueue = d.MaxQueue
	}
	if s.UploadMaxBytes <= 0 {
		s.UploadMaxBytes = d.UploadMaxBytes
	}
	if s.UploadsPerSession <= 0 {
		s.UploadsPerSession = d.UploadsPerSession
	}
	if s.SessionRetentionDays <= 0 {
		s.SessionRetentionDays = d.SessionRetentionDays
	}
	return s
}

// Model is a stowed Ollama model, from the store entry and its supply.
type Model struct {
	StoreID string
	// Name is the Ollama model name, for example "qwen3:8b".
	Name          string
	Title         string
	Family        string
	Capabilities  []string
	Roles         []string
	ContextLength int
	RAMBytes      int64
}

func (m Model) has(c string) bool {
	for _, x := range m.Capabilities {
		if x == c {
			return true
		}
	}
	return false
}

func (m Model) chat() bool { return m.has("completion") }

// Options configures a Service.
type Options struct {
	DB      *store.DB
	Chatter ollamaapi.Chatter
	// Settings returns the current AI settings; nil reads the AiSettings stored under SettingsKey.
	Settings func(ctx context.Context) Settings
	// Models lists the stowed models. Nil treats every model Ollama has as stowed.
	Models func(ctx context.Context) ([]Model, error)
	// Budget is the GPU memory budget for model fit; nil uses sysinfo.Budget.
	Budget func() int64

	// Tool backends. A tool is offered only when its backend is set and has content.
	Library LibrarySearcher
	Places  PlaceSearcher
	// Docs defaults to Documents.
	Docs DocSearcher
	// Documents serves the session document routes and is cleaned up with sessions. May be nil.
	Documents *documents.Service

	// ClientID returns the request's client id; nil reads the harbor_client cookie.
	ClientID func(r *http.Request) string

	// MessagesPerMinute and SessionsPerMinute are per-client rate limits (defaults 10 and 20).
	MessagesPerMinute int
	SessionsPerMinute int
	// Heartbeat is the SSE ping interval (default 15 s).
	Heartbeat time.Duration
	// ToolTimeout bounds each tool call (default 20 s).
	ToolTimeout time.Duration
	// SweepEvery is how often Start's loop deletes expired sessions (default 1 h).
	SweepEvery time.Duration

	Log *slog.Logger
	Now func() time.Time
}

// Service runs Ask.
type Service struct {
	opts     Options
	db       *store.DB
	log      *slog.Logger
	msgLim   *clientLimiter
	sessLim  *clientLimiter
	base     context.Context
	stopBase context.CancelFunc
	wg       sync.WaitGroup
	// lifeMu orders Start against Close: the daemon starts Ask from its boot goroutine, and Stop can arrive at any time.
	lifeMu sync.Mutex
	closed bool

	mu       sync.Mutex
	active   map[string]*run   // model name → generating run
	waiting  map[string][]*run // model name → FIFO of queued runs
	sessions map[string]*run   // session id → its queued or generating run
	runs     map[string]*run   // assistant message id → run

	settingsMu sync.Mutex

	cacheMu   sync.Mutex
	cacheAt   time.Time
	cacheList []ollamaapi.ModelInfo
	cacheErr  error
}

// New makes a Service. Call Start to recover interrupted answers and sweep expired sessions.
func New(opts Options) (*Service, error) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Budget == nil {
		opts.Budget = sysinfo.Budget
	}
	if opts.Docs == nil && opts.Documents != nil {
		opts.Docs = opts.Documents
	}
	if opts.ClientID == nil {
		opts.ClientID = cookieClientID
	}
	if opts.MessagesPerMinute <= 0 {
		opts.MessagesPerMinute = 10
	}
	if opts.SessionsPerMinute <= 0 {
		opts.SessionsPerMinute = 20
	}
	if opts.Heartbeat <= 0 {
		opts.Heartbeat = 15 * time.Second
	}
	if opts.ToolTimeout <= 0 {
		opts.ToolTimeout = 20 * time.Second
	}
	if opts.SweepEvery <= 0 {
		opts.SweepEvery = time.Hour
	}
	base, cancel := context.WithCancel(context.Background())
	return &Service{
		opts: opts, db: opts.DB, log: opts.Log.With("component", "ask"),
		msgLim:  newClientLimiter(opts.MessagesPerMinute, time.Minute),
		sessLim: newClientLimiter(opts.SessionsPerMinute, time.Minute),
		base:    base, stopBase: cancel,
		active: map[string]*run{}, waiting: map[string][]*run{}, sessions: map[string]*run{}, runs: map[string]*run{},
	}, nil
}

// Start marks answers left queued or generating by a previous run as failed and sweeps expired sessions hourly
// until ctx ends.
func (s *Service) Start(ctx context.Context) error {
	if err := s.recover(ctx); err != nil {
		return err
	}
	s.lifeMu.Lock()
	if s.closed { // Close came first: there is nothing to start
		s.lifeMu.Unlock()
		return nil
	}
	s.wg.Add(1)
	s.lifeMu.Unlock()
	go func() {
		defer s.wg.Done()
		t := time.NewTicker(s.opts.SweepEvery)
		defer t.Stop()
		for {
			if n, err := s.Sweep(ctx); err != nil {
				s.log.Warn("sweeping ask sessions", "err", err)
			} else if n > 0 {
				s.log.Info("deleted expired ask sessions", "sessions", n)
			}
			select {
			case <-ctx.Done():
				return
			case <-s.base.Done():
				return
			case <-t.C:
			}
		}
	}()
	return nil
}

// Close stops every answer in progress and waits for them to be saved.
func (s *Service) Close() {
	s.stopBase()
	s.lifeMu.Lock()
	s.closed = true
	s.lifeMu.Unlock()
	s.wg.Wait()
}

func (s *Service) settings(ctx context.Context) Settings {
	if s.opts.Settings != nil {
		return s.opts.Settings(ctx).withDefaults()
	}
	a, err := s.AISettings(ctx)
	if err != nil {
		s.log.Warn("reading AI settings", "err", err)
	}
	return a.Settings()
}

func (s *Service) now() time.Time { return s.opts.Now().UTC() }

// installed lists Ollama's models, cached for a few seconds so status calls don't hammer it.
func (s *Service) installed(ctx context.Context) ([]ollamaapi.ModelInfo, error) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if !s.cacheAt.IsZero() && time.Since(s.cacheAt) < 3*time.Second {
		return s.cacheList, s.cacheErr
	}
	if s.opts.Chatter == nil {
		s.cacheList, s.cacheErr, s.cacheAt = nil, errNoChatter, time.Now()
		return nil, errNoChatter
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	list, err := s.opts.Chatter.Models(cctx)
	s.cacheList, s.cacheErr, s.cacheAt = list, err, time.Now()
	return list, err
}

func modelKey(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if !strings.Contains(name, ":") {
		name += ":latest"
	}
	return name
}

// stowed returns the stowed models with Ollama's capabilities when it reports them. up is false when Ollama
// can't be reached; the stowed list is still returned so status can name the model.
func (s *Service) stowed(ctx context.Context) (models []Model, up bool) {
	inst, err := s.installed(ctx)
	up = err == nil
	byName := map[string]ollamaapi.ModelInfo{}
	for _, m := range inst {
		byName[modelKey(m.Name)] = m
	}
	if s.opts.Models == nil {
		for _, m := range inst {
			models = append(models, Model{Name: m.Name, Title: m.Name, Family: m.Family, Capabilities: m.Capabilities,
				ContextLength: m.ContextLen, RAMBytes: m.Size})
		}
		return models, up
	}
	list, err := s.opts.Models(ctx)
	if err != nil {
		s.log.Warn("listing stowed models", "err", err)
	}
	for _, m := range list {
		if up {
			om, ok := byName[modelKey(m.Name)]
			if !ok {
				continue
			}
			if len(om.Capabilities) > 0 {
				m.Capabilities = om.Capabilities
			}
			if m.ContextLength == 0 {
				m.ContextLength = om.ContextLen
			}
		}
		models = append(models, m)
	}
	return models, up
}

// chatModel picks the chat model: the configured one when it's stowed and supports tools, otherwise the largest
// stowed tools model that fits the GPU budget (the smallest one when none fits). reason is "" when Ask can run.
func (s *Service) chatModel(ctx context.Context) (*Model, string) {
	st := s.settings(ctx)
	models, up := s.stowed(ctx)
	var chat, tools []Model
	for _, m := range models {
		if m.chat() {
			chat = append(chat, m)
			if m.has("tools") {
				tools = append(tools, m)
			}
		}
	}
	if len(chat) == 0 {
		if !up && s.opts.Models == nil {
			return nil, ReasonServiceDown
		}
		return nil, ReasonNoModel
	}
	if len(tools) == 0 {
		return nil, ReasonNoToolsModel
	}
	pick := func() Model {
		if st.ChatModel != "" {
			for _, m := range tools {
				if m.StoreID == st.ChatModel || m.Name == st.ChatModel {
					return m
				}
			}
		}
		sort.SliceStable(tools, func(i, j int) bool {
			if tools[i].RAMBytes != tools[j].RAMBytes {
				return tools[i].RAMBytes > tools[j].RAMBytes
			}
			return tools[i].Name < tools[j].Name
		})
		budget := s.opts.Budget()
		for _, m := range tools {
			if sysinfo.Fit(m.RAMBytes, budget) != sysinfo.TooLarge {
				return m
			}
		}
		return tools[len(tools)-1]
	}
	m := pick()
	if !up {
		return &m, ReasonServiceDown
	}
	return &m, ""
}

// EmbeddingModel returns the Ollama name of the embedding model documents use: the configured one when stowed,
// else the first stowed model with the embedding capability, or "" when none is stowed.
func (s *Service) EmbeddingModel(ctx context.Context) string {
	if m := s.EmbeddingChoice(ctx); m != nil {
		return m.Name
	}
	return ""
}

// EmbeddingChoice returns the embedding model documents use (see EmbeddingModel), or nil.
func (s *Service) EmbeddingChoice(ctx context.Context) *Model {
	st := s.settings(ctx)
	models, _ := s.stowed(ctx)
	var emb []Model
	for _, m := range models {
		if m.has("embedding") {
			if st.EmbeddingModel != "" && (m.StoreID == st.EmbeddingModel || m.Name == st.EmbeddingModel) {
				return &m
			}
			emb = append(emb, m)
		}
	}
	if len(emb) == 0 {
		return nil
	}
	sort.SliceStable(emb, func(i, j int) bool { return emb[i].Name < emb[j].Name })
	return &emb[0]
}

// ChatModel returns the model Ask uses (the setting, or the automatic choice), or nil when none is stowed.
func (s *Service) ChatModel(ctx context.Context) *Model {
	m, _ := s.chatModel(ctx)
	return m
}

// DocumentsConfig is the documents.Options.Config func: upload settings and the embedding model.
func (s *Service) DocumentsConfig(ctx context.Context) documents.Config {
	st := s.settings(ctx)
	return documents.Config{
		AllowUploads:      st.AllowUploads,
		UploadMaxBytes:    st.UploadMaxBytes,
		UploadsPerSession: st.UploadsPerSession,
		EmbeddingModel:    s.EmbeddingModel(ctx),
	}
}

// Info is the AskInfo response.
type Info struct {
	Available     bool        `json:"available"`
	Reason        *string     `json:"reason"`
	Model         *ModelInfo  `json:"model"`
	Tools         []ToolInfo  `json:"tools"`
	Uploads       UploadsInfo `json:"uploads"`
	Queue         QueueInfo   `json:"queue"`
	MaxToolRounds int         `json:"max_tool_rounds"`
	RetentionDays int         `json:"retention_days"`
}

// ModelInfo is the AskInfo model.
type ModelInfo struct {
	Name          string   `json:"name"`
	Title         string   `json:"title"`
	Capabilities  []string `json:"capabilities"`
	ContextLength *int     `json:"context_length"`
}

// ToolInfo is one AskInfo tool.
type ToolInfo struct {
	Name        string `json:"name"`
	Available   bool   `json:"available"`
	Description string `json:"description"`
}

// UploadsInfo is AskInfo.uploads.
type UploadsInfo struct {
	Allowed    bool     `json:"allowed"`
	Reason     *string  `json:"reason"`
	MaxBytes   int64    `json:"max_bytes"`
	MaxFiles   int      `json:"max_files"`
	MediaTypes []string `json:"media_types"`
}

// QueueInfo is AskInfo.queue.
type QueueInfo struct {
	Depth int `json:"depth"`
	Max   int `json:"max"`
}

var knownCapabilities = map[string]bool{"completion": true, "tools": true, "thinking": true, "vision": true, "embedding": true}

// Available reports whether Ask can answer, and the UnavailableReason when it can't.
func (s *Service) Available(ctx context.Context) (bool, string) {
	_, reason := s.chatModel(ctx)
	return reason == "", reason
}

// Info returns Ask's status for GET /ask.
func (s *Service) Info(ctx context.Context) Info {
	st := s.settings(ctx)
	m, reason := s.chatModel(ctx)
	info := Info{Available: reason == "", MaxToolRounds: st.MaxToolRounds, RetentionDays: st.SessionRetentionDays}
	if reason != "" {
		info.Reason = &reason
	}
	if m != nil {
		mi := &ModelInfo{Name: m.Name, Title: m.Title, Capabilities: []string{}}
		if mi.Title == "" {
			mi.Title = m.Name
		}
		for _, c := range m.Capabilities {
			if knownCapabilities[c] {
				mi.Capabilities = append(mi.Capabilities, c)
			}
		}
		if n := s.contextLength(st, *m); n > 0 {
			mi.ContextLength = &n
		}
		info.Model = mi
	}
	avail := s.toolAvailability(ctx, "")
	for _, t := range toolDefs {
		info.Tools = append(info.Tools, ToolInfo{Name: t.name, Available: avail[t.name], Description: t.summary})
	}
	info.Uploads = UploadsInfo{Allowed: false, MaxBytes: st.UploadMaxBytes, MaxFiles: st.UploadsPerSession,
		MediaTypes: documents.MediaTypes()}
	if s.opts.Documents == nil {
		r := "disabled"
		info.Uploads.Reason = &r
	} else if ok, r := s.opts.Documents.UploadsAllowed(ctx); ok {
		info.Uploads.Allowed = true
	} else {
		info.Uploads.Reason = &r
	}
	s.mu.Lock()
	info.Queue = QueueInfo{Depth: s.depthLocked(), Max: st.MaxQueue}
	s.mu.Unlock()
	return info
}

func (s *Service) contextLength(st Settings, m Model) int {
	if st.ContextLength > 0 {
		return st.ContextLength
	}
	return m.ContextLength
}
