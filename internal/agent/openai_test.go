package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"peanuts/internal/agent"
)

func TestOpenAIChatStreamsTextReasoningToolCallsUsage(t *testing.T) {
	var gotAuth, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		lines := []string{
			`{"choices":[{"index":0,"delta":{"role":"assistant","content":"你好"}}]}`,
			`{"choices":[{"index":0,"delta":{"content":"！","reasoning_content":"思考中"}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"qq_send","arguments":"{\"content\":"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"hi\"}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":3}}}`,
		}
		for _, l := range lines {
			fmt.Fprintf(w, "data: %s\n\n", l)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := agent.NewOpenAI(agent.OpenAIConfig{
		Name:    "deepseek",
		BaseURL: srv.URL + "/v1",
		APIKey:  "test-key",
		Models:  []string{"deepseek-chat"},
	})
	defer p.Wait()
	if p.Name() != "deepseek" {
		t.Fatalf("name = %q", p.Name())
	}
	models, err := p.ListModels(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "deepseek-chat" {
		t.Fatalf("ListModels = %+v, %v", models, err)
	}

	stream, err := p.Chat(context.Background(), agent.Request{
		Model: "deepseek-chat",
		Messages: []agent.Message{
			{Role: "system", Content: "系统"},
			{Role: "user", Content: "看图", Images: []agent.ImagePart{{URL: "https://example.com/a.png"}}},
			{Role: "assistant", ToolCalls: []agent.ToolCall{{ID: "c1", Name: "qq_send", Arguments: `{"content":"x"}`}}},
			{Role: "tool", ToolCallID: "c1", Content: "已发送"},
		},
		Tools:  []agent.ToolSpec{{Name: "qq_send", Description: "发消息", Schema: json.RawMessage(`{"type":"object"}`)}},
		Stream: true,
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	var text, reasoning, toolIDs, toolNames, args strings.Builder
	var finish string
	var usage *agent.Usage
	for c := range stream {
		if c.Err != nil {
			t.Fatalf("chunk err: %v", c.Err)
		}
		text.WriteString(c.DeltaText)
		reasoning.WriteString(c.Reasoning)
		if c.ToolCall != nil {
			toolIDs.WriteString(c.ToolCall.ID)
			toolNames.WriteString(c.ToolCall.Name)
			args.WriteString(c.ToolCall.Arguments)
		}
		if c.Done {
			finish = c.Finish
			usage = c.Usage
		}
	}
	if text.String() != "你好！" {
		t.Fatalf("text = %q", text.String())
	}
	if reasoning.String() != "思考中" {
		t.Fatalf("reasoning = %q", reasoning.String())
	}
	if toolIDs.String() != "call_1" || toolNames.String() != "qq_send" || args.String() != `{"content":"hi"}` {
		t.Fatalf("tool call delta = id=%q name=%q args=%q", toolIDs.String(), toolNames.String(), args.String())
	}
	if finish != "tool_calls" {
		t.Fatalf("finish = %q", finish)
	}
	if usage == nil || usage.InputTokens != 10 || usage.OutputTokens != 5 || usage.CachedTokens != 3 {
		t.Fatalf("usage = %+v", usage)
	}

	if gotAuth != "Bearer test-key" || gotPath != "/v1/chat/completions" {
		t.Fatalf("auth=%q path=%q", gotAuth, gotPath)
	}
	if gotBody["model"] != "deepseek-chat" || gotBody["stream"] != true {
		t.Fatalf("body model/stream = %v / %v", gotBody["model"], gotBody["stream"])
	}
	opts, _ := gotBody["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("stream_options = %v", gotBody["stream_options"])
	}
	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", gotBody["tools"])
	}
	toolObj, _ := tools[0].(map[string]any)
	fn, _ := toolObj["function"].(map[string]any)
	if fn["name"] != "qq_send" {
		t.Fatalf("tool name = %v", fn["name"])
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("messages len = %d", len(msgs))
	}
	userMsg, _ := msgs[1].(map[string]any)
	parts, _ := userMsg["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("image content parts = %v", userMsg["content"])
	}
	asstMsg, _ := msgs[2].(map[string]any)
	tcs, _ := asstMsg["tool_calls"].([]any)
	if len(tcs) != 1 {
		t.Fatalf("assistant tool_calls = %v", asstMsg["tool_calls"])
	}
	toolMsg, _ := msgs[3].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "c1" {
		t.Fatalf("tool message = %v", toolMsg)
	}
}

func TestOpenAIListModelsFromAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"m1","owned_by":"x"},{"id":"m2"}]}`)
	}))
	defer srv.Close()
	p := agent.NewOpenAI(agent.OpenAIConfig{BaseURL: srv.URL + "/v1/", APIKey: "k"})
	models, err := p.ListModels(context.Background())
	if err != nil || len(models) != 2 || models[0].ID != "m1" || models[1].ID != "m2" {
		t.Fatalf("ListModels = %+v, %v", models, err)
	}
}

func TestOpenAIRetriesAndStatusErrors(t *testing.T) {
	t.Run("503 then success", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, "busy")
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}))
		defer srv.Close()
		p := agent.NewOpenAI(agent.OpenAIConfig{BaseURL: srv.URL, RetryBase: time.Millisecond})
		defer p.Wait()
		stream, err := p.Chat(context.Background(), agent.Request{Model: "m", Stream: true})
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		var text strings.Builder
		for c := range stream {
			if c.Err != nil {
				t.Fatalf("chunk err: %v", c.Err)
			}
			text.WriteString(c.DeltaText)
		}
		if text.String() != "ok" || attempts.Load() != 3 {
			t.Fatalf("text=%q attempts=%d", text.String(), attempts.Load())
		}
	})

	t.Run("400 is not retried", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"bad model"}}`)
		}))
		defer srv.Close()
		p := agent.NewOpenAI(agent.OpenAIConfig{BaseURL: srv.URL, RetryBase: time.Millisecond})
		_, err := p.Chat(context.Background(), agent.Request{Model: "m", Stream: true})
		var apiErr *agent.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 400 {
			t.Fatalf("err = %v", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
	})

	t.Run("500 exhausts retries", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		p := agent.NewOpenAI(agent.OpenAIConfig{BaseURL: srv.URL, RetryBase: time.Millisecond})
		_, err := p.Chat(context.Background(), agent.Request{Model: "m", Stream: true})
		var apiErr *agent.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 500 {
			t.Fatalf("err = %v", err)
		}
		if attempts.Load() != 3 {
			t.Fatalf("attempts = %d, want 3", attempts.Load())
		}
	})

	t.Run("network error retried", func(t *testing.T) {
		var attempts atomic.Int32
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if attempts.Add(1) <= 2 {
				return nil, errors.New("dial tcp: connection refused")
			}
			return &http.Response{
				StatusCode: 200,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
				Request:    r,
			}, nil
		})}
		p := agent.NewOpenAI(agent.OpenAIConfig{BaseURL: "http://x", HTTPClient: client, RetryBase: time.Millisecond})
		defer p.Wait()
		stream, err := p.Chat(context.Background(), agent.Request{Model: "m", Stream: true})
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		for range stream {
		}
		if attempts.Load() != 3 {
			t.Fatalf("attempts = %d, want 3", attempts.Load())
		}
	})

	t.Run("stream error payload", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "data: {\"error\":{\"message\":\"overloaded\"}}\n\n")
		}))
		defer srv.Close()
		p := agent.NewOpenAI(agent.OpenAIConfig{BaseURL: srv.URL, RetryBase: time.Millisecond})
		defer p.Wait()
		stream, err := p.Chat(context.Background(), agent.Request{Model: "m", Stream: true})
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		var gotErr error
		for c := range stream {
			if c.Err != nil {
				gotErr = c.Err
			}
		}
		if gotErr == nil || !strings.Contains(gotErr.Error(), "overloaded") {
			t.Fatalf("stream err = %v", gotErr)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
