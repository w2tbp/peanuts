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
	anthropicVersion = "2023-06-01"
	defaultMaxTokens = 4096
)

// AnthropicConfig configures an Anthropic Messages API compatible provider.
type AnthropicConfig struct {
	Name       string
	BaseURL    string
	APIKey     string
	Models     []string
	HTTPClient *http.Client
	RetryBase  time.Duration
	Logger     *slog.Logger
}

// Anthropic implements Provider for Anthropic Messages API compatible services.
type Anthropic struct {
	name      string
	baseURL   string
	apiKey    string
	models    []string
	client    *http.Client
	retryBase time.Duration
	log       *slog.Logger

	wg sync.WaitGroup
}

func NewAnthropic(cfg AnthropicConfig) *Anthropic {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{}
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = defaultRetryBase
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	name := cfg.Name
	if name == "" {
		name = "anthropic-compatible"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	baseURL = strings.TrimSuffix(baseURL, "/v1")
	return &Anthropic{
		name:      name,
		baseURL:   baseURL,
		apiKey:    cfg.APIKey,
		models:    append([]string(nil), cfg.Models...),
		client:    cfg.HTTPClient,
		retryBase: cfg.RetryBase,
		log:       cfg.Logger,
	}
}

var (
	_ Provider = (*Anthropic)(nil)
	_ Prober   = (*Anthropic)(nil)
	_ Waiter   = (*Anthropic)(nil)
)

func (p *Anthropic) Name() string { return p.name }

func (p *Anthropic) Wait() { p.wg.Wait() }

func (p *Anthropic) setAuth(req *http.Request) {
	req.Header.Set("x-api-key", p.apiKey)
	req.Header.Set("anthropic-version", anthropicVersion)
}

func (p *Anthropic) configuredModels() []ModelInfo {
	out := make([]ModelInfo, 0, len(p.models))
	for _, m := range p.models {
		if m != "" {
			out = append(out, ModelInfo{ID: m})
		}
	}
	return out
}

func (p *Anthropic) ListModels(ctx context.Context) ([]ModelInfo, error) {
	models, err := p.fetchModels(ctx)
	if err == nil && len(models) > 0 {
		return models, nil
	}
	if configured := p.configuredModels(); len(configured) > 0 {
		return configured, nil
	}
	return nil, err
}

func (p *Anthropic) fetchModels(ctx context.Context) ([]ModelInfo, error) {
	if p.baseURL == "" {
		return nil, errors.New("anthropic: base_url is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/v1/models", nil)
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
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("anthropic: decode models: %w", err)
	}
	out := make([]ModelInfo, 0, len(payload.Data))
	for _, m := range payload.Data {
		if m.ID != "" {
			out = append(out, ModelInfo{ID: m.ID, OwnedBy: m.DisplayName})
		}
	}
	return out, nil
}

// CompleteImage asks a vision-capable Anthropic model about one image.
func (p *Anthropic) CompleteImage(ctx context.Context, model, prompt string, image []byte, mimeType string) (string, error) {
	if len(image) == 0 {
		return "", errors.New("anthropic: empty image")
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
	text := strings.TrimSpace(out.String())
	if text == "" {
		return "", errors.New("anthropic: empty image description")
	}
	return text, nil
}

func (p *Anthropic) Probe(ctx context.Context) (int, error) {
	models, err := p.fetchModels(ctx)
	if err == nil && len(models) > 0 {
		return len(models), nil
	}
	configured := p.configuredModels()
	if len(configured) == 0 {
		if err != nil {
			return 0, err
		}
		return 0, errors.New("anthropic: no models configured")
	}
	stream, chatErr := p.Chat(ctx, Request{
		Model:     configured[0].ID,
		Messages:  []Message{{Role: "user", Content: "hi"}},
		MaxTokens: 1,
		Stream:    false,
	})
	if chatErr != nil {
		return 0, chatErr
	}
	for chunk := range stream {
		if chunk.Err != nil {
			return 0, chunk.Err
		}
	}
	return len(configured), nil
}

type anthropicRequest struct {
	Model     string             `json:"model"`
	MaxTokens int                `json:"max_tokens"`
	System    string             `json:"system,omitempty"`
	Messages  []anthropicMessage `json:"messages"`
	Tools     []anthropicTool    `json:"tools,omitempty"`
	Stream    bool               `json:"stream"`
}

type anthropicMessage struct {
	Role    string        `json:"role"`
	Content []anthropicBlock `json:"content"`
}

type anthropicBlock struct {
	Type        string          `json:"type"`
	Text        string          `json:"text,omitempty"`
	ID          string          `json:"id,omitempty"`
	Name        string          `json:"name,omitempty"`
	Input       json.RawMessage `json:"input,omitempty"`
	ToolCallID  string          `json:"tool_use_id,omitempty"`
	Content     *string         `json:"content,omitempty"`
	Source      *anthropicImage `json:"source,omitempty"`
}

type anthropicImage struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func (p *Anthropic) buildBody(req Request) ([]byte, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}
	body := anthropicRequest{
		Model:     req.Model,
		MaxTokens: maxTokens,
		Stream:    req.Stream,
	}
	for _, t := range req.Tools {
		schema := t.Schema
		if len(bytes.TrimSpace(schema)) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		body.Tools = append(body.Tools, anthropicTool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
		})
	}

	var systemParts []string
	var normalized []anthropicMessage
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			if m.Content != "" {
				systemParts = append(systemParts, m.Content)
			}
			continue
		case "tool":
			content := m.Content
			normalized = append(normalized, anthropicMessage{
				Role: "user",
				Content: []anthropicBlock{{
					Type:       "tool_result",
					ToolCallID: m.ToolCallID,
					Content:    &content,
				}},
			})
			continue
		}
		role := m.Role
		if role != "assistant" {
			role = "user"
		}
		blocks := make([]anthropicBlock, 0, len(m.ToolCalls)+len(m.Images)+1)
		if m.Content != "" {
			blocks = append(blocks, anthropicBlock{Type: "text", Text: m.Content})
		}
		for _, img := range m.Images {
			if src, ok := parseDataURL(img.URL); ok {
				blocks = append(blocks, anthropicBlock{Type: "image", Source: src})
			} else if img.URL != "" {
				blocks = append(blocks, anthropicBlock{Type: "text", Text: img.URL})
			}
		}
		for _, tc := range m.ToolCalls {
			args := json.RawMessage(tc.Arguments)
			if len(bytes.TrimSpace(args)) == 0 {
				args = json.RawMessage(`{}`)
			}
			blocks = append(blocks, anthropicBlock{
				Type:  "tool_use",
				ID:    tc.ID,
				Name:  tc.Name,
				Input: args,
			})
		}
		if len(blocks) > 0 {
			normalized = append(normalized, anthropicMessage{Role: role, Content: blocks})
		}
	}

	// Anthropic requires alternating roles starting with "user".
	merged := make([]anthropicMessage, 0, len(normalized))
	for _, m := range normalized {
		if len(merged) > 0 && merged[len(merged)-1].Role == m.Role {
			merged[len(merged)-1].Content = append(merged[len(merged)-1].Content, m.Content...)
			continue
		}
		merged = append(merged, m)
	}
	if len(merged) > 0 && merged[0].Role != "user" {
		merged = append([]anthropicMessage{{Role: "user", Content: []anthropicBlock{{Type: "text", Text: "继续"}}}}, merged...)
	}
	body.System = strings.Join(systemParts, "\n\n")
	body.Messages = merged
	return json.Marshal(body)
}

func parseDataURL(url string) (*anthropicImage, bool) {
	const prefix = "data:"
	if !strings.HasPrefix(url, prefix) {
		return nil, false
	}
	rest := strings.TrimPrefix(url, prefix)
	comma := strings.IndexByte(rest, ',')
	if comma < 0 {
		return nil, false
	}
	meta := rest[:comma]
	data := rest[comma+1:]
	mime := strings.TrimSuffix(meta, ";base64")
	if !strings.HasSuffix(meta, ";base64") || mime == "" {
		return nil, false
	}
	if _, err := base64.StdEncoding.DecodeString(data); err != nil {
		return nil, false
	}
	return &anthropicImage{Type: "base64", MediaType: mime, Data: data}, true
}

// Chat starts a Messages API completion and streams normalized Chunks.
func (p *Anthropic) Chat(ctx context.Context, req Request) (<-chan Chunk, error) {
	if p.baseURL == "" {
		return nil, errors.New("anthropic: base_url is not configured")
	}
	body, err := p.buildBody(req)
	if err != nil {
		return nil, fmt.Errorf("anthropic: encode request: %w", err)
	}
	var (
		resp    *http.Response
		lastErr error
	)
	for attempt := 0; attempt <= maxChatRetries; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(p.retryBase << (attempt - 1))
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/messages", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "application/json, text/event-stream")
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
			lastErr = errors.New("anthropic: chat request failed")
		}
		return nil, lastErr
	}

	out := make(chan Chunk, 32)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer resp.Body.Close()
		defer close(out)
		if req.Stream {
			p.consumeStream(ctx, resp.Body, out)
			return
		}
		p.consumeOnce(resp.Body, out)
	}()
	return out, nil
}

func (p *Anthropic) consumeOnce(body io.Reader, out chan<- Chunk) {
	var payload struct {
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
		Usage      struct {
			InputTokens         int `json:"input_tokens"`
			OutputTokens        int `json:"output_tokens"`
			CacheReadInputTokens int `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 8<<20)).Decode(&payload); err != nil {
		out <- Chunk{Done: true, Finish: "error", Err: fmt.Errorf("anthropic: decode response: %w", err)}
		return
	}
	toolIdx := 0
	for _, block := range payload.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				out <- Chunk{DeltaText: block.Text}
			}
		case "thinking":
			if block.Thinking != "" {
				out <- Chunk{Reasoning: block.Thinking}
			}
		case "tool_use":
			args := string(block.Input)
			if args == "" {
				args = "{}"
			}
			out <- Chunk{ToolCall: &ToolCallDelta{
				Index:     toolIdx,
				ID:        block.ID,
				Name:      block.Name,
				Arguments: args,
			}}
			toolIdx++
		}
	}
	out <- Chunk{
		Done:   true,
		Finish: anthropicStopReason(payload.StopReason),
		Usage: &Usage{
			InputTokens:  payload.Usage.InputTokens,
			OutputTokens: payload.Usage.OutputTokens,
			CachedTokens: payload.Usage.CacheReadInputTokens,
		},
	}
}

func anthropicStopReason(reason string) string {
	switch reason {
	case "tool_use":
		return "tool_calls"
	case "max_tokens":
		return "length"
	case "":
		return "stop"
	default:
		return "stop"
	}
}

func (p *Anthropic) consumeStream(ctx context.Context, body io.Reader, out chan<- Chunk) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	blockToTool := map[int]int{}
	toolCount := 0
	finish := "stop"
	usage := Usage{}

	emit := func(c Chunk) bool {
		select {
		case out <- c:
			return true
		case <-ctx.Done():
			return false
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev struct {
			Type string `json:"type"`
			// message_start / message_delta
			Message struct {
				Usage struct {
					InputTokens          int `json:"input_tokens"`
					CacheReadInputTokens int `json:"cache_read_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Usage *struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
			Delta *struct {
				Type         string          `json:"type"`
				Text         string          `json:"text"`
				Thinking     string          `json:"thinking"`
				PartialJSON  string          `json:"partial_json"`
				StopReason   string          `json:"stop_reason"`
				InputTokens  int             `json:"input_tokens"`
				OutputTokens int             `json:"output_tokens"`
			} `json:"delta"`
			Index         int `json:"index"`
			ContentBlock  *struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			emit(Chunk{Done: true, Finish: "error", Err: fmt.Errorf("anthropic: decode event: %w", err)})
			return
		}
		switch ev.Type {
		case "message_start":
			usage.InputTokens = ev.Message.Usage.InputTokens
			usage.CachedTokens = ev.Message.Usage.CacheReadInputTokens
		case "content_block_start":
			if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" {
				blockToTool[ev.Index] = toolCount
				if !emit(Chunk{ToolCall: &ToolCallDelta{
					Index: toolCount,
					ID:    ev.ContentBlock.ID,
					Name:  ev.ContentBlock.Name,
				}}) {
					return
				}
				toolCount++
			}
		case "content_block_delta":
			if ev.Delta == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" && !emit(Chunk{DeltaText: ev.Delta.Text}) {
					return
				}
			case "thinking_delta":
				if ev.Delta.Thinking != "" && !emit(Chunk{Reasoning: ev.Delta.Thinking}) {
					return
				}
			case "input_json_delta":
				idx, ok := blockToTool[ev.Index]
				if ok && ev.Delta.PartialJSON != "" {
					if !emit(Chunk{ToolCall: &ToolCallDelta{Index: idx, Arguments: ev.Delta.PartialJSON}}) {
						return
					}
				}
			}
		case "message_delta":
			if ev.Delta != nil {
				if ev.Delta.StopReason != "" {
					finish = anthropicStopReason(ev.Delta.StopReason)
				}
				usage.OutputTokens += ev.Delta.OutputTokens
			}
			if ev.Usage != nil && ev.Usage.OutputTokens > usage.OutputTokens {
				usage.OutputTokens = ev.Usage.OutputTokens
			}
		case "error":
			msg := "unknown error"
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
			}
			emit(Chunk{Done: true, Finish: "error", Err: fmt.Errorf("anthropic: %s", msg)})
			return
		case "message_stop":
			u := usage
			if !emit(Chunk{Done: true, Finish: finish, Usage: &u}) {
				return
			}
			return
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		emit(Chunk{Done: true, Finish: "error", Err: err})
		return
	}
	if ctx.Err() == nil {
		// Some gateways omit message_stop even after message_delta or tool calls.
		u := usage
		emit(Chunk{Done: true, Finish: finish, Usage: &u})
	}
}
