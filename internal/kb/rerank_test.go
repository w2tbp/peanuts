package kb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNormalizeRerankEndpoint(t *testing.T) {
	cases := map[string]string{
		"https://api.siliconflow.cn":           "https://api.siliconflow.cn/v1/rerank",
		"https://api.siliconflow.cn/":          "https://api.siliconflow.cn/v1/rerank",
		"https://api.siliconflow.cn/v1":        "https://api.siliconflow.cn/v1/rerank",
		"https://api.siliconflow.cn/v1/":       "https://api.siliconflow.cn/v1/rerank",
		"https://api.siliconflow.cn/v1/rerank": "https://api.siliconflow.cn/v1/rerank",
	}
	for in, want := range cases {
		if got := normalizeRerankEndpoint(in); got != want {
			t.Errorf("normalizeRerankEndpoint(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSiliconFlowRerankerSuccess(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"index": 1, "relevance_score": 0.92},
				{"index": 0, "relevance_score": 0.45},
			},
		})
	}))
	defer srv.Close()

	// Test both without /v1 and with /v1 base_url.
	for _, base := range []string{srv.URL, srv.URL + "/v1"} {
		client := NewSiliconFlowReranker(SiliconFlowRerankerOptions{
			BaseURL: base,
			APIKey:  "sf-test-key",
			Model:   DefaultRerankModel,
		})
		res, err := client.Rerank(context.Background(), "主角是谁", []string{"无关段落", "林明是本书主角"}, 2)
		if err != nil {
			t.Fatalf("base=%s Rerank error: %v", base, err)
		}
		if gotPath != "/v1/rerank" {
			t.Errorf("base=%s path = %q, want /v1/rerank", base, gotPath)
		}
		if gotAuth != "Bearer sf-test-key" {
			t.Errorf("auth = %q, want Bearer sf-test-key", gotAuth)
		}
		if gotBody["model"] != DefaultRerankModel {
			t.Errorf("model = %v, want %s", gotBody["model"], DefaultRerankModel)
		}
		if len(res) != 2 || res[0].Index != 1 || res[0].Score != 0.92 {
			t.Fatalf("unexpected rerank results: %+v", res)
		}
	}
}

func TestSiliconFlowRerankerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer srv.Close()

	client := NewSiliconFlowReranker(SiliconFlowRerankerOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sf-key",
	})
	_, err := client.Rerank(context.Background(), "query", []string{"doc1"}, 1)
	if err == nil {
		t.Fatal("expected error on HTTP 429, got nil")
	}
}
