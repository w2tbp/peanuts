package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	DefaultTimeout = 60 * time.Second
	maxAudioBytes  = 10 << 20
	maxErrorBody   = 4096
)

// APIError is returned for non-2xx responses from an OpenAI-compatible audio
// endpoint.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("tts: http %d", e.Status)
	}
	return fmt.Sprintf("tts: http %d: %s", e.Status, e.Message)
}

type OpenAIOptions struct {
	Name       string
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
	Timeout    time.Duration
	MaxBytes   int64
	Logger     *slog.Logger
}

// OpenAI calls POST {base_url}/audio/speech on an OpenAI-compatible server.
type OpenAI struct {
	name     string
	baseURL  string
	apiKey   string
	client   *http.Client
	timeout  time.Duration
	maxBytes int64
	log      *slog.Logger
}

func NewOpenAI(opts OpenAIOptions) *OpenAI {
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{}
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = maxAudioBytes
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &OpenAI{
		name:     opts.Name,
		baseURL:  strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/"),
		apiKey:   opts.APIKey,
		client:   opts.HTTPClient,
		timeout:  opts.Timeout,
		maxBytes: opts.MaxBytes,
		log:      opts.Logger,
	}
}

func (p *OpenAI) endpoint(path string) string { return p.baseURL + path }

func (p *OpenAI) Synthesize(ctx context.Context, req Request) (Audio, error) {
	if p == nil || p.baseURL == "" {
		return Audio{}, fmt.Errorf("%w: base_url is not configured", ErrCallFailed)
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return Audio{}, ErrEmptyText
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "mp3"
	}
	mime, _, ok := FormatInfo(format)
	if !ok {
		return Audio{}, ErrUnsupportedFormat
	}
	body := map[string]any{
		"model":           req.Model,
		"input":           text,
		"voice":           req.Voice,
		"response_format": format,
	}
	if req.Speed > 0 {
		body["speed"] = req.Speed
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return Audio{}, fmt.Errorf("%w: %v", ErrCallFailed, err)
	}
	callCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, p.endpoint("/audio/speech"), bytes.NewReader(payload))
	if err != nil {
		return Audio{}, fmt.Errorf("%w: %v", ErrCallFailed, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "audio/*")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	resp, err := p.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return Audio{}, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return Audio{}, fmt.Errorf("%w: %v", ErrTimeout, err)
		}
		return Audio{}, fmt.Errorf("%w: %v", ErrCallFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		apiErr := &APIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(msg))}
		return Audio{}, fmt.Errorf("%w: %w", ErrCallFailed, apiErr)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, p.maxBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return Audio{}, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return Audio{}, fmt.Errorf("%w: %v", ErrTimeout, err)
		}
		return Audio{}, fmt.Errorf("%w: read response: %v", ErrCallFailed, err)
	}
	if len(data) == 0 {
		return Audio{}, ErrEmptyAudio
	}
	if int64(len(data)) > p.maxBytes {
		return Audio{}, ErrAudioTooLarge
	}
	respMIME := strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0])
	if !strings.HasPrefix(respMIME, "audio/") {
		respMIME = mime
	}
	return Audio{Data: data, MIME: respMIME}, nil
}
