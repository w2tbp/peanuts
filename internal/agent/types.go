// Package agent implements the LLM runtime: provider abstraction, the
// openai-compatible streaming client and the tool-calling loop.
package agent

import (
	"context"
	"encoding/json"
)

// Provider is an LLM backend (openai-compatible by default).
type Provider interface {
	Name() string
	ListModels(ctx context.Context) ([]ModelInfo, error)
	// Chat streams completions as chunks; the channel closes when done.
	Chat(ctx context.Context, req Request) (<-chan Chunk, error)
}

type ModelInfo struct {
	ID      string `json:"id"`
	OwnedBy string `json:"owned_by,omitempty"`
}

type ToolSpec struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

type Request struct {
	Model       string
	Messages    []Message
	Tools       []ToolSpec
	MaxTokens   int
	Temperature *float64
	Stream      bool
}

type Message struct {
	Role       string // system | user | assistant | tool
	Content    string
	ToolCalls  []ToolCall
	ToolCallID string
	Name       string
	Images     []ImagePart
}

type ImagePart struct {
	URL    string
	Detail string
}

type ToolCall struct {
	ID        string
	Name      string
	Arguments string // raw JSON
}

// ToolCallDelta is an incremental tool-call fragment in a stream.
type ToolCallDelta struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

type Usage struct {
	InputTokens  int
	OutputTokens int
	CachedTokens int
}

func (u *Usage) Add(o Usage) {
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.CachedTokens += o.CachedTokens
}

type Chunk struct {
	DeltaText string
	Reasoning string
	ToolCall  *ToolCallDelta
	Done      bool
	Finish    string // stop | tool_calls | length | error
	Usage     *Usage
	Err       error
}

// StreamSink receives incremental output; implementations may throttle or
// forward to a channel.
type StreamSink interface {
	Text(delta string)
	Reasoning(delta string)
}

// NopSink discards all incremental output.
type NopSink struct{}

func (NopSink) Text(string)      {}
func (NopSink) Reasoning(string) {}
