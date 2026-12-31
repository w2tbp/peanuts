package kb_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"peanuts/internal/kb"
	"peanuts/internal/storage"
)

type fakeEmbedder struct {
	fail429Count atomic.Int32
	batches      []int
	fn           func(text string) []float32
}

func (f *fakeEmbedder) Model() string { return "BAAI/bge-m3" }
func (f *fakeEmbedder) Dims() int     { return 3 }

func (f *fakeEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if f.fail429Count.Add(-1) >= 0 {
		return nil, fmt.Errorf("embedder: http 429: too many requests")
	}
	f.batches = append(f.batches, len(texts))
	out := make([][]float32, len(texts))
	for i, t := range texts {
		if f.fn != nil {
			out[i] = f.fn(t)
		} else {
			out[i] = []float32{1, 0, 0}
		}
	}
	return out, nil
}

type fakeReranker struct {
	err error
	fn  func(query string, docs []string, topN int) []kb.RerankResult
}

func (f *fakeReranker) Rerank(ctx context.Context, query string, docs []string, topN int) ([]kb.RerankResult, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.fn(query, docs, topN), nil
}

func TestServiceBatchingRetryRRFAndRerank(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	emb := &fakeEmbedder{
		fn: func(text string) []float32 {
			if strings.Contains(text, "星核") {
				return []float32{1, 0, 0}
			}
			return []float32{0, 1, 0}
		},
	}
	emb.fail429Count.Store(2) // fail twice with 429, succeed on 3rd attempt

	rr := &fakeReranker{
		fn: func(query string, docs []string, topN int) []kb.RerankResult {
			// Reverse order to prove reranker took effect.
			out := make([]kb.RerankResult, 0, len(docs))
			for i := len(docs) - 1; i >= 0; i-- {
				out = append(out, kb.RerankResult{Index: i, Score: float64(len(docs) - i)})
			}
			if len(out) > topN {
				out = out[:topN]
			}
			return out
		},
	}

	svc := kb.NewService(kb.Options{
		Store:        db,
		Embedder:     emb,
		Reranker:     rr,
		ChunkSize:    60,
		ChunkOverlap: 10,
		BatchSize:    2,
		RetryDelay:   time.Millisecond,
	})
	defer svc.Close()

	content := strings.Join([]string{
		"第一章 初识",
		"林明在学院门口遇见苏雪，两人聊起了普通的日常。",
		"第二章 秘密",
		"地下室里藏着发蓝光的星核，林明决定保护它。",
		"第三章 远行",
		"他们带着星核踏上了前往北方雪原的旅途。",
	}, "\n")

	ctx := context.Background()
	imp, err := svc.ImportSync(ctx, kb.ImportRequest{
		KBID:    "default",
		Title:   "星辰录",
		Content: content,
	})
	if err != nil {
		t.Fatalf("ImportSync: %v", err)
	}
	if imp.Skipped || imp.Doc.Status != kb.StatusReady || imp.Doc.TotalChunks != 3 {
		t.Fatalf("unexpected import result: %+v", imp)
	}
	// BatchSize=2 for 3 chunks -> batches [2, 1].
	if len(emb.batches) != 2 || emb.batches[0] != 2 || emb.batches[1] != 1 {
		t.Fatalf("unexpected embedder batches: %v, want [2 1]", emb.batches)
	}

	// Duplicate import with same hash should skip.
	dup, err := svc.ImportSync(ctx, kb.ImportRequest{
		KBID:    "default",
		Title:   "星辰录",
		Content: content,
	})
	if err != nil || !dup.Skipped || dup.Doc.ID != imp.Doc.ID {
		t.Fatalf("expected duplicate import skipped, got %+v err=%v", dup, err)
	}

	// Search with reranker active.
	res, err := svc.Search(ctx, kb.Query{KBID: "default", Text: "星核在哪", TopK: 2})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if !res.Reranked || len(res.Hits) == 0 {
		t.Fatalf("expected reranked hits, got %+v", res)
	}
	formatted := kb.FormatResult(res)
	if !strings.Contains(formatted, "[星辰录 · ") {
		t.Errorf("formatted output missing source header: %s", formatted)
	}

	// Reranker failure should gracefully fall back to RRF without error.
	rr.err = errors.New("rerank timeout")
	resFallback, err := svc.Search(ctx, kb.Query{KBID: "default", Text: "星核", TopK: 2})
	if err != nil {
		t.Fatalf("Search with rerank failure should not error: %v", err)
	}
	if resFallback.Reranked || !resFallback.RerankSkip || len(resFallback.Hits) == 0 {
		t.Fatalf("expected RRF fallback, got %+v", resFallback)
	}
}

func TestServiceDegradedWithoutEmbedder(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	svc := kb.NewService(kb.Options{
		Store:    db,
		Embedder: nil,
	})
	defer svc.Close()

	ctx := context.Background()
	_, err = svc.ImportSync(ctx, kb.ImportRequest{
		Title:   "设定集",
		Content: "第一章 世界观\n风之国度位于大陆最西端，由风神守护。",
	})
	if err != nil {
		t.Fatalf("ImportSync without embedder: %v", err)
	}

	res, err := svc.Search(ctx, kb.Query{Text: "风之国度", TopK: 3})
	if err != nil {
		t.Fatalf("Search without embedder: %v", err)
	}
	if !res.Degraded || len(res.Hits) != 1 {
		t.Fatalf("expected degraded keyword hit, got %+v", res)
	}
}
