package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	defaultRetryBase = 500 * time.Millisecond
	maxChatRetries   = 2
	maxErrorBody     = 4096
)

// APIError is returned for non-2xx responses from an OpenAI-compatible API.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("openai: http %d: %s", e.Status, e.Message)
}

type OpenAIConfig struct {
	Name       string
	BaseURL    string
	APIKey     string
	Models     []string
	HTTPClient *http.Client
	RetryBase  time.Duration
	Logger     *slog.Logger
}

// OpenAI is a Provider for OpenAI-compatible chat completion APIs (DeepSeek,
// OpenAI, vLLM, Ollama ...), streaming via SSE.
type OpenAI struct {
	name      string
	baseURL   string
	apiKey    string
	models    []string
	client    *http.Client
	retryBase time.Duration
	log       *slog.Logger

	wg sync.WaitGroup
}

func NewOpenAI(cfg OpenAIConfig) *OpenAI {
	if cfg.Name == "" {
		cfg.Name = "openai"
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{}
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = defaultRetryBase
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &OpenAI{
		name:      cfg.Name,
		baseURL:   strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:    cfg.APIKey,
		models:    append([]string(nil), cfg.Models...),
		client:    cfg.HTTPClient,
		retryBase: cfg.RetryBase,
		log:       cfg.Logger,
	}
}

var _ Provider = (*OpenAI)(nil)

func (p *OpenAI) Name() string { return p.name }

// Wait blocks until all in-flight stream goroutines have exited.
func (p *OpenAI) Wait() { p.wg.Wait() }

func (p *OpenAI) endpoint(path string) string { return p.baseURL + path }

// CompleteImage asks a vision-capable model to answer prompt about one image.
// It reuses the streaming endpoint with a data URL image part and returns the
// concatenated text.
func (p *OpenAI) CompleteImage(ctx context.Context, model, prompt string, image []byte, mimeType string) (string, error) {
	if len(image) == 0 {
		return "", errors.New("openai: empty image")
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "image/png"
	}
	dataURL := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(image)
	stream, err := p.Chat(ctx, Request{
		Model: model,
		Messages: []Message{{
			Role:    "user",
			Content: prompt,
			Images:  []ImagePart{{URL: dataURL}},
		}},
		Stream: true,
	})
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for chunk := range stream {
		if chunk.Err != nil {
			return "", chunk.Err
		}
		out.WriteString(chunk.DeltaText)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

func (p *OpenAI) setAuth(req *http.Request) {
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
}

func (p *OpenAI) ListModels(ctx context.Context) ([]ModelInfo, error) {
	if len(p.models) > 0 {
		out := make([]ModelInfo, len(p.models))
		for i, m := range p.models {
			out[i] = ModelInfo{ID: m}
		}
		return out, nil
	}
	return p.fetchModels(ctx)
}

// Probe checks the upstream API is reachable and accepts the credentials by
// listing models, even when local model names are configured.
func (p *OpenAI) Probe(ctx context.Context) (int, error) {
	models, err := p.fetchModels(ctx)
	if err != nil {
		return 0, err
	}
	return len(models), nil
}

func (p *OpenAI) fetchModels(ctx context.Context) ([]ModelInfo, error) {
	if p.baseURL == "" {
		return nil, errors.New("openai: base_url is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint("/models"), nil)
	if err != nil {
		return nil, err
	}
	p.setAuth(req)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{Status: resp.StatusCode, Message: readErrorBody(resp.Body)}
	}
	var payload struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("openai: decode models: %w", err)
	}
	out := make([]ModelInfo, 0, len(payload.Data))
	for _, m := range payload.Data {
		out = append(out, ModelInfo{ID: m.ID, OwnedBy: m.OwnedBy})
	}
	return out, nil
}

type oaRequest struct {
	Model         string           `json:"model"`
	Messages      []oaMessage      `json:"messages"`
	Tools         []oaTool         `json:"tools,omitempty"`
	MaxTokens     int              `json:"max_tokens,omitempty"`
	Temperature   *float64         `json:"temperature,omitempty"`
	Stream        bool             `json:"stream"`
	StreamOptions *oaStreamOptions `json:"stream_options,omitempty"`
}

type oaStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type oaMessage struct {
	Role       string       `json:"role"`
	Content    any          `json:"content"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
	Name       string       `json:"name,omitempty"`
}

type oaToolCall struct {
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Function oaFunctionCall `json:"function"`
}

type oaFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type oaTool struct {
	Type     string        `json:"type"`
	Function oaFunctionDef `json:"function"`
}

type oaFunctionDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type oaContentPart struct {
	Type     string      `json:"type"`
	Text     string      `json:"text,omitempty"`
	ImageURL *oaImageURL `json:"image_url,omitempty"`
}

type oaImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

func (p *OpenAI) buildBody(req Request) ([]byte, error) {
	body := oaRequest{
		Model:       req.Model,
		Messages:    make([]oaMessage, 0, len(req.Messages)),
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		Stream:      req.Stream,
	}
	if req.Stream {
		body.StreamOptions = &oaStreamOptions{IncludeUsage: true}
	}
	for _, m := range req.Messages {
		om := oaMessage{
			Role:       m.Role,
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		}
		switch {
		case len(m.Images) > 0:
			parts := make([]oaContentPart, 0, len(m.Images)+1)
			if m.Content != "" {
				parts = append(parts, oaContentPart{Type: "text", Text: m.Content})
			}
			for _, img := range m.Images {
				parts = append(parts, oaContentPart{Type: "image_url", ImageURL: &oaImageURL{URL: img.URL, Detail: img.Detail}})
			}
			om.Content = parts
		default:
			om.Content = m.Content
		}
		for _, tc := range m.ToolCalls {
			om.ToolCalls = append(om.ToolCalls, oaToolCall{
				ID:       tc.ID,
				Type:     "function",
				Function: oaFunctionCall{Name: tc.Name, Arguments: tc.Arguments},
			})
		}
		body.Messages = append(body.Messages, om)
	}
	for _, t := range req.Tools {
		params := t.Schema
		if len(bytes.TrimSpace(params)) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		body.Tools = append(body.Tools, oaTool{
			Type:     "function",
			Function: oaFunctionDef{Name: t.Name, Description: t.Description, Parameters: params},
		})
	}
	return json.Marshal(body)
}

// Chat starts a streaming completion. Connection failures and retryable
// statuses (429 / 5xx) are retried up to maxChatRetries times with
// exponential backoff.
func (p *OpenAI) Chat(ctx context.Context, req Request) (<-chan Chunk, error) {
	if p.baseURL == "" {
		return nil, errors.New("openai: base_url is not configured")
	}
	body, err := p.buildBody(req)
	if err != nil {
		return nil, fmt.Errorf("openai: encode request: %w", err)
	}

	var (
		resp    *http.Response
		lastErr error
	)
	for attempt := 0; attempt <= maxChatRetries; attempt++ {
		if attempt > 0 {
			delay := p.retryBase << (attempt - 1)
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint("/chat/completions"), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		p.setAuth(httpReq)

		resp, err = p.client.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			break
		}
		status := resp.StatusCode
		msg := readErrorBody(resp.Body)
		resp.Body.Close()
		resp = nil
		lastErr = &APIError{Status: status, Message: msg}
		if status != http.StatusTooManyRequests && status < 500 {
			return nil, lastErr
		}
	}
	if resp == nil {
		if lastErr == nil {
			lastErr = errors.New("openai: chat request failed")
		}
		return nil, lastErr
	}

	out := make(chan Chunk, 32)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer resp.Body.Close()
		defer close(out)
		p.stream(ctx, resp.Body, out)
	}()
	return out, nil
}

type oaStreamResp struct {
	Choices []oaStreamChoice `json:"choices"`
	Usage   *oaUsage         `json:"usage"`
	Error   *oaErrorPayload  `json:"error"`
}

type oaStreamChoice struct {
	Index        int      `json:"index"`
	Delta        *oaDelta `json:"delta"`
	FinishReason *string  `json:"finish_reason"`
}

type oaDelta struct {
	Role             string            `json:"role"`
	Content          string            `json:"content"`
	ReasoningContent string            `json:"reasoning_content"`
	Reasoning        string            `json:"reasoning"`
	ToolCalls        []oaDeltaToolCall `json:"tool_calls"`
}

type oaDeltaToolCall struct {
	Index    int          `json:"index"`
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function *oaDeltaFunc `json:"function"`
}

type oaDeltaFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type oaUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

func (u *oaUsage) toUsage() *Usage {
	if u == nil {
		return nil
	}
	out := &Usage{InputTokens: u.PromptTokens, OutputTokens: u.CompletionTokens}
	if u.PromptTokensDetails != nil {
		out.CachedTokens = u.PromptTokensDetails.CachedTokens
	}
	return out
}

type oaErrorPayload struct {
	Message string `json:"message"`
	Type    string `json:"type"`
}

func (p *OpenAI) stream(ctx context.Context, body io.Reader, out chan<- Chunk) {
	send := func(c Chunk) bool {
		select {
		case out <- c:
			return true
		case <-ctx.Done():
			return false
		}
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	finish := ""
	var usage *Usage
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") ||
			strings.HasPrefix(line, "id:") || strings.HasPrefix(line, "retry:") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var ev oaStreamResp
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			send(Chunk{Err: fmt.Errorf("openai: decode stream chunk: %w", err)})
			return
		}
		if ev.Error != nil && ev.Error.Message != "" {
			send(Chunk{Err: fmt.Errorf("openai: stream error: %s", ev.Error.Message)})
			return
		}
		if ev.Usage != nil {
			usage = ev.Usage.toUsage()
		}
		for _, ch := range ev.Choices {
			if ch.FinishReason != nil && *ch.FinishReason != "" {
				finish = *ch.FinishReason
			}
			d := ch.Delta
			if d == nil {
				continue
			}
			if d.Content != "" {
				if !send(Chunk{DeltaText: d.Content}) {
					return
				}
			}
			reasoning := d.ReasoningContent
			if reasoning == "" {
				reasoning = d.Reasoning
			}
			if reasoning != "" {
				if !send(Chunk{Reasoning: reasoning}) {
					return
				}
			}
			for _, tc := range d.ToolCalls {
				delta := &ToolCallDelta{Index: tc.Index, ID: tc.ID}
				if tc.Function != nil {
					delta.Name = tc.Function.Name
					delta.Arguments = tc.Function.Arguments
				}
				if !send(Chunk{ToolCall: delta}) {
					return
				}
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	if err := scanner.Err(); err != nil {
		send(Chunk{Err: fmt.Errorf("openai: read stream: %w", err)})
		return
	}
	send(Chunk{Done: true, Finish: finish, Usage: usage})
}

func readErrorBody(r io.Reader) string {
	data, _ := io.ReadAll(io.LimitReader(r, maxErrorBody))
	s := strings.TrimSpace(string(data))
	if s == "" {
		return "empty error body"
	}
	return s
}
