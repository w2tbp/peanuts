package memory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAIEmbedderSuccessOutOfOrder(t *testing.T) {
	var (
		gotPath   string
		gotAuth   string
		gotModel  string
		gotInputs []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var body struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		gotModel = body.Model
		gotInputs = body.Input
		w.Header().Set("Content-Type", "application/json")
		// respond out of order on purpose
		_, _ = w.Write([]byte(`{"data":[{"index":1,"embedding":[0,1]},{"index":0,"embedding":[1,0]}]}`))
	}))
	defer srv.Close()

	emb := NewOpenAIEmbedder(EmbedderOptions{
		BaseURL: srv.URL + "/v1/",
		APIKey:  "secret-key",
		Model:   "text-embed",
		Dims:    2,
	})
	if emb.Model() != "text-embed" || emb.Dims() != 2 {
		t.Fatalf("model/dims = %s/%d", emb.Model(), emb.Dims())
	}
	vecs, err := emb.Embed(context.Background(), []string{"甲", "乙"})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if gotPath != "/v1/embeddings" || gotAuth != "Bearer secret-key" || gotModel != "text-embed" {
		t.Errorf("request = path %q auth %q model %q", gotPath, gotAuth, gotModel)
	}
	if len(gotInputs) != 2 || gotInputs[0] != "甲" || gotInputs[1] != "乙" {
		t.Errorf("inputs = %v", gotInputs)
	}
	if len(vecs) != 2 || vecs[0][0] != 1 || vecs[0][1] != 0 || vecs[1][0] != 0 || vecs[1][1] != 1 {
		t.Errorf("vectors not aligned by index: %v", vecs)
	}
}

func TestOpenAIEmbedderNoKeyEmptyInputAndMissingConfig(t *testing.T) {
	var sawAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization") != ""
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1]}]}`))
	}))
	defer srv.Close()

	emb := NewOpenAIEmbedder(EmbedderOptions{BaseURL: srv.URL, Model: "m"})
	out, err := emb.Embed(context.Background(), nil)
	if err != nil || len(out) != 0 {
		t.Fatalf("empty input = %v, %v", out, err)
	}
	if _, err := emb.Embed(context.Background(), []string{"x"}); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if sawAuth {
		t.Errorf("no Authorization header expected without api key")
	}
	if _, err := NewOpenAIEmbedder(EmbedderOptions{Model: "m"}).Embed(context.Background(), []string{"x"}); err == nil {
		t.Errorf("expected error for empty base_url")
	}
	if _, err := NewOpenAIEmbedder(EmbedderOptions{BaseURL: srv.URL}).Embed(context.Background(), []string{"x"}); err == nil {
		t.Errorf("expected error for empty model")
	}
}

func TestOpenAIEmbedderErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
		code int
		dims int
	}{
		{"http error", "boom", http.StatusInternalServerError, 0},
		{"bad json", "{", http.StatusOK, 0},
		{"wrong count", `{"data":[{"index":0,"embedding":[1]}]}`, http.StatusOK, 0},
		{"index out of range", `{"data":[{"index":5,"embedding":[1]},{"index":0,"embedding":[1]}]}`, http.StatusOK, 0},
		{"duplicate index", `{"data":[{"index":1,"embedding":[1]},{"index":1,"embedding":[1]}]}`, http.StatusOK, 0},
		{"negative index", `{"data":[{"index":-1,"embedding":[1]},{"index":0,"embedding":[1]}]}`, http.StatusOK, 0},
		{"dims mismatch", `{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[1,2,3]}]}`, http.StatusOK, 2},
		{"empty embedding", `{"data":[{"index":0,"embedding":[]},{"index":1,"embedding":[1]}]}`, http.StatusOK, 0},
		{"nan value", `{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":["NaN"]}]}`, http.StatusOK, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			emb := NewOpenAIEmbedder(EmbedderOptions{BaseURL: srv.URL, Model: "m", Dims: tc.dims})
			if _, err := emb.Embed(context.Background(), []string{"a", "b"}); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestOpenAIEmbedderHTTPErrorBodyBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(strings.Repeat("x", maxEmbedErrorBody*4)))
	}))
	defer srv.Close()
	emb := NewOpenAIEmbedder(EmbedderOptions{BaseURL: srv.URL, Model: "m"})
	_, err := emb.Embed(context.Background(), []string{"a"})
	if err == nil {
		t.Fatal("expected error")
	}
	if len(err.Error()) > maxEmbedErrorBody+64 {
		t.Errorf("error body not bounded: %d chars", len(err.Error()))
	}
}

func TestOpenAIEmbedderRejectsInfiniteValues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1e999]}]}`))
	}))
	defer srv.Close()
	emb := NewOpenAIEmbedder(EmbedderOptions{BaseURL: srv.URL, Model: "m"})
	if _, err := emb.Embed(context.Background(), []string{"a"}); err == nil {
		t.Fatalf("expected non-finite rejection")
	}
}
