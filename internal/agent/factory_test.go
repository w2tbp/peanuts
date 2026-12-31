package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"peanuts/internal/config"
)

func TestNewProviderFactory(t *testing.T) {
	for _, typ := range config.SupportedProviderTypes() {
		cfg := config.ProviderConfig{
			Type:    typ,
			BaseURL: "https://example.com/v1",
			APIKey:  "key",
			Models:  []string{"model-a"},
		}
		p, err := NewProvider(cfg, FactoryOptions{Name: "custom"})
		if err != nil {
			t.Fatalf("type %s: %v", typ, err)
		}
		if p.Name() != "custom" {
			t.Errorf("type %s: name = %q, want custom", typ, p.Name())
		}
		if got := cfg.EffectiveBaseURL(); got != "https://example.com/v1" {
			t.Errorf("type %s: base url = %q", typ, got)
		}
	}
	if _, err := NewProvider(config.ProviderConfig{Type: "unknown"}, FactoryOptions{}); err == nil {
		t.Fatal("expected error for unknown provider type")
	}
}

func TestAnthropicProbeFallbackWithoutModelsEndpoint(t *testing.T) {
	var apiKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiKey = r.Header.Get("x-api-key")
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		case "/v1/messages":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["stream"] != false {
				t.Errorf("probe should not stream, body=%v", body)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.ProviderConfig{
		Type:    config.ProviderAnthropicCompatible,
		BaseURL: srv.URL,
		APIKey:  "anthropic-key",
		Models:  []string{"claude-sonnet-4-5", "claude-haiku-4-5"},
	}
	p, err := NewProvider(cfg, FactoryOptions{Name: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	n, err := p.(Prober).Probe(context.Background())
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if n != 2 {
		t.Errorf("models = %d, want 2", n)
	}
	if apiKey != "anthropic-key" {
		t.Errorf("x-api-key = %q, want anthropic-key", apiKey)
	}
	models, err := p.ListModels(context.Background())
	if err != nil || len(models) != 2 {
		t.Fatalf("list models = %v, %v", models, err)
	}
}

func TestAnthropicStreamingChat(t *testing.T) {
	var gotKey, gotVersion string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"usage":{"input_tokens":12}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你好"}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"ping"}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"x\":1}"}}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}
		_, _ = fmt.Fprint(w, strings.Join(events, "\n"))
	}))
	defer srv.Close()

	cfg := config.ProviderConfig{
		Type:    config.ProviderAnthropicCompatible,
		BaseURL: srv.URL,
		APIKey:  "anthropic-key",
		Models:  []string{"claude-sonnet-4-5"},
	}
	p, err := NewProvider(cfg, FactoryOptions{Name: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := p.Chat(context.Background(), Request{
		Model:    "claude-sonnet-4-5",
		Messages: []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}},
		Tools:    []ToolSpec{{Name: "ping", Schema: json.RawMessage(`{"type":"object"}`)}},
		Stream:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var text string
	var toolArgs string
	var toolName, toolID string
	var usage Usage
	var finish string
	for chunk := range stream {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		text += chunk.DeltaText
		if chunk.ToolCall != nil {
			toolID += chunk.ToolCall.ID
			toolName += chunk.ToolCall.Name
			toolArgs += chunk.ToolCall.Arguments
		}
		if chunk.Done {
			finish = chunk.Finish
			if chunk.Usage != nil {
				usage = *chunk.Usage
			}
		}
	}
	if text != "你好" || toolID != "tu_1" || toolName != "ping" || toolArgs != `{"x":1}` {
		t.Fatalf("text=%q tool=%s/%s/%s", text, toolID, toolName, toolArgs)
	}
	if finish != "tool_calls" || usage.InputTokens != 12 || usage.OutputTokens != 7 {
		t.Errorf("finish=%q usage=%+v", finish, usage)
	}
	if gotKey != "anthropic-key" || gotVersion != anthropicVersion {
		t.Errorf("key=%q version=%q", gotKey, gotVersion)
	}
	if gotBody["system"] != "sys" || gotBody["stream"] != true {
		t.Errorf("request body=%v", gotBody)
	}
}
