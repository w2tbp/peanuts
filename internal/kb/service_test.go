package kb_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

type timeoutNetErr struct{}

func (timeoutNetErr) Error() string   { return "i/o timeout" }
func (timeoutNetErr) Timeout() bool   { return true }
func (timeoutNetErr) Temporary() bool { return true }

type sequenceEmbedder struct {
	model string
	dims  int
	errs  []error
	calls atomic.Int32
	block chan struct{}
	vec   []float32
}

func (s *sequenceEmbedder) Model() string { return s.model }
func (s *sequenceEmbedder) Dims() int     { return s.dims }
func (s *sequenceEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	idx := int(s.calls.Add(1)) - 1
	if idx < len(s.errs) && s.errs[idx] != nil {
		return nil, s.errs[idx]
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		if len(s.vec) > 0 {
			out[i] = s.vec
		} else {
			out[i] = []float32{1, 0, 0}
		}
	}
	return out, nil
}

func TestValidKBIDAndPathTraversalRejected(t *testing.T) {
	for _, bad := range []string{"../evil", "..", "a/b", `a\b`, "-start", "_start", "has space", "", strings.Repeat("a", 65)} {
		if kb.ValidKBID(bad) {
			t.Errorf("ValidKBID(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"default", "novel-1", "Bot_KB_01", "a"} {
		if !kb.ValidKBID(good) {
			t.Errorf("ValidKBID(%q) = false, want true", good)
		}
	}

	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	svc := kb.NewService(kb.Options{Store: db, DataDir: t.TempDir()})
	defer svc.Close()

	if _, err := svc.ImportSync(context.Background(), kb.ImportRequest{
		KBID:    "../evil",
		Title:   "bad",
		Content: "第一章 测试\n正文内容",
	}); err == nil {
		t.Fatal("expected ImportSync to reject ../evil kb_id")
	}
}

func TestDuplicateImportSkippedWhileIndexingAndReindexRejectsConcurrent(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	tmpDir := t.TempDir()
	srcPath := filepath.Join(tmpDir, "novel.txt")
	content := "第一章 启程\n林明走进学院大门。"
	if err := os.WriteFile(srcPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write source file: %v", err)
	}

	unblock := make(chan struct{})
	emb := &sequenceEmbedder{model: "BAAI/bge-m3", dims: 3, block: unblock}
	svc := kb.NewService(kb.Options{
		Store:      db,
		Embedder:   emb,
		DataDir:    tmpDir,
		RetryDelay: time.Millisecond,
	})
	defer svc.Close()

	ctx := context.Background()
	first, err := svc.ImportAsync(ctx, kb.ImportRequest{
		KBID:       "default",
		Title:      "测试小说",
		SourcePath: srcPath,
	})
	if err != nil || first.Skipped {
		t.Fatalf("first ImportAsync = (%+v, %v)", first, err)
	}

	// Duplicate import while status == indexing must be skipped.
	dup, err := svc.ImportAsync(ctx, kb.ImportRequest{
		KBID:       "default",
		Title:      "测试小说",
		SourcePath: srcPath,
	})
	if err != nil || !dup.Skipped || dup.Doc.ID != first.Doc.ID {
		t.Fatalf("expected indexing duplicate skipped, got (%+v, %v)", dup, err)
	}

	// Reindex while status == indexing / inFlight must be rejected.
	if _, err := svc.Reindex(ctx, first.Doc.ID); !errors.Is(err, kb.ErrAlreadyIndexing) {
		t.Fatalf("expected ErrAlreadyIndexing while indexing, got %v", err)
	}

	close(unblock)
	// Wait until indexing completes.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		doc, ok, _ := svc.GetDoc(ctx, first.Doc.ID)
		if ok && doc.Status == kb.StatusReady {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Now start a blocked reindex and verify concurrent second reindex is rejected.
	unblock2 := make(chan struct{})
	emb.block = unblock2
	if _, err := svc.Reindex(ctx, first.Doc.ID); err != nil {
		t.Fatalf("first Reindex after ready: %v", err)
	}
	if _, err := svc.Reindex(ctx, first.Doc.ID); !errors.Is(err, kb.ErrAlreadyIndexing) {
		t.Fatalf("expected ErrAlreadyIndexing on concurrent Reindex, got %v", err)
	}
	close(unblock2)
}

func TestEmbedRetryOnEOFAndTimeout(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	emb := &sequenceEmbedder{
		model: "BAAI/bge-m3",
		dims:  3,
		errs: []error{
			fmt.Errorf("embedder: request failed: %w", io.EOF),
			fmt.Errorf("embedder: request failed: %w", timeoutNetErr{}),
		},
	}
	svc := kb.NewService(kb.Options{
		Store:      db,
		Embedder:   emb,
		RetryDelay: time.Millisecond,
	})
	defer svc.Close()

	res, err := svc.ImportSync(context.Background(), kb.ImportRequest{
		Title:   "瞬时错误重试",
		Content: "第一章 测试\n验证 EOF 与超时重试。",
	})
	if err != nil {
		t.Fatalf("ImportSync should succeed after EOF and timeout retries, got: %v", err)
	}
	if res.Doc.Status != kb.StatusReady {
		t.Fatalf("doc status = %q, want ready", res.Doc.Status)
	}
	if emb.calls.Load() != 3 {
		t.Fatalf("embedder calls = %d, want 3 (2 failures + 1 success)", emb.calls.Load())
	}
}

func TestVectorScanSkipsMismatchedModelAndDims(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	ctx := context.Background()

	docID, err := db.CreateKBDoc(ctx, kb.Doc{
		KBID:        "default",
		Title:       "混用检测",
		ContentHash: "hash-mismatch",
		Status:      kb.StatusReady,
	})
	if err != nil {
		t.Fatalf("CreateKBDoc: %v", err)
	}
	if err := db.InsertKBChunks(ctx, []kb.Chunk{
		{
			DocID:      docID,
			KBID:       "default",
			ChapterNum: 1,
			ChunkIndex: 0,
			Text:       "旧模型同维度段落",
			Vector:     []float32{1, 0, 0},
			EmbedModel: "old-model",
			Dims:       3,
		},
		{
			DocID:      docID,
			KBID:       "default",
			ChapterNum: 1,
			ChunkIndex: 1,
			Text:       "不同维度段落",
			Vector:     []float32{1, 0, 0, 0},
			EmbedModel: "BAAI/bge-m3",
			Dims:       4,
		},
		{
			DocID:      docID,
			KBID:       "default",
			ChapterNum: 1,
			ChunkIndex: 2,
			Text:       "匹配模型与维度段落",
			Vector:     []float32{1, 0, 0},
			EmbedModel: "BAAI/bge-m3",
			Dims:       3,
		},
	}); err != nil {
		t.Fatalf("InsertKBChunks: %v", err)
	}

	emb := &sequenceEmbedder{
		model: "BAAI/bge-m3",
		dims:  3,
		vec:   []float32{1, 0, 0},
	}
	svc := kb.NewService(kb.Options{
		Store:    db,
		Embedder: emb,
	})
	defer svc.Close()

	// Query text does not match any chunk via keywords, so hits come purely from vector scan.
	res, err := svc.Search(ctx, kb.Query{
		KBID: "default",
		Text: "完全不重合的语义查询",
		TopK: 5,
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Chunk.Text != "匹配模型与维度段落" {
		t.Fatalf("expected only matching model+dims chunk, got %+v", res.Hits)
	}
}
