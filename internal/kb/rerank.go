package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	defaultRerankTimeout = 15 * time.Second
	maxRerankResponse    = 4 << 20
	maxRerankErrorBody   = 512
	DefaultRerankModel   = "BAAI/bge-reranker-v2-m3"
)

// RerankResult is one scored document index returned by a Reranker.
type RerankResult struct {
	Index int
	Score float64
}

// Reranker re-scores candidate passages against a query.
type Reranker interface {
	Rerank(ctx context.Context, query string, docs []string, topN int) ([]RerankResult, error)
}

// SiliconFlowRerankerOptions configures the SiliconFlow POST /v1/rerank client.
type SiliconFlowRerankerOptions struct {
	BaseURL    string
	APIKey     string
	Model      string
	HTTPClient *http.Client
}

// SiliconFlowReranker calls SiliconFlow's /v1/rerank endpoint.
type SiliconFlowReranker struct {
	endpoint string
	apiKey   string
	model    string
	client   *http.Client
}

// NewSiliconFlowReranker constructs a reranker client, normalizing baseURL so
// inputs with or without trailing "/v1" or "/rerank" resolve cleanly.
func NewSiliconFlowReranker(opts SiliconFlowRerankerOptions) *SiliconFlowReranker {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultRerankTimeout}
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = DefaultRerankModel
	}
	return &SiliconFlowReranker{
		endpoint: normalizeRerankEndpoint(opts.BaseURL),
		apiKey:   strings.TrimSpace(opts.APIKey),
		model:    model,
		client:   client,
	}
}

func normalizeRerankEndpoint(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if b == "" {
		return ""
	}
	if strings.HasSuffix(b, "/rerank") {
		return b
	}
	if strings.HasSuffix(b, "/v1") {
		return b + "/rerank"
	}
	return b + "/v1/rerank"
}

func (r *SiliconFlowReranker) Rerank(ctx context.Context, query string, docs []string, topN int) ([]RerankResult, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	if r.endpoint == "" || r.model == "" {
		return nil, fmt.Errorf("rerank: base_url and model are required")
	}
	if topN <= 0 || topN > len(docs) {
		topN = len(docs)
	}
	payload := struct {
		Model           string   `json:"model"`
		Query           string   `json:"query"`
		Documents       []string `json:"documents"`
		TopN            int      `json:"top_n"`
		ReturnDocuments bool     `json:"return_documents"`
	}{
		Model:           r.model,
		Query:           query,
		Documents:       docs,
		TopN:            topN,
		ReturnDocuments: false,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("rerank: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("rerank: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if r.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.apiKey)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxRerankErrorBody))
		return nil, fmt.Errorf("rerank: http %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var out struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRerankResponse)).Decode(&out); err != nil {
		return nil, fmt.Errorf("rerank: decode response: %w", err)
	}

	seen := make(map[int]bool, len(out.Results))
	res := make([]RerankResult, 0, len(out.Results))
	for _, item := range out.Results {
		if item.Index < 0 || item.Index >= len(docs) || seen[item.Index] {
			continue
		}
		seen[item.Index] = true
		res = append(res, RerankResult{
			Index: item.Index,
			Score: item.RelevanceScore,
		})
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].Score != res[j].Score {
			return res[i].Score > res[j].Score
		}
		return res[i].Index < res[j].Index
	})
	if len(res) > topN {
		res = res[:topN]
	}
	return res, nil
}
