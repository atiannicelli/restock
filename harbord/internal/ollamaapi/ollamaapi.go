// Package ollamaapi holds the Ollama HTTP API types shared by the Ollama service client and the Ask orchestrator.
package ollamaapi

import (
	"context"
	"encoding/json"
	"time"
)

type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Tool struct {
	Type     string       `json:"type"` // "function"
	Function ToolFunction `json:"function"`
}

type ToolCallFunction struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type ToolCall struct {
	Function ToolCallFunction `json:"function"`
}

type Message struct {
	Role      string     `json:"role"` // system | user | assistant | tool
	Content   string     `json:"content"`
	Thinking  string     `json:"thinking,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	ToolName  string     `json:"tool_name,omitempty"`
	Images    []string   `json:"images,omitempty"`
}

type ChatRequest struct {
	Model     string         `json:"model"`
	Messages  []Message      `json:"messages"`
	Tools     []Tool         `json:"tools,omitempty"`
	Stream    bool           `json:"stream"`
	Think     *bool          `json:"think,omitempty"`
	KeepAlive string         `json:"keep_alive,omitempty"`
	Options   map[string]any `json:"options,omitempty"`
}

// ChatChunk is one streamed /api/chat response line.
type ChatChunk struct {
	Model           string  `json:"model"`
	Message         Message `json:"message"`
	Done            bool    `json:"done"`
	DoneReason      string  `json:"done_reason,omitempty"`
	PromptEvalCount int     `json:"prompt_eval_count,omitempty"`
	EvalCount       int     `json:"eval_count,omitempty"`
}

// ModelInfo is a local model, from /api/tags and /api/show.
type ModelInfo struct {
	Name         string    `json:"name"`
	Digest       string    `json:"digest"`
	Size         int64     `json:"size"`
	ModifiedAt   time.Time `json:"modified_at"`
	Family       string    `json:"family,omitempty"`
	Parameters   string    `json:"parameter_size,omitempty"`
	Quantization string    `json:"quantization_level,omitempty"`
	Capabilities []string  `json:"capabilities,omitempty"`
	ContextLen   int       `json:"context_length,omitempty"`
}

// RunningModel is a loaded model, from /api/ps.
type RunningModel struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	SizeVRAM  int64     `json:"size_vram"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Chatter is what the Ask orchestrator and document indexer need from Ollama.
type Chatter interface {
	// Chat streams a chat completion; fn is called for each chunk, the last one with Done set.
	Chat(ctx context.Context, req ChatRequest, fn func(ChatChunk) error) error
	// Embed returns one embedding per input.
	Embed(ctx context.Context, model string, input []string) ([][]float32, error)
	// Models lists local models with their capabilities.
	Models(ctx context.Context) ([]ModelInfo, error)
	// Running lists loaded models.
	Running(ctx context.Context) ([]RunningModel, error)
}
