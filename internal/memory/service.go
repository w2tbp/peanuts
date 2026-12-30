package memory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

var (
	ErrUnavailable = errors.New("memory: service unavailable")
	ErrDisabled    = errors.New("memory: disabled")
	ErrInvalid     = errors.New("memory: invalid input")
)

// Options configures a Service.
type Options struct {
	Store    Store
	Sessions SessionStore
	Facts    FactStore
	Forget   ForgetStore
	Layers   LayerStore
	Embedder Embedder
	TopK     int
	RRFK     int
	ChunkGap time.Duration
	// Enabled is consulted per call so runtime toggles apply immediately.
	Enabled func() bool
	Logger  *slog.Logger
	Now     func() time.Time
}

// Service implements transcript backfill and hybrid memory recall. It is safe
// for concurrent recall calls; backfill operations are serialized internally.
type Service struct {
	store    Store
	sessions SessionStore
	facts    FactStore
	forget   ForgetStore
	layers   LayerStore
	embedder Embedder
	topK     int
	rrfK     int
	chunkGap time.Duration
	enabled  func() bool
	log      *slog.Logger
	now      func() time.Time
	jobs     chan string

	backfillMu    sync.Mutex
	consolidateMu sync.Mutex
	vecDown       atomic.Bool
}

func NewService(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.TopK <= 0 {
		opts.TopK = DefaultTopK
	}
	if opts.TopK > MaxTopK {
		opts.TopK = MaxTopK
	}
	if opts.RRFK <= 0 {
		opts.RRFK = DefaultRRFK
	}
	if opts.ChunkGap <= 0 {
		opts.ChunkGap = DefaultChunkGap
	}
	return &Service{
		store:    opts.Store,
		sessions: opts.Sessions,
		facts:    opts.Facts,
		forget:   opts.Forget,
		layers:   opts.Layers,
		embedder: opts.Embedder,
		topK:     opts.TopK,
		rrfK:     opts.RRFK,
		chunkGap: opts.ChunkGap,
		enabled:  opts.Enabled,
		log:      opts.Logger,
		now:      opts.Now,
		jobs:     make(chan string, 256),
	}
}

// Enabled reports whether memory is currently switched on.
func (s *Service) Enabled() bool {
	if s == nil {
		return false
	}
	if s.enabled == nil {
		return true
	}
	return s.enabled()
}

// EnqueueBackfill schedules an asynchronous incremental backfill for one
// session; it never blocks and drops the hint when the queue is full (the
// periodic sweep catches up later).
func (s *Service) EnqueueBackfill(sessionID string) {
	if s == nil || sessionID == "" || s.jobs == nil {
		return
	}
	select {
	case s.jobs <- sessionID:
	default:
	}
}

// Run is the background worker loop: it catches up once on start, then
// processes enqueued sessions and periodic sweeps until ctx is cancelled.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	if s == nil {
		return
	}
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	s.runDue(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case sid := <-s.jobs:
			if !s.Enabled() {
				continue
			}
			if _, err := s.BackfillSession(ctx, sid); err != nil && ctx.Err() == nil {
				s.log.Warn("memory session backfill failed", "session", sid, "err", err)
			}
		case <-t.C:
			s.runDue(ctx)
		}
	}
}

func (s *Service) runDue(ctx context.Context) {
	if !s.Enabled() {
		return
	}
	if _, err := s.BackfillAll(ctx); err != nil && ctx.Err() == nil {
		s.log.Warn("memory backfill failed", "err", err)
	}
	if _, err := s.BackfillVectors(ctx); err != nil && ctx.Err() == nil {
		s.log.Warn("memory vector backfill failed", "err", err)
	}
}

// Recall retrieves memory snippets for one peer. Attribution is mandatory:
// empty channel/scope/peer yields NoPeer and never touches storage.
func (s *Service) Recall(ctx context.Context, q Query) (Result, error) {
	var res Result
	if s == nil || !s.Enabled() {
		res.Disabled = true
		return res, nil
	}
	if s.store == nil {
		return res, ErrUnavailable
	}
	if !validAttribution(q.ChannelID, q.Scope, q.PeerID) {
		res.NoPeer = true
		return res, nil
	}
	text := strings.TrimSpace(q.Text)
	terms := ExtractTerms(text)
	if len(terms) == 0 {
		res.NoTerms = true
		res.Mode = ModeKeyword
		return res, nil
	}
	topK := q.TopK
	if topK <= 0 {
		topK = s.topK
	}
	if topK < 1 {
		topK = 1
	}
	if topK > MaxTopK {
		topK = MaxTopK
	}
	req := SearchRequest{ChannelID: q.ChannelID, Scope: q.Scope, PeerID: q.PeerID, Terms: terms, Limit: topK}
	keywordChunks, err := s.store.SearchChunks(ctx, req)
	if err != nil {
		return res, fmt.Errorf("memory: keyword search: %w", err)
	}
	if len(keywordChunks) > topK {
		keywordChunks = keywordChunks[:topK]
	}
	if s.facts != nil {
		facts, ferr := s.facts.SearchFacts(ctx, FactQuery{
			ChannelID: q.ChannelID, Scope: q.Scope, PeerID: q.PeerID, Terms: terms, Limit: topK,
		})
		if ferr != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			s.log.Warn("memory fact search failed", "err", ferr)
		} else {
			res.Facts = facts
		}
	}
	if s.layers != nil {
		diaries, derr := s.layers.SearchDiaries(ctx, DiaryQuery{
			ChannelID: q.ChannelID, Scope: q.Scope, PeerID: q.PeerID, Terms: terms, Limit: topK,
		})
		if derr != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			s.log.Warn("memory diary search failed", "err", derr)
		} else {
			res.Diaries = diaries
		}
		edges, eerr := s.layers.SearchEdges(ctx, EdgeQuery{
			ChannelID: q.ChannelID, Scope: q.Scope, PeerID: q.PeerID, Terms: terms, Limit: topK,
		})
		if eerr != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			s.log.Warn("memory graph search failed", "err", eerr)
		} else {
			res.Edges = edges
		}
	}

	mode := ModeKeyword
	degraded := false
	var vectorCandidates []TopKItem
	if s.embedder != nil {
		mode = ModeHybrid
		qvec, verr := s.embedQuery(ctx, text)
		if verr != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			mode = ModeKeywordFallback
			degraded = true
			s.noteVectorFailure(verr)
		} else {
			model, dims := s.embedder.Model(), s.embedder.Dims()
			heap := NewTopK(topK)
			scanErr := s.store.ScanActiveChunks(ctx, ScanFilter{ChannelID: q.ChannelID, Scope: q.Scope, PeerID: q.PeerID}, func(c Chunk) error {
				if c.Dims != dims || c.EmbedModel != model || len(c.Vector) != dims {
					return nil
				}
				score := Cosine(qvec, c.Vector)
				if score < VectorFloor {
					return nil
				}
				heap.Push(TopKItem{Chunk: c, Score: score})
				return nil
			})
			if scanErr != nil {
				if ctx.Err() != nil {
					return res, ctx.Err()
				}
				mode = ModeKeywordFallback
				degraded = true
				s.noteVectorFailure(scanErr)
			} else {
				s.vecDown.Store(false)
				vectorCandidates = heap.Items()
			}
		}
	}
	res.Mode = mode
	res.Degraded = degraded

	if mode != ModeHybrid {
		hits := make([]Hit, 0, len(keywordChunks))
		for i, sc := range keywordChunks {
			hits = append(hits, Hit{
				Chunk:       sc.Chunk,
				Score:       1.0 / float64(s.rrfK+i+1),
				Sources:     []string{SourceKeyword},
				KeywordRank: i + 1,
			})
		}
		res.Hits = hits
		return res, nil
	}

	kwIDs := make([]int64, len(keywordChunks))
	for i, sc := range keywordChunks {
		kwIDs[i] = sc.ID
	}
	vecIDs := make([]int64, len(vectorCandidates))
	for i, vc := range vectorCandidates {
		vecIDs[i] = vc.Chunk.ID
	}
	fused := FuseRRF([][]int64{kwIDs, vecIDs}, s.rrfK)

	byID := make(map[int64]Chunk, len(keywordChunks)+len(vectorCandidates))
	kwRank := make(map[int64]int, len(keywordChunks))
	for i, sc := range keywordChunks {
		byID[sc.ID] = sc.Chunk
		kwRank[sc.ID] = i + 1
	}
	vecRank := make(map[int64]int, len(vectorCandidates))
	vecScore := make(map[int64]float64, len(vectorCandidates))
	for i, vc := range vectorCandidates {
		if _, ok := byID[vc.Chunk.ID]; !ok {
			byID[vc.Chunk.ID] = vc.Chunk
		}
		vecRank[vc.Chunk.ID] = i + 1
		vecScore[vc.Chunk.ID] = vc.Score
	}
	hits := make([]Hit, 0, len(fused))
	for id, score := range fused {
		c, ok := byID[id]
		if !ok {
			continue
		}
		h := Hit{
			Chunk:       c,
			Score:       score,
			KeywordRank: kwRank[id],
			VectorRank:  vecRank[id],
			VectorScore: vecScore[id],
		}
		if h.KeywordRank > 0 {
			h.Sources = append(h.Sources, SourceKeyword)
		}
		if h.VectorRank > 0 {
			h.Sources = append(h.Sources, SourceVector)
		}
		hits = append(hits, h)
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if !hits[i].CreatedAt.Equal(hits[j].CreatedAt) {
			return hits[i].CreatedAt.After(hits[j].CreatedAt)
		}
		return hits[i].ID > hits[j].ID
	})
	if len(hits) > topK {
		hits = hits[:topK]
	}
	res.Hits = hits
	return res, nil
}

func (s *Service) embedQuery(ctx context.Context, text string) ([]float32, error) {
	if s.embedder == nil {
		return nil, errors.New("memory: no embedder")
	}
	vecs, err := s.embedder.Embed(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	if len(vecs) != 1 {
		return nil, fmt.Errorf("memory: embedder returned %d vectors for one query", len(vecs))
	}
	v := vecs[0]
	dims := s.embedder.Dims()
	if len(v) == 0 || (dims > 0 && len(v) != dims) {
		return nil, fmt.Errorf("memory: query vector dims %d, want %d", len(v), dims)
	}
	return v, nil
}

func (s *Service) noteVectorFailure(err error) {
	if s.vecDown.CompareAndSwap(false, true) {
		s.log.Warn("memory vector lane unavailable, using keyword search", "err", err)
	}
}

// BackfillSession chunks transcript messages newer than the session cursor.
// It is idempotent: already chunked message ids are skipped on the next run.
func (s *Service) BackfillSession(ctx context.Context, sessionID string) (int, error) {
	if s == nil || s.store == nil || s.sessions == nil || sessionID == "" {
		return 0, nil
	}
	s.backfillMu.Lock()
	defer s.backfillMu.Unlock()
	return s.backfillSessionLocked(ctx, sessionID)
}

func (s *Service) backfillSessionLocked(ctx context.Context, sessionID string) (int, error) {
	sess, err := s.sessions.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, session.ErrNotFound) {
			return 0, nil
		}
		return 0, fmt.Errorf("memory: get session: %w", err)
	}
	cursor, err := s.store.ChunkCursor(ctx, sessionID)
	if err != nil {
		return 0, fmt.Errorf("memory: chunk cursor: %w", err)
	}
	msgs, err := s.sessions.ListMessages(ctx, sessionID, 0)
	if err != nil {
		return 0, fmt.Errorf("memory: list messages: %w", err)
	}
	transcript := make([]TranscriptMessage, 0, len(msgs))
	for _, m := range msgs {
		if m.ID <= cursor {
			continue
		}
		transcript = append(transcript, TranscriptMessage{
			ID:         m.ID,
			Role:       m.Role,
			SenderID:   m.SenderID,
			SenderName: m.SenderName,
			Content:    m.Content,
			CreatedAt:  m.CreatedAt,
		})
	}
	drafts := ChunkTranscript(transcript, ChunkOptions{Gap: s.chunkGap})
	if len(drafts) == 0 {
		return 0, nil
	}
	status := StatusActive
	if !validAttribution(sess.ChannelID, sess.Scope, sess.PeerID) {
		status = StatusUnattributed
	}
	var vectors [][]float32
	if s.embedder != nil && status == StatusActive {
		texts := make([]string, len(drafts))
		for i, d := range drafts {
			texts[i] = d.Text
		}
		vecs, eerr := s.embedder.Embed(ctx, texts)
		if eerr == nil {
			vecs, eerr = validateVectors(vecs, len(drafts), s.embedder.Dims())
		}
		if eerr != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			s.noteVectorFailure(eerr)
		} else {
			vectors = vecs
		}
	}
	inserted := 0
	for i, d := range drafts {
		at := d.At
		if at.IsZero() {
			at = s.now()
		}
		c := Chunk{
			ChannelID: sess.ChannelID,
			Scope:     sess.Scope,
			PeerID:    sess.PeerID,
			SessionID: sess.ID,
			SeqStart:  d.SeqStart,
			SeqEnd:    d.SeqEnd,
			Kind:      KindTranscript,
			Text:      d.Text,
			Status:    status,
			CreatedAt: at,
		}
		if i < len(vectors) && len(vectors[i]) > 0 {
			c.Vector = vectors[i]
			c.Dims = len(vectors[i])
			c.EmbedModel = s.embedder.Model()
		}
		if _, err := s.store.InsertChunk(ctx, c); err != nil {
			return inserted, fmt.Errorf("memory: insert chunk: %w", err)
		}
		inserted++
	}
	return inserted, nil
}

// BackfillAll sweeps every session for unchunked messages.
func (s *Service) BackfillAll(ctx context.Context) (int, error) {
	if s == nil || s.sessions == nil {
		return 0, nil
	}
	sessions, err := s.sessions.ListSessions(ctx)
	if err != nil {
		return 0, fmt.Errorf("memory: list sessions: %w", err)
	}
	total := 0
	for _, sess := range sessions {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n, err := s.BackfillSession(ctx, sess.ID)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// BackfillVectors fills vectors for active chunks that have none or whose
// vector came from another model/dimension.
func (s *Service) BackfillVectors(ctx context.Context) (int, error) {
	if s == nil || s.store == nil || s.embedder == nil {
		return 0, nil
	}
	s.backfillMu.Lock()
	defer s.backfillMu.Unlock()
	const (
		batchSize = 32
		maxRounds = 64
	)
	model, dims := s.embedder.Model(), s.embedder.Dims()
	total := 0
	for round := 0; round < maxRounds; round++ {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		chunks, err := s.store.PendingVectors(ctx, model, dims, batchSize)
		if err != nil {
			return total, fmt.Errorf("memory: pending vectors: %w", err)
		}
		if len(chunks) == 0 {
			break
		}
		texts := make([]string, len(chunks))
		for i, c := range chunks {
			texts[i] = c.Text
		}
		vecs, eerr := s.embedder.Embed(ctx, texts)
		if eerr == nil {
			vecs, eerr = validateVectors(vecs, len(chunks), dims)
		}
		if eerr != nil {
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			s.noteVectorFailure(eerr)
			return total, fmt.Errorf("memory: embed vectors: %w", eerr)
		}
		for i, c := range chunks {
			if err := s.store.UpdateChunkVector(ctx, c.ID, vecs[i], model, dims); err != nil {
				return total, fmt.Errorf("memory: update vector: %w", err)
			}
			total++
		}
	}
	return total, nil
}

func validateVectors(vecs [][]float32, want, dims int) ([][]float32, error) {
	if len(vecs) != want {
		return nil, fmt.Errorf("memory: embedder returned %d vectors for %d texts", len(vecs), want)
	}
	for i, v := range vecs {
		if len(v) == 0 || (dims > 0 && len(v) != dims) {
			return nil, fmt.Errorf("memory: vector %d dims %d, want %d", i, len(v), dims)
		}
	}
	return vecs, nil
}

func validAttribution(channelID string, scope channel.Scope, peerID string) bool {
	return strings.TrimSpace(channelID) != "" && strings.TrimSpace(string(scope)) != "" && strings.TrimSpace(peerID) != ""
}
