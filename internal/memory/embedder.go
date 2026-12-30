package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"
)

const (
	defaultEmbedTimeout = 30 * time.Second
	maxEmbedResponse    = 32 << 20
	maxEmbedErrorBody   = 512
)

// EmbedderOptions configures the OpenAI-compatible /embeddings client.
type EmbedderOptions struct {
	BaseURL    string
	APIKey     string
	Model      string
	Dims       int
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// OpenAIEmbedder calls an OpenAI-compatible embeddings endpoint.
type OpenAIEmbedder struct {
	baseURL string
	apiKey  string
	model   string
	dims    int
	client  *http.Client
	log     *slog.Logger
}

// NewOpenAIEmbedder builds an embedder. Timeout applies when HTTPClient is
// nil.
func NewOpenAIEmbedder(opts EmbedderOptions) *OpenAIEmbedder {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultEmbedTimeout}
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	return &OpenAIEmbedder{
		baseURL: strings.TrimRight(opts.BaseURL, "/"),
		apiKey:  opts.APIKey,
		model:   opts.Model,
		dims:    opts.Dims,
		client:  client,
		log:     log,
	}
}

func (e *OpenAIEmbedder) Model() string { return e.model }
func (e *OpenAIEmbedder) Dims() int     { return e.dims }

func (e *OpenAIEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if e.baseURL == "" || e.model == "" {
		return nil, fmt.Errorf("embedder: base_url and model are required")
	}
	body, err := json.Marshal(struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}{Model: e.model, Input: texts})
	if err != nil {
		return nil, fmt.Errorf("embedder: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("embedder: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if e.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.apiKey)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embedder: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxEmbedErrorBody))
		return nil, fmt.Errorf("embedder: http %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxEmbedResponse)).Decode(&out); err != nil {
		return nil, fmt.Errorf("embedder: decode response: %w", err)
	}
	if len(out.Data) != len(texts) {
		return nil, fmt.Errorf("embedder: got %d embeddings for %d inputs", len(out.Data), len(texts))
	}
	vectors := make([][]float32, len(texts))
	seen := make([]bool, len(texts))
	for _, d := range out.Data {
		idx := d.Index
		if idx < 0 || idx >= len(texts) {
			return nil, fmt.Errorf("embedder: response index %d out of range", d.Index)
		}
		if seen[idx] {
			return nil, fmt.Errorf("embedder: duplicate response index %d", idx)
		}
		if e.dims > 0 && len(d.Embedding) != e.dims {
			return nil, fmt.Errorf("embedder: vector dims %d, want %d", len(d.Embedding), e.dims)
		}
		if len(d.Embedding) == 0 {
			return nil, fmt.Errorf("embedder: empty embedding at index %d", idx)
		}
		for _, v := range d.Embedding {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				return nil, fmt.Errorf("embedder: non-finite value at index %d", idx)
			}
		}
		vectors[idx] = d.Embedding
		seen[idx] = true
	}
	return vectors, nil
}
