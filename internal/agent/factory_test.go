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

func TestAnthropicToolResultUsesContentField(t *testing.T) {
	p := NewAnthropic(AnthropicConfig{BaseURL: "https://api.anthropic.com", APIKey: "k"})
	raw, err := p.buildBody(Request{
		Model: "claude-sonnet-4-5",
		Messages: []Message{
			{Role: "user", Content: "ping"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "tu_1", Name: "ping", Arguments: `{}`}}},
			{Role: "tool", ToolCallID: "tu_1", Content: "pong"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type       string `json:"type"`
				ToolCallID string `json:"tool_use_id"`
				Content    string `json:"content"`
				Text       string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Messages) != 3 {
		t.Fatalf("messages = %d, want 3: %s", len(body.Messages), raw)
	}
	toolMsg := body.Messages[2]
	if toolMsg.Role != "user" || len(toolMsg.Content) != 1 {
		t.Fatalf("tool message = %+v", toolMsg)
	}
	block := toolMsg.Content[0]
	if block.Type != "tool_result" || block.ToolCallID != "tu_1" || block.Content != "pong" {
		t.Fatalf("tool_result block = %+v", block)
	}
	if block.Text != "" {
		t.Fatalf("tool_result must not contain text field: %s", raw)
	}
	if !strings.Contains(string(raw), `"content":"pong"`) {
		t.Fatalf("missing content field: %s", raw)
	}
}

func TestAnthropicBaseURLWithV1Suffix(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3}}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.ProviderConfig{
		Type:    config.ProviderAnthropicCompatible,
		BaseURL: srv.URL + "/v1",
		APIKey:  "k",
		Models:  []string{"claude-sonnet-4-5"},
	}
	p, err := NewProvider(cfg, FactoryOptions{Name: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	n, err := p.(Prober).Probe(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("probe = %d, %v", n, err)
	}
	stream, err := p.Chat(context.Background(), Request{
		Model:    "claude-sonnet-4-5",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Stream:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range stream {
	}
	for _, want := range []string{"/v1/models", "/v1/messages"} {
		found := false
		for _, got := range paths {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Errorf("expected request path %q, got %v", want, paths)
		}
	}
	for _, got := range paths {
		if strings.HasPrefix(got, "/v1/v1") {
			t.Errorf("duplicated /v1 prefix in path %q", got)
		}
	}
}

func TestAnthropicEOFWithoutMessageStopAndCachedTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":20,\"cache_read_input_tokens\":8}}}\n\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n"+
			"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n")
	}))
	defer srv.Close()
	p := NewAnthropic(AnthropicConfig{BaseURL: srv.URL, APIKey: "k"})
	stream, err := p.Chat(context.Background(), Request{
		Model:    "claude-sonnet-4-5",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Stream:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var done bool
	var finish string
	var usage Usage
	var text string
	for chunk := range stream {
		text += chunk.DeltaText
		if chunk.Done {
			done = true
			finish = chunk.Finish
			if chunk.Usage != nil {
				usage = *chunk.Usage
			}
		}
	}
	if !done || finish != "stop" || text != "ok" {
		t.Fatalf("done=%v finish=%q text=%q", done, finish, text)
	}
	if usage.InputTokens != 20 || usage.OutputTokens != 4 || usage.CachedTokens != 8 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestAnthropicNonStreamThinkingAndCachedTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"thinking","thinking":"let me think"},{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":15,"output_tokens":5,"cache_read_input_tokens":6}}`))
	}))
	defer srv.Close()
	p := NewAnthropic(AnthropicConfig{BaseURL: srv.URL, APIKey: "k"})
	stream, err := p.Chat(context.Background(), Request{
		Model:    "claude-sonnet-4-5",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Stream:   false,
	})
	if err != nil {
		t.Fatal(err)
	}
	var reasoning, text string
	var usage Usage
	for chunk := range stream {
		reasoning += chunk.Reasoning
		text += chunk.DeltaText
		if chunk.Done && chunk.Usage != nil {
			usage = *chunk.Usage
		}
	}
	if reasoning != "let me think" || text != "done" {
		t.Fatalf("reasoning=%q text=%q", reasoning, text)
	}
	if usage.InputTokens != 15 || usage.OutputTokens != 5 || usage.CachedTokens != 6 {
		t.Errorf("usage = %+v", usage)
	}
}
