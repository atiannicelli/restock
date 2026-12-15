package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/atiannicelli/snug-harbor/harbord/internal/ids"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
)

// SettingsKey is the store KV key holding AiSettings.
const SettingsKey = "ai_settings"

// AiSettings is the admin AiSettings schema, as stored and served.
type AiSettings struct {
	ChatModel            *string `json:"chat_model"`
	EmbeddingModel       *string `json:"embedding_model"`
	VisionModel          *string `json:"vision_model"`
	KeepAlive            string  `json:"keep_alive"`
	MaxToolRounds        int     `json:"max_tool_rounds"`
	MaxQueue             int     `json:"max_queue"`
	AllowUploads         bool    `json:"allow_uploads"`
	UploadMaxBytes       int64   `json:"upload_max_bytes"`
	UploadsPerSession    int     `json:"uploads_per_session"`
	SessionRetentionDays int     `json:"session_retention_days"`
	ContextLength        *int    `json:"context_length"`
	ExtraInstructions    *string `json:"extra_instructions"`
}

// DefaultAiSettings returns the contract defaults.
func DefaultAiSettings() AiSettings {
	return AiSettings{KeepAlive: "PT30M", MaxToolRounds: 6, MaxQueue: 8, UploadMaxBytes: 25_000_000,
		UploadsPerSession: 5, SessionRetentionDays: 30}
}

// Settings converts a to the values Ask and documents run with.
func (a AiSettings) Settings() Settings {
	st := Settings{MaxToolRounds: a.MaxToolRounds, MaxQueue: a.MaxQueue, AllowUploads: a.AllowUploads,
		UploadMaxBytes: a.UploadMaxBytes, UploadsPerSession: a.UploadsPerSession,
		SessionRetentionDays: a.SessionRetentionDays}
	if a.ChatModel != nil {
		st.ChatModel = *a.ChatModel
	}
	if a.EmbeddingModel != nil {
		st.EmbeddingModel = *a.EmbeddingModel
	}
	if d, err := parseISODuration(a.KeepAlive); err == nil {
		st.KeepAlive = d
	}
	if a.ContextLength != nil {
		st.ContextLength = *a.ContextLength
	}
	if a.ExtraInstructions != nil {
		st.ExtraInstructions = *a.ExtraInstructions
	}
	return st.withDefaults()
}

// AISettings returns the stored AI settings, or the defaults when none are stored.
func (s *Service) AISettings(ctx context.Context) (AiSettings, error) {
	a := DefaultAiSettings()
	if _, err := s.db.GetKV(ctx, SettingsKey, &a); err != nil {
		return DefaultAiSettings(), err
	}
	return a, nil
}

// PatchAISettings applies an AiSettingsPatch (merge-patch semantics: absent fields are kept, null clears the
// nullable ones) and stores the result. Invalid values return problem.InvalidParams listing every bad field.
func (s *Service) PatchAISettings(ctx context.Context, patch json.RawMessage) (AiSettings, error) {
	var fields map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(patch))
	if err := dec.Decode(&fields); err != nil || fields == nil {
		return AiSettings{}, problem.InvalidParams("the body must be a JSON object")
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	a, err := s.AISettings(ctx)
	if err != nil {
		return a, err
	}
	var errs []problem.FieldError
	bad := func(k, msg string) { errs = append(errs, problem.FieldError{Pointer: "/" + k, Message: msg}) }
	isNull := func(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }
	storeID := func(k string, raw json.RawMessage, dst **string) {
		if isNull(raw) {
			*dst = nil
			return
		}
		var v string
		if json.Unmarshal(raw, &v) != nil || !ids.Valid(ids.Stores, v) {
			bad(k, "must be a store id (stk_…) or null")
			return
		}
		*dst = &v
	}
	intRange := func(k string, raw json.RawMessage, lo, hi int64, dst func(int64)) {
		var v int64
		if isNull(raw) || json.Unmarshal(raw, &v) != nil || v < lo || v > hi {
			bad(k, fmt.Sprintf("must be an integer from %d to %d", lo, hi))
			return
		}
		dst(v)
	}
	for k, raw := range fields {
		switch k {
		case "chat_model":
			storeID(k, raw, &a.ChatModel)
		case "embedding_model":
			storeID(k, raw, &a.EmbeddingModel)
		case "vision_model":
			storeID(k, raw, &a.VisionModel)
		case "keep_alive":
			var v string
			if json.Unmarshal(raw, &v) != nil || !reISODuration.MatchString(v) {
				bad(k, "must be an ISO 8601 duration such as PT30M")
			} else if _, err := parseISODuration(v); err != nil {
				bad(k, err.Error())
			} else {
				a.KeepAlive = v
			}
		case "max_tool_rounds":
			intRange(k, raw, 1, 10, func(v int64) { a.MaxToolRounds = int(v) })
		case "max_queue":
			intRange(k, raw, 1, 32, func(v int64) { a.MaxQueue = int(v) })
		case "allow_uploads":
			var v bool
			if isNull(raw) || json.Unmarshal(raw, &v) != nil {
				bad(k, "must be true or false")
			} else {
				a.AllowUploads = v
			}
		case "upload_max_bytes":
			intRange(k, raw, 1_000_000, 100_000_000, func(v int64) { a.UploadMaxBytes = v })
		case "uploads_per_session":
			intRange(k, raw, 1, 20, func(v int64) { a.UploadsPerSession = int(v) })
		case "session_retention_days":
			intRange(k, raw, 1, 365, func(v int64) { a.SessionRetentionDays = int(v) })
		case "context_length":
			if isNull(raw) {
				a.ContextLength = nil
				continue
			}
			intRange(k, raw, 2048, 1<<30, func(v int64) { n := int(v); a.ContextLength = &n })
		case "extra_instructions":
			if isNull(raw) {
				a.ExtraInstructions = nil
				continue
			}
			var v string
			if json.Unmarshal(raw, &v) != nil || utf8.RuneCountInString(v) > 4000 {
				bad(k, "must be a string of at most 4000 characters, or null")
			} else {
				a.ExtraInstructions = &v
			}
		default:
			bad(k, "unknown field")
		}
	}
	if len(errs) > 0 {
		return AiSettings{}, problem.InvalidParams("invalid AI settings", errs...)
	}
	if err := s.db.PutKV(ctx, SettingsKey, &a); err != nil {
		return AiSettings{}, err
	}
	return a, nil
}

// AskStatus is AiState.ask: whether Ask can answer, the admin reason (no_model, no_tools_model or ollama_down)
// when it can't, the requests waiting or generating, and the number of stored sessions.
func (s *Service) AskStatus(ctx context.Context) (available bool, reason *string, queueDepth, sessions int) {
	_, r := s.chatModel(ctx)
	available = r == ""
	if r != "" {
		if r == ReasonServiceDown {
			r = "ollama_down"
		}
		reason = &r
	}
	s.mu.Lock()
	queueDepth = s.depthLocked()
	s.mu.Unlock()
	sessions, _ = s.db.Count(ctx, store.KindAskSession, "")
	return available, reason, queueDepth, sessions
}

var reISODuration = regexp.MustCompile(`^P(\d+Y)?(\d+M)?(\d+W)?(\d+D)?(T(\d+H)?(\d+M)?(\d+S)?)?$`)

// parseISODuration parses the ISO 8601 durations the contract allows, counting a year as 365 days and a month as
// 30 days.
func parseISODuration(s string) (time.Duration, error) {
	m := reISODuration.FindStringSubmatch(s)
	if m == nil || s == "P" || s == "PT" || (len(s) > 1 && s[len(s)-1] == 'T') {
		return 0, fmt.Errorf("invalid ISO 8601 duration %q", s)
	}
	units := []time.Duration{365 * 24 * time.Hour, 30 * 24 * time.Hour, 7 * 24 * time.Hour, 24 * time.Hour, 0,
		time.Hour, time.Minute, time.Second}
	var d time.Duration
	for i, part := range m[1:] {
		if part == "" || units[i] == 0 {
			continue
		}
		n, err := strconv.ParseInt(part[:len(part)-1], 10, 64)
		if err != nil || n > int64(1<<62)/int64(units[i]) {
			return 0, fmt.Errorf("duration %q is too long", s)
		}
		d += time.Duration(n) * units[i]
	}
	return d, nil
}
