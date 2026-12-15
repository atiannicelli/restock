package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/ollamaapi"
)

// apiError is an Ollama error response.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("ollama: %d %s", e.Status, e.Message) }

func (e *apiError) Unwrap() error {
	if e.Status == http.StatusNotFound {
		return core.ErrNotFound
	}
	return nil
}

// do sends a JSON request and returns the response when it is 2xx.
func (s *Service) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("%w: %v", ErrDown, err)
		}
		return nil, fmt.Errorf("ollama: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var e struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(b))
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return nil, &apiError{Status: resp.StatusCode, Message: msg}
	}
	return resp, nil
}

func (s *Service) getJSON(ctx context.Context, method, path string, body, out any) error {
	resp, err := s.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("ollama: %s: %w", path, err)
	}
	return nil
}

// stream decodes an NDJSON response, calling fn for each line. A line with an error member ends the stream with
// that error.
func stream(body io.Reader, fn func(raw json.RawMessage) error) error {
	dec := json.NewDecoder(body)
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("ollama: stream: %w", err)
		}
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			return &apiError{Status: http.StatusInternalServerError, Message: e.Error}
		}
		if err := fn(raw); err != nil {
			return err
		}
	}
}

// Version returns Ollama's version from /api/version.
func (s *Service) Version(ctx context.Context) (string, error) {
	var v struct {
		Version string `json:"version"`
	}
	if err := s.getJSON(ctx, http.MethodGet, "/api/version", nil, &v); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.version = v.Version
	s.mu.Unlock()
	return v.Version, nil
}

// NormalizeName returns the canonical form of an Ollama model name: lower case, without the default registry and
// namespace, with an explicit tag ("qwen3" becomes "qwen3:latest").
func NormalizeName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimPrefix(n, "registry.ollama.ai/")
	n = strings.TrimPrefix(n, "library/")
	if i := strings.LastIndexByte(n, '/'); !strings.Contains(n[i+1:], ":") {
		n += ":latest"
	}
	return n
}

type tagModel struct {
	Name       string    `json:"name"`
	Model      string    `json:"model"`
	Size       int64     `json:"size"`
	Digest     string    `json:"digest"`
	ModifiedAt time.Time `json:"modified_at"`
	Details    details   `json:"details"`
}

type details struct {
	Family            string `json:"family"`
	ParameterSize     string `json:"parameter_size"`
	QuantizationLevel string `json:"quantization_level"`
}

func (s *Service) tags(ctx context.Context) ([]tagModel, error) {
	var out struct {
		Models []tagModel `json:"models"`
	}
	if err := s.getJSON(ctx, http.MethodGet, "/api/tags", nil, &out); err != nil {
		return nil, err
	}
	return out.Models, nil
}

func digestOf(d string) string {
	if d == "" || strings.HasPrefix(d, "sha256:") {
		return d
	}
	return "sha256:" + d
}

// Has implements core.OllamaPuller. digest is the model manifest's "sha256:<hex>", as the registry reports it.
func (s *Service) Has(ctx context.Context, name string) (string, bool, error) {
	release, err := s.acquire(ctx)
	if err != nil {
		return "", false, err
	}
	defer release()
	ms, err := s.tags(ctx)
	if err != nil {
		return "", false, err
	}
	want := NormalizeName(name)
	for _, m := range ms {
		if NormalizeName(m.Name) == want || NormalizeName(m.Model) == want {
			return digestOf(m.Digest), true, nil
		}
	}
	return "", false, nil
}

type pullLine struct {
	Status    string `json:"status"`
	Digest    string `json:"digest"`
	Total     int64  `json:"total"`
	Completed int64  `json:"completed"`
}

// Pull implements core.OllamaPuller. progress gets the bytes done and total over every layer seen so far.
func (s *Service) Pull(ctx context.Context, name string, progress core.Progress) error {
	release, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	resp, err := s.do(ctx, http.MethodPost, "/api/pull", map[string]any{"model": name, "stream": true})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	type layer struct{ done, total int64 }
	layers := map[string]*layer{}
	var order []string
	ok := false
	err = stream(resp.Body, func(raw json.RawMessage) error {
		var l pullLine
		if err := json.Unmarshal(raw, &l); err != nil {
			return fmt.Errorf("ollama: pull: %w", err)
		}
		if l.Status == "success" {
			ok = true
		}
		if l.Digest != "" && l.Total > 0 {
			ly := layers[l.Digest]
			if ly == nil {
				ly = &layer{}
				layers[l.Digest] = ly
				order = append(order, l.Digest)
			}
			ly.total, ly.done = l.Total, max(ly.done, l.Completed)
		}
		if progress != nil {
			var done, total int64
			for _, d := range order {
				done += layers[d].done
				total += layers[d].total
			}
			progress(done, total, l.Status)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("ollama: pull %s: %w", name, err)
	}
	if !ok {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ollama: pull %s ended without success", name)
	}
	s.mu.Lock()
	clear(s.shows)
	s.mu.Unlock()
	return nil
}

// Delete implements core.OllamaPuller. Deleting a model that isn't there succeeds.
func (s *Service) Delete(ctx context.Context, name string) error {
	release, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	err = s.getJSON(ctx, http.MethodDelete, "/api/delete", map[string]any{"model": name}, nil)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	return err
}

// Generate implements core.OllamaPuller: a short non-streaming generation, to check a model answers.
func (s *Service) Generate(ctx context.Context, name, prompt string) (string, error) {
	release, err := s.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	return s.generate(ctx, name, prompt, 16)
}

func (s *Service) generate(ctx context.Context, name, prompt string, tokens int) (string, error) {
	var out struct {
		Response string `json:"response"`
	}
	err := s.getJSON(ctx, http.MethodPost, "/api/generate", map[string]any{
		"model": name, "prompt": prompt, "stream": false, "keep_alive": "5m",
		"options": map[string]any{"num_predict": tokens},
	}, &out)
	if err != nil {
		return "", fmt.Errorf("ollama: generate with %s: %w", name, err)
	}
	return out.Response, nil
}

// Chat implements ollamaapi.Chatter. It streams when req.Stream is set; otherwise fn gets the one response.
func (s *Service) Chat(ctx context.Context, req ollamaapi.ChatRequest, fn func(ollamaapi.ChatChunk) error) error {
	if err := s.up(ctx); err != nil {
		return err
	}
	resp, err := s.do(ctx, http.MethodPost, "/api/chat", req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	done := false
	err = stream(resp.Body, func(raw json.RawMessage) error {
		var c ollamaapi.ChatChunk
		if err := json.Unmarshal(raw, &c); err != nil {
			return fmt.Errorf("ollama: chat: %w", err)
		}
		done = c.Done
		return fn(c)
	})
	if err != nil {
		return err
	}
	if !done {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("ollama: chat stream ended early")
	}
	return nil
}

// Embed implements ollamaapi.Chatter.
func (s *Service) Embed(ctx context.Context, model string, input []string) ([][]float32, error) {
	if err := s.up(ctx); err != nil {
		return nil, err
	}
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	if err := s.getJSON(ctx, http.MethodPost, "/api/embed", map[string]any{"model": model, "input": input}, &out); err != nil {
		return nil, err
	}
	if len(out.Embeddings) != len(input) {
		return nil, fmt.Errorf("ollama: embed returned %d embeddings for %d inputs", len(out.Embeddings), len(input))
	}
	return out.Embeddings, nil
}

type showResult struct {
	Capabilities []string       `json:"capabilities"`
	Details      details        `json:"details"`
	ModelInfo    map[string]any `json:"model_info"`
}

func (r showResult) contextLength() int {
	arch, _ := r.ModelInfo["general.architecture"].(string)
	if v, ok := r.ModelInfo[arch+".context_length"].(float64); ok {
		return int(v)
	}
	return 0
}

func (s *Service) show(ctx context.Context, name string) (showResult, error) {
	var out showResult
	err := s.getJSON(ctx, http.MethodPost, "/api/show", map[string]any{"model": name}, &out)
	return out, err
}

// Models implements ollamaapi.Chatter: the local models with their capabilities from /api/show.
func (s *Service) Models(ctx context.Context) ([]ollamaapi.ModelInfo, error) {
	if err := s.up(ctx); err != nil {
		return nil, err
	}
	ms, err := s.tags(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ollamaapi.ModelInfo, 0, len(ms))
	for _, m := range ms {
		mi := ollamaapi.ModelInfo{
			Name: m.Name, Digest: digestOf(m.Digest), Size: m.Size, ModifiedAt: m.ModifiedAt,
			Family: m.Details.Family, Parameters: m.Details.ParameterSize, Quantization: m.Details.QuantizationLevel,
		}
		s.mu.Lock()
		sh, ok := s.shows[m.Digest]
		s.mu.Unlock()
		if !ok {
			if sh, err = s.show(ctx, m.Name); err != nil {
				s.log.Warn("ollama: show", "model", m.Name, "err", err)
			} else {
				s.mu.Lock()
				s.shows[m.Digest] = sh
				s.mu.Unlock()
				ok = true
			}
		}
		if ok {
			mi.Capabilities = sh.Capabilities
			mi.ContextLen = sh.contextLength()
		}
		out = append(out, mi)
	}
	return out, nil
}

// Running implements ollamaapi.Chatter: the loaded models from /api/ps.
func (s *Service) Running(ctx context.Context) ([]ollamaapi.RunningModel, error) {
	if err := s.up(ctx); err != nil {
		return nil, err
	}
	var out struct {
		Models []ollamaapi.RunningModel `json:"models"`
	}
	if err := s.getJSON(ctx, http.MethodGet, "/api/ps", nil, &out); err != nil {
		return nil, err
	}
	return out.Models, nil
}
