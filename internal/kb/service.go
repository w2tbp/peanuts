package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"peanuts/internal/memory"
)

const (
	maxEmbedRetries   = 3
	defaultRetryDelay = 500 * time.Millisecond
)

// Options configures a KB Service.
type Options struct {
	Store        Store
	Embedder     memory.Embedder
	Reranker     Reranker
	DataDir      string // optional directory to persist uploaded source files for reindex
	ChunkSize    int
	ChunkOverlap int
	BatchSize    int
	RerankTopN   int
	RRFK         int
	Enabled      func() bool
	RetryDelay   time.Duration // base backoff for 429/5xx retries; defaults to 500ms
	Logger       *slog.Logger
}

// ImportRequest describes a document to import into the knowledge base.
type ImportRequest struct {
	KBID       string
	Title      string
	SourcePath string
	Content    string
}

// ImportResult is returned by ImportSync / ImportAsync.
type ImportResult struct {
	Doc     Doc
	Skipped bool // true when an identical ready document already exists
}

// Service manages knowledge base ingestion, indexing and hybrid retrieval.
type Service struct {
	store        Store
	embedder     memory.Embedder
	reranker     Reranker
	dataDir      string
	chunkSize    int
	chunkOverlap int
	batchSize    int
	rerankTopN   int
	rrfK         int
	enabled      func() bool
	retryDelay   time.Duration
	log          *slog.Logger

	bgCtx    context.Context
	bgCancel context.CancelFunc
	wg       sync.WaitGroup
	mu       sync.Mutex
	inFlight map[int64]bool
}

func NewService(opts Options) *Service {
	chunkSize := opts.ChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}
	chunkOverlap := opts.ChunkOverlap
	if chunkOverlap <= 0 {
		chunkOverlap = DefaultChunkOverlap
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultBatchSize
	}
	rerankTopN := opts.RerankTopN
	if rerankTopN <= 0 {
		rerankTopN = DefaultRerankTopN
	}
	rrfK := opts.RRFK
	if rrfK <= 0 {
		rrfK = DefaultRRFK
	}
	retryDelay := opts.RetryDelay
	if retryDelay <= 0 {
		retryDelay = defaultRetryDelay
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Service{
		store:        opts.Store,
		embedder:     opts.Embedder,
		reranker:     opts.Reranker,
		dataDir:      opts.DataDir,
		chunkSize:    chunkSize,
		chunkOverlap: chunkOverlap,
		batchSize:    batchSize,
		rerankTopN:   rerankTopN,
		rrfK:         rrfK,
		enabled:      opts.Enabled,
		retryDelay:   retryDelay,
		log:          log,
		bgCtx:        bgCtx,
		bgCancel:     bgCancel,
		inFlight:     make(map[int64]bool),
	}
}

func (s *Service) tryAcquireInFlight(docID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight[docID] {
		return false
	}
	s.inFlight[docID] = true
	return true
}

func (s *Service) releaseInFlight(docID int64) {
	s.mu.Lock()
	delete(s.inFlight, docID)
	s.mu.Unlock()
}

// Enabled reports whether KB RAG is currently enabled.
func (s *Service) Enabled() bool {
	if s == nil {
		return false
	}
	if s.enabled == nil {
		return true
	}
	return s.enabled()
}

// Close cancels background indexing jobs and waits for them to exit.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.bgCancel()
	s.wg.Wait()
}

// ListDocs returns documents in kbID (or all KBs when kbID is empty).
func (s *Service) ListDocs(ctx context.Context, kbID string) ([]Doc, error) {
	if s.store == nil {
		return nil, fmt.Errorf("kb: store not configured")
	}
	return s.store.ListKBDocs(ctx, kbID)
}

// GetDoc returns one document by ID.
func (s *Service) GetDoc(ctx context.Context, id int64) (Doc, bool, error) {
	if s.store == nil {
		return Doc{}, false, fmt.Errorf("kb: store not configured")
	}
	return s.store.GetKBDoc(ctx, id)
}

// DeleteDoc removes a document and all of its chunks.
func (s *Service) DeleteDoc(ctx context.Context, id int64) error {
	if s.store == nil {
		return fmt.Errorf("kb: store not configured")
	}
	doc, ok, err := s.store.GetKBDoc(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	if _, err := s.store.DeleteKBDoc(ctx, id); err != nil {
		return err
	}
	// Remove managed copy under dataDir if any.
	if s.dataDir != "" && doc.SourcePath != "" {
		managedPrefix := filepath.Clean(filepath.Join(s.dataDir, "sources")) + string(filepath.Separator)
		if strings.HasPrefix(filepath.Clean(doc.SourcePath), managedPrefix) {
			_ = os.Remove(doc.SourcePath)
		}
	}
	return nil
}

// ImportSync imports and indexes a document synchronously (useful for CLI/tests).
func (s *Service) ImportSync(ctx context.Context, req ImportRequest) (ImportResult, error) {
	doc, content, skipped, err := s.prepareImport(ctx, req)
	if err != nil || skipped {
		return ImportResult{Doc: doc, Skipped: skipped}, err
	}
	if err := s.indexDocument(ctx, doc.ID, doc.KBID, content); err != nil {
		return ImportResult{Doc: doc}, err
	}
	updated, ok, err := s.store.GetKBDoc(ctx, doc.ID)
	if err == nil && ok {
		doc = updated
	}
	return ImportResult{Doc: doc}, nil
}

// ImportAsync creates the document record and indexes chunks in the background.
func (s *Service) ImportAsync(ctx context.Context, req ImportRequest) (ImportResult, error) {
	doc, content, skipped, err := s.prepareImport(ctx, req)
	if err != nil || skipped {
		return ImportResult{Doc: doc, Skipped: skipped}, err
	}
	if !s.tryAcquireInFlight(doc.ID) {
		return ImportResult{Doc: doc, Skipped: true}, nil
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.releaseInFlight(doc.ID)
		if err := s.indexDocument(s.bgCtx, doc.ID, doc.KBID, content); err != nil && !errors.Is(err, context.Canceled) {
			s.log.Warn("kb async index failed", "doc_id", doc.ID, "title", doc.Title, "err", err)
		}
	}()
	return ImportResult{Doc: doc}, nil
}

// Reindex rebuilds chunks and embeddings for an existing document from its source_path.
func (s *Service) Reindex(ctx context.Context, docID int64) (Doc, error) {
	if s.store == nil {
		return Doc{}, fmt.Errorf("kb: store not configured")
	}
	doc, ok, err := s.store.GetKBDoc(ctx, docID)
	if err != nil {
		return Doc{}, err
	}
	if !ok {
		return Doc{}, ErrNotFound
	}
	if doc.Status == StatusIndexing {
		return Doc{}, ErrAlreadyIndexing
	}
	if !s.tryAcquireInFlight(doc.ID) {
		return Doc{}, ErrAlreadyIndexing
	}
	released := false
	release := func() {
		if !released {
			released = true
			s.releaseInFlight(doc.ID)
		}
	}
	if strings.TrimSpace(doc.SourcePath) == "" {
		release()
		return Doc{}, fmt.Errorf("kb: document %d has no source_path for reindex", docID)
	}
	raw, err := os.ReadFile(doc.SourcePath)
	if err != nil {
		release()
		return Doc{}, fmt.Errorf("kb: read source file: %w", err)
	}
	content := string(raw)
	if err := s.store.DeleteKBDocChunks(ctx, doc.ID); err != nil {
		release()
		return Doc{}, err
	}
	if err := s.store.UpdateKBDocStatus(ctx, doc.ID, StatusIndexing, "", 0, 0, 0); err != nil {
		release()
		return Doc{}, err
	}
	doc.Status = StatusIndexing
	doc.Error = ""
	doc.TotalChapters = 0
	doc.TotalChunks = 0
	doc.IndexedChunks = 0

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.releaseInFlight(doc.ID)
		if err := s.indexDocument(s.bgCtx, doc.ID, doc.KBID, content); err != nil && !errors.Is(err, context.Canceled) {
			s.log.Warn("kb reindex failed", "doc_id", doc.ID, "title", doc.Title, "err", err)
		}
	}()
	return doc, nil
}

func (s *Service) prepareImport(ctx context.Context, req ImportRequest) (Doc, string, bool, error) {
	if s.store == nil {
		return Doc{}, "", false, fmt.Errorf("kb: store not configured")
	}
	kbID := strings.TrimSpace(req.KBID)
	if kbID == "" {
		kbID = DefaultKBID
	} else if !ValidKBID(kbID) {
		return Doc{}, "", false, fmt.Errorf("kb: invalid kb_id %q", kbID)
	}
	content := req.Content
	sourcePath := strings.TrimSpace(req.SourcePath)
	if content == "" && sourcePath != "" {
		raw, err := os.ReadFile(sourcePath)
		if err != nil {
			return Doc{}, "", false, fmt.Errorf("kb: read %s: %w", sourcePath, err)
		}
		content = string(raw)
	}
	if strings.TrimSpace(content) == "" {
		return Doc{}, "", false, fmt.Errorf("kb: document content is empty")
	}
	if !utf8.ValidString(content) {
		return Doc{}, "", false, fmt.Errorf("kb: document must be valid UTF-8")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" && sourcePath != "" {
		base := filepath.Base(sourcePath)
		title = strings.TrimSuffix(base, filepath.Ext(base))
	}
	if title == "" {
		title = "未命名文档"
	}

	hash := sha256Hex(content)
	if existing, ok, err := s.store.FindKBDocByHash(ctx, kbID, hash); err != nil {
		return Doc{}, "", false, err
	} else if ok && (existing.Status == StatusReady || existing.Status == StatusIndexing) {
		return existing, "", true, nil
	}

	// If uploaded inline (no sourcePath on disk) and DataDir is set, persist a
	// copy so Reindex works later.
	if sourcePath == "" && s.dataDir != "" {
		sourcesDir := filepath.Join(s.dataDir, "sources")
		if err := os.MkdirAll(sourcesDir, 0o755); err != nil {
			s.log.Warn("kb persist source file failed", "kb_id", kbID, "dir", sourcesDir, "err", err)
		} else {
			dst := filepath.Join(sourcesDir, fmt.Sprintf("%s-%s.txt", kbID, hash[:16]))
			if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
				s.log.Warn("kb persist source file failed", "kb_id", kbID, "path", dst, "err", err)
			} else {
				sourcePath = dst
			}
		}
	}

	now := time.Now().UTC()
	doc := Doc{
		KBID:        kbID,
		Title:       title,
		SourcePath:  sourcePath,
		ContentHash: hash,
		Status:      StatusIndexing,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	id, err := s.store.CreateKBDoc(ctx, doc)
	if err != nil {
		return Doc{}, "", false, err
	}
	doc.ID = id
	return doc, content, false, nil
}

func (s *Service) indexDocument(ctx context.Context, docID int64, kbID, content string) error {
	chunks, totalChapters := SplitDocument(content, s.chunkSize, s.chunkOverlap)
	if len(chunks) == 0 {
		_ = s.store.UpdateKBDocStatus(ctx, docID, StatusFailed, "文档切分后无有效文本片段", 0, 0, 0)
		return fmt.Errorf("kb: no chunks produced")
	}
	if err := s.store.UpdateKBDocStatus(ctx, docID, StatusIndexing, "", totalChapters, len(chunks), 0); err != nil {
		return err
	}

	indexed := 0
	for start := 0; start < len(chunks); start += s.batchSize {
		if err := ctx.Err(); err != nil {
			_ = s.store.UpdateKBDocStatus(context.Background(), docID, StatusFailed, "索引被取消", totalChapters, len(chunks), indexed)
			return err
		}
		end := start + s.batchSize
		if end > len(chunks) {
			end = len(chunks)
		}
		batch := make([]Chunk, end-start)
		texts := make([]string, end-start)
		for i := range batch {
			c := chunks[start+i]
			c.DocID = docID
			c.KBID = kbID
			batch[i] = c
			texts[i] = c.Text
		}

		if s.embedder != nil {
			vecs, err := s.embedWithRetry(ctx, texts)
			if err != nil {
				_ = s.store.UpdateKBDocStatus(context.Background(), docID, StatusFailed, err.Error(), totalChapters, len(chunks), indexed)
				return err
			}
			model := s.embedder.Model()
			for i := range batch {
				batch[i].Vector = vecs[i]
				batch[i].EmbedModel = model
				batch[i].Dims = len(vecs[i])
			}
		}

		if err := s.store.InsertKBChunks(ctx, batch); err != nil {
			_ = s.store.UpdateKBDocStatus(context.Background(), docID, StatusFailed, err.Error(), totalChapters, len(chunks), indexed)
			return err
		}
		indexed += len(batch)
		_ = s.store.UpdateKBDocStatus(ctx, docID, StatusIndexing, "", totalChapters, len(chunks), indexed)
	}

	if err := s.store.UpdateKBDocStatus(ctx, docID, StatusReady, "", totalChapters, len(chunks), indexed); err != nil {
		return err
	}
	return nil
}

func (s *Service) embedWithRetry(ctx context.Context, texts []string) ([][]float32, error) {
	var lastErr error
	for attempt := 0; attempt <= maxEmbedRetries; attempt++ {
		vecs, err := s.embedder.Embed(ctx, texts)
		if err == nil {
			return vecs, nil
		}
		lastErr = err
		if ctx.Err() != nil || !isRetryableEmbedError(err) || attempt == maxEmbedRetries {
			return nil, err
		}
		delay := s.retryDelay * time.Duration(1<<attempt)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
	return nil, lastErr
}

func isRetryableEmbedError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "http 429") ||
		strings.Contains(msg, "http 500") ||
		strings.Contains(msg, "http 502") ||
		strings.Contains(msg, "http 503") ||
		strings.Contains(msg, "http 504")
}

// Search performs hybrid retrieval (FTS5/LIKE keyword + streaming vector TopK)
// fused with RRF and optionally refined via Reranker.
func (s *Service) Search(ctx context.Context, q Query) (SearchResult, error) {
	if !s.Enabled() {
		return SearchResult{Disabled: true}, nil
	}
	return s.search(ctx, q)
}

// SearchDebug runs hybrid retrieval bypassing the Enabled gate so the admin
// console can test indexed documents before enabling kb_search for chat.
func (s *Service) SearchDebug(ctx context.Context, q Query) (SearchResult, error) {
	return s.search(ctx, q)
}

func (s *Service) search(ctx context.Context, q Query) (SearchResult, error) {
	if s.store == nil {
		return SearchResult{}, fmt.Errorf("kb: store not configured")
	}
	text := strings.TrimSpace(q.Text)
	if text == "" {
		return SearchResult{NoTerms: true}, nil
	}
	kbID := strings.TrimSpace(q.KBID)
	if kbID == "" {
		kbID = DefaultKBID
	}
	topK := q.TopK
	if topK <= 0 {
		topK = DefaultTopK
	}
	if topK > MaxTopK {
		topK = MaxTopK
	}
	candLimit := topK * 4
	if candLimit < 20 {
		candLimit = 20
	}

	terms := memory.ExtractTerms(text)
	if len(terms) == 0 && s.embedder == nil {
		return SearchResult{NoTerms: true}, nil
	}

	byID := make(map[int64]Chunk, candLimit*2)
	var lanes [][]int64

	// 1. Keyword lane (FTS5 trigram or LIKE fallback).
	if len(terms) > 0 {
		kwHits, err := s.store.SearchKBChunks(ctx, KeywordSearchRequest{
			KBID:       kbID,
			Terms:      terms,
			MaxChapter: q.MaxChapter,
			Limit:      candLimit,
		})
		if err != nil {
			return SearchResult{}, err
		}
		if len(kwHits) > 0 {
			lane := make([]int64, 0, len(kwHits))
			for _, c := range kwHits {
				lane = append(lane, c.ID)
				byID[c.ID] = c
			}
			lanes = append(lanes, lane)
		}
	}

	// 2. Vector lane (streaming scan + bounded TopK heap).
	degraded := s.embedder == nil
	vecScores := make(map[int64]float64)
	if s.embedder != nil {
		vecs, err := s.embedder.Embed(ctx, []string{text})
		if err != nil || len(vecs) == 0 {
			degraded = true
			if err != nil {
				s.log.Warn("kb query embed failed; falling back to keyword search", "err", err)
			}
		} else {
			qVec := vecs[0]
			heap := memory.NewTopK(candLimit)
			vecChunks := make(map[int64]Chunk, candLimit*2)
			err := s.store.ScanKBChunks(ctx, ScanFilter{
				KBID:       kbID,
				MaxChapter: q.MaxChapter,
			}, func(c Chunk) error {
				if len(c.Vector) == 0 || len(c.Vector) != len(qVec) {
					return nil
				}
				if c.EmbedModel != "" && s.embedder.Model() != "" && c.EmbedModel != s.embedder.Model() {
					return nil
				}
				sim := memory.Cosine(qVec, c.Vector)
				if sim <= 0 {
					return nil
				}
				heap.Push(memory.TopKItem{
					Chunk: memory.Chunk{ID: c.ID},
					Score: sim,
				})
				c.Vector = nil // drop vector blob to keep memory constant
				vecChunks[c.ID] = c
				if len(vecChunks) > candLimit*2 {
					keep := make(map[int64]Chunk, candLimit)
					for _, item := range heap.Items() {
						if ch, ok := vecChunks[item.Chunk.ID]; ok {
							keep[item.Chunk.ID] = ch
						}
					}
					vecChunks = keep
				}
				return nil
			})
			if err != nil {
				return SearchResult{}, err
			}
			items := heap.Items()
			if len(items) > 0 {
				lane := make([]int64, 0, len(items))
				for _, item := range items {
					lane = append(lane, item.Chunk.ID)
					vecScores[item.Chunk.ID] = item.Score
					if ch, ok := vecChunks[item.Chunk.ID]; ok {
						byID[item.Chunk.ID] = ch
					}
				}
				lanes = append(lanes, lane)
			}
		}
	}

	if len(lanes) == 0 {
		return SearchResult{Degraded: degraded}, nil
	}

	// 3. RRF fusion (k=60).
	rrfScores := memory.FuseRRF(lanes, s.rrfK)
	type candidate struct {
		chunk Chunk
		rrf   float64
		vec   float64
	}
	cands := make([]candidate, 0, len(rrfScores))
	for id, score := range rrfScores {
		ch, ok := byID[id]
		if !ok {
			continue
		}
		cands = append(cands, candidate{
			chunk: ch,
			rrf:   score,
			vec:   vecScores[id],
		})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].rrf != cands[j].rrf {
			return cands[i].rrf > cands[j].rrf
		}
		return cands[i].chunk.ID < cands[j].chunk.ID
	})

	// 4. Optional rerank over top rerankTopN candidates.
	reranked := false
	rerankSkip := false
	var hits []Hit
	if s.reranker != nil && len(cands) > 0 {
		n := s.rerankTopN
		if n > len(cands) {
			n = len(cands)
		}
		sub := cands[:n]
		docs := make([]string, n)
		for i, c := range sub {
			docs[i] = c.chunk.Text
		}
		ranked, err := s.reranker.Rerank(ctx, text, docs, topK)
		if err != nil {
			rerankSkip = true
			s.log.Warn("kb rerank failed; falling back to RRF order", "err", err)
		} else if len(ranked) > 0 {
			reranked = true
			hits = make([]Hit, 0, len(ranked))
			for _, r := range ranked {
				c := sub[r.Index]
				hits = append(hits, Hit{
					Chunk:       c.chunk,
					Score:       r.Score,
					RRFScore:    c.rrf,
					VectorScore: c.vec,
					RerankScore: r.Score,
					Reranked:    true,
				})
			}
		}
	}

	if !reranked {
		limit := topK
		if limit > len(cands) {
			limit = len(cands)
		}
		hits = make([]Hit, 0, limit)
		for _, c := range cands[:limit] {
			hits = append(hits, Hit{
				Chunk:       c.chunk,
				Score:       c.rrf,
				RRFScore:    c.rrf,
				VectorScore: c.vec,
			})
		}
	}

	return SearchResult{
		Hits:       hits,
		Degraded:   degraded,
		Reranked:   reranked,
		RerankSkip: rerankSkip,
	}, nil
}

// FormatHitHeader builds the "[书名 · 第X章 标题]" source label.
func FormatHitHeader(c Chunk) string {
	title := strings.TrimSpace(c.DocTitle)
	if title == "" {
		title = "未命名文档"
	}
	chTitle := strings.TrimSpace(c.ChapterTitle)
	switch {
	case c.ChapterNum > 0 && chTitle != "":
		if strings.HasPrefix(chTitle, "第") {
			return "[" + title + " · " + chTitle + "]"
		}
		return "[" + title + " · 第" + strconv.Itoa(c.ChapterNum) + "章 " + chTitle + "]"
	case c.ChapterNum > 0:
		return "[" + title + " · 第" + strconv.Itoa(c.ChapterNum) + "章]"
	case chTitle != "":
		return "[" + title + " · " + chTitle + "]"
	default:
		return "[" + title + "]"
	}
}

// FormatResult formats KB retrieval results for the kb_search tool.
func FormatResult(r SearchResult) string {
	switch {
	case r.Disabled:
		return "知识库功能未开启。"
	case r.NoTerms:
		return "查询内容为空或关键词不足，请换用更具体的短句或专有名词再试。"
	case len(r.Hits) == 0:
		if r.Degraded {
			return "知识库中未检索到相关内容（语义检索暂不可用，本次仅按关键词匹配）。请如实告知用户，不要编造。"
		}
		return "知识库中未检索到相关内容。请如实告知用户，不要编造。"
	}

	header := "以下是从知识库检索到的相关片段（按相关度排序）："
	if r.Degraded {
		header = "以下是按关键词从知识库检索到的片段（语义检索暂不可用）："
	}
	var b strings.Builder
	b.WriteString(header)
	budget := MaxReturnRunes - utf8.RuneCountInString(header)
	for i, h := range r.Hits {
		block := FormatHitHeader(h.Chunk) + "\n" + clipRunes(strings.TrimSpace(h.Chunk.Text), MaxFragmentRunes)
		cost := utf8.RuneCountInString(block) + 2
		if cost > budget {
			if i == 0 && budget > 32 {
				b.WriteString("\n\n")
				b.WriteString(clipRunes(block, budget-8))
			} else if i > 0 {
				b.WriteString("\n\n……（更多片段已省略）")
			}
			break
		}
		b.WriteString("\n\n")
		b.WriteString(block)
		budget -= cost
	}
	return b.String()
}

func clipRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
