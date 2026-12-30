package memory

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

// ---------- fakes ----------

type fakeStore struct {
	mu         sync.Mutex
	chunks     []Chunk
	nextID     int64
	inserted   []Chunk
	updated    []int64
	searchErr  error
	scanErr    error
	pendingErr error
	updateErr  error
	searchN    int
	scanN      int
	insertErr  error
}

func (f *fakeStore) InsertChunk(_ context.Context, c Chunk) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.insertErr != nil {
		return 0, f.insertErr
	}
	f.nextID++
	if c.ID == 0 {
		c.ID = f.nextID
	}
	if c.Status == "" {
		c.Status = StatusActive
	}
	if c.Kind == "" {
		c.Kind = KindTranscript
	}
	f.chunks = append(f.chunks, c)
	f.inserted = append(f.inserted, c)
	return c.ID, nil
}

func (f *fakeStore) ChunkCursor(_ context.Context, sessionID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var max int64
	for _, c := range f.chunks {
		if c.SessionID == sessionID && c.SeqEnd > max {
			max = c.SeqEnd
		}
	}
	return max, nil
}

func (f *fakeStore) snapshot() []Chunk {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Chunk(nil), f.chunks...)
}

func (f *fakeStore) SearchChunks(_ context.Context, req SearchRequest) ([]ScoredChunk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchN++
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	if req.ChannelID == "" || req.Scope == "" || req.PeerID == "" || len(req.Terms) == 0 || req.Limit <= 0 {
		return nil, nil
	}
	var out []ScoredChunk
	for _, c := range f.chunks {
		if c.ChannelID != req.ChannelID || c.Scope != req.Scope || c.PeerID != req.PeerID || c.Status != StatusActive {
			continue
		}
		text := strings.ToLower(c.Text)
		ok := true
		for _, term := range req.Terms {
			if !strings.Contains(text, strings.ToLower(term)) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, ScoredChunk{Chunk: c})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if len(out) > req.Limit {
		out = out[:req.Limit]
	}
	return out, nil
}

func (f *fakeStore) ScanActiveChunks(ctx context.Context, filter ScanFilter, fn func(Chunk) error) error {
	f.mu.Lock()
	f.scanN++
	scanErr := f.scanErr
	chunks := append([]Chunk(nil), f.chunks...)
	f.mu.Unlock()
	if scanErr != nil {
		return scanErr
	}
	for _, c := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.ChannelID != filter.ChannelID || c.Scope != filter.Scope || c.PeerID != filter.PeerID || c.Status != StatusActive {
			continue
		}
		if err := fn(c); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeStore) PendingVectors(_ context.Context, model string, dims, limit int) ([]Chunk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pendingErr != nil {
		return nil, f.pendingErr
	}
	if limit <= 0 {
		limit = 32
	}
	var out []Chunk
	for _, c := range f.chunks {
		if c.Status != StatusActive || c.Text == "" {
			continue
		}
		if len(c.Vector) == 0 || c.Dims != dims || c.EmbedModel != model {
			out = append(out, c)
		}
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (f *fakeStore) UpdateChunkVector(_ context.Context, id int64, vector []float32, model string, dims int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateErr != nil {
		return f.updateErr
	}
	f.updated = append(f.updated, id)
	for i := range f.chunks {
		if f.chunks[i].ID == id {
			f.chunks[i].Vector = append([]float32(nil), vector...)
			f.chunks[i].Dims = dims
			f.chunks[i].EmbedModel = model
		}
	}
	return nil
}

type fakeSessions struct {
	sessions    map[string]session.Session
	messages    map[string][]session.Message
	getErr      error
	listErr     error
	listMsgsErr error
}

func (f *fakeSessions) GetSession(_ context.Context, id string) (session.Session, error) {
	if f.getErr != nil {
		return session.Session{}, f.getErr
	}
	s, ok := f.sessions[id]
	if !ok {
		return session.Session{}, session.ErrNotFound
	}
	return s, nil
}

func (f *fakeSessions) ListSessions(_ context.Context) ([]session.Session, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]session.Session, 0, len(f.sessions))
	for _, s := range f.sessions {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeSessions) ListMessages(_ context.Context, sessionID string, limit int) ([]session.Message, error) {
	if f.listMsgsErr != nil {
		return nil, f.listMsgsErr
	}
	msgs := append([]session.Message(nil), f.messages[sessionID]...)
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	return msgs, nil
}

type fakeEmbedder struct {
	model  string
	dims   int
	mu     sync.Mutex
	calls  int
	inputs [][]string
	fn     func(ctx context.Context, texts []string) ([][]float32, error)
}

func (f *fakeEmbedder) Model() string { return f.model }
func (f *fakeEmbedder) Dims() int     { return f.dims }

func (f *fakeEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	f.mu.Lock()
	f.calls++
	f.inputs = append(f.inputs, append([]string(nil), texts...))
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, texts)
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = make([]float32, f.dims)
		out[i][0] = 1
	}
	return out, nil
}

func (f *fakeEmbedder) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func c2cPeer() (string, channel.Scope, string) {
	return "qq-main", channel.ScopeC2C, "u1"
}

func newTestService(store Store, sessions SessionStore, emb Embedder) *Service {
	return NewService(Options{Store: store, Sessions: sessions, Embedder: emb, Logger: discardLogger()})
}

func activeChunk(id int64, ch string, scope channel.Scope, peer, sessionID string, seqStart, seqEnd int64, text string, at time.Time) Chunk {
	return Chunk{
		ID: id, ChannelID: ch, Scope: scope, PeerID: peer, SessionID: sessionID,
		SeqStart: seqStart, SeqEnd: seqEnd, Kind: KindTranscript, Text: text,
		Status: StatusActive, CreatedAt: at, UpdatedAt: at,
	}
}

// ---------- recall tests ----------

func TestRecallDisabledAndUnavailable(t *testing.T) {
	var nilSvc *Service
	res, err := nilSvc.Recall(context.Background(), Query{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p", Text: "天气"})
	if err != nil || !res.Disabled {
		t.Fatalf("nil service: %+v, %v", res, err)
	}
	store := &fakeStore{}
	svc := NewService(Options{Store: store, Enabled: func() bool { return false }, Logger: discardLogger()})
	res, err = svc.Recall(context.Background(), Query{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p", Text: "天气"})
	if err != nil || !res.Disabled {
		t.Fatalf("disabled service: %+v, %v", res, err)
	}
	if store.searchN != 0 {
		t.Errorf("disabled recall touched storage")
	}
	if _, err := NewService(Options{Logger: discardLogger()}).Recall(context.Background(), Query{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p", Text: "天气"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("missing store err = %v", err)
	}
}

func TestRecallFailClosedNoPeer(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(store, nil, nil)
	bad := []Query{
		{ChannelID: "", Scope: channel.ScopeC2C, PeerID: "u1", Text: "天气"},
		{ChannelID: "c", Scope: "", PeerID: "u1", Text: "天气"},
		{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "", Text: "天气"},
		{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "   ", Text: "天气"},
	}
	for _, q := range bad {
		res, err := svc.Recall(context.Background(), q)
		if err != nil || !res.NoPeer {
			t.Fatalf("query %+v: res %+v err %v", q, res, err)
		}
	}
	if store.searchN != 0 || store.scanN != 0 {
		t.Errorf("fail-closed violated: search=%d scan=%d", store.searchN, store.scanN)
	}
}

func TestRecallNoTerms(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(store, nil, nil)
	res, err := svc.Recall(context.Background(), Query{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p", Text: " a ! ? "})
	if err != nil || !res.NoTerms || res.Mode != ModeKeyword {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if store.searchN != 0 {
		t.Errorf("no-terms recall touched storage")
	}
}

func TestRecallKeywordOnly(t *testing.T) {
	store := &fakeStore{}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	store.chunks = []Chunk{
		activeChunk(1, "qq-main", channel.ScopeC2C, "u1", "s1", 1, 2, "我喜欢草莓蛋糕", at),
		activeChunk(2, "qq-main", channel.ScopeC2C, "u1", "s1", 3, 3, "周末去爬山", at.Add(time.Minute)),
		activeChunk(3, "qq-main", channel.ScopeC2C, "u2", "s2", 1, 1, "草莓蛋糕真好吃", at),
		activeChunk(4, "qq-main", channel.ScopeC2C, "u1", "s1", 4, 4, "归档的草莓蛋糕", at),
	}
	store.chunks[3].Status = StatusArchived
	svc := newTestService(store, nil, nil)
	res, err := svc.Recall(context.Background(), Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓蛋糕"})
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if res.Mode != ModeKeyword || res.Degraded || len(res.Hits) != 1 {
		t.Fatalf("res = %+v", res)
	}
	h := res.Hits[0]
	if h.ID != 1 || h.KeywordRank != 1 || h.VectorRank != 0 || len(h.Sources) != 1 || h.Sources[0] != SourceKeyword {
		t.Errorf("hit = %+v", h)
	}
	if h.Score != 1.0/float64(DefaultRRFK+1) {
		t.Errorf("score = %v", h.Score)
	}
	// topK limits results
	store.chunks = append(store.chunks,
		activeChunk(10, "qq-main", channel.ScopeC2C, "u1", "s1", 5, 5, "草莓蛋糕二号", at.Add(2*time.Minute)),
		activeChunk(11, "qq-main", channel.ScopeC2C, "u1", "s1", 6, 6, "草莓蛋糕三号", at.Add(3*time.Minute)),
	)
	res, err = svc.Recall(context.Background(), Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓蛋糕", TopK: 2})
	if err != nil || len(res.Hits) != 2 {
		t.Fatalf("topK=2: %+v, %v", res, err)
	}
	if res.Hits[0].ID != 11 || res.Hits[0].KeywordRank != 1 || res.Hits[1].ID != 10 || res.Hits[1].KeywordRank != 2 {
		t.Errorf("ranked hits = %+v", res.Hits)
	}
	// TopK above max is clamped
	store.searchN = 0
	if _, err := svc.Recall(context.Background(), Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓蛋糕", TopK: 999}); err != nil {
		t.Fatalf("large topK: %v", err)
	}
}

func TestRecallHybridRRF(t *testing.T) {
	store := &fakeStore{}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	a := activeChunk(1, "qq-main", channel.ScopeC2C, "u1", "s1", 1, 2, "草莓蛋糕", at)
	a.Vector, a.Dims, a.EmbedModel = []float32{1, 0}, 2, "emb"
	b := activeChunk(2, "qq-main", channel.ScopeC2C, "u1", "s1", 3, 3, "生日聚会", at.Add(time.Minute))
	b.Vector, b.Dims, b.EmbedModel = []float32{0.8, 0.6}, 2, "emb"
	c := activeChunk(3, "qq-main", channel.ScopeC2C, "u1", "s1", 4, 4, "无关内容", at)
	c.Vector, c.Dims, c.EmbedModel = []float32{-1, 0}, 2, "emb" // below floor
	d := activeChunk(4, "qq-main", channel.ScopeC2C, "u1", "s1", 5, 5, "旧模型", at)
	d.Vector, d.Dims, d.EmbedModel = []float32{1, 0}, 2, "old-model"
	e := activeChunk(5, "qq-main", channel.ScopeC2C, "u1", "s1", 6, 6, "别的维度", at)
	e.Vector, e.Dims, e.EmbedModel = []float32{1, 0, 0}, 3, "emb"
	other := activeChunk(6, "qq-main", channel.ScopeC2C, "u2", "s2", 1, 1, "草莓蛋糕", at)
	other.Vector, other.Dims, other.EmbedModel = []float32{1, 0}, 2, "emb"
	store.chunks = []Chunk{a, b, c, d, e, other}
	emb := &fakeEmbedder{model: "emb", dims: 2, fn: func(_ context.Context, texts []string) ([][]float32, error) {
		return [][]float32{{1, 0}}, nil
	}}
	svc := newTestService(store, nil, emb)
	res, err := svc.Recall(context.Background(), Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓蛋糕"})
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if res.Mode != ModeHybrid || res.Degraded {
		t.Fatalf("mode = %s degraded=%v", res.Mode, res.Degraded)
	}
	if len(res.Hits) != 2 {
		t.Fatalf("hits = %+v", res.Hits)
	}
	h0, h1 := res.Hits[0], res.Hits[1]
	if h0.ID != 1 || h0.KeywordRank != 1 || h0.VectorRank != 1 || len(h0.Sources) != 2 || h0.Sources[0] != SourceKeyword || h0.Sources[1] != SourceVector {
		t.Errorf("hit0 = %+v", h0)
	}
	want0 := 1.0/61.0 + 1.0/61.0
	if h0.Score < want0-1e-9 || h0.Score > want0+1e-9 {
		t.Errorf("hit0 score = %v, want %v", h0.Score, want0)
	}
	if h0.VectorScore < 0.999 || h0.VectorScore > 1.001 {
		t.Errorf("hit0 vector score = %v", h0.VectorScore)
	}
	if h1.ID != 2 || h1.KeywordRank != 0 || h1.VectorRank != 2 || len(h1.Sources) != 1 || h1.Sources[0] != SourceVector {
		t.Errorf("hit1 = %+v", h1)
	}
	if h1.Score < 1.0/62.0-1e-9 || h1.Score > 1.0/62.0+1e-9 {
		t.Errorf("hit1 score = %v", h1.Score)
	}
	if emb.callCount() != 1 {
		t.Errorf("embedder calls = %d", emb.callCount())
	}
}

func TestRecallHybridTieBreakNewerFirst(t *testing.T) {
	store := &fakeStore{}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	// Same rank positions in different lanes => identical RRF score; newer should win.
	older := activeChunk(1, "c", channel.ScopeC2C, "u1", "s1", 1, 1, "旧", at)
	older.Vector, older.Dims, older.EmbedModel = []float32{1, 0}, 2, "emb"
	newer := activeChunk(2, "c", channel.ScopeC2C, "u1", "s1", 2, 2, "新", at.Add(time.Hour))
	newer.Vector, newer.Dims, newer.EmbedModel = []float32{1, 0}, 2, "emb"
	store.chunks = []Chunk{older, newer}
	emb := &fakeEmbedder{model: "emb", dims: 2, fn: func(_ context.Context, texts []string) ([][]float32, error) {
		return [][]float32{{1, 0}}, nil
	}}
	// Query has no keyword hits; both vector-only => tie, newer wins.
	svc := newTestService(store, nil, emb)
	res, err := svc.Recall(context.Background(), Query{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "u1", Text: "没有关键词"})
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if len(res.Hits) != 2 || res.Hits[0].ID != 2 {
		t.Fatalf("hits = %+v", res.Hits)
	}
}

func TestRecallDegradeAndRecover(t *testing.T) {
	store := &fakeStore{}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	ch := activeChunk(1, "qq-main", channel.ScopeC2C, "u1", "s1", 1, 1, "草莓蛋糕", at)
	ch.Vector, ch.Dims, ch.EmbedModel = []float32{1, 0}, 2, "emb"
	store.chunks = []Chunk{ch}
	emb := &fakeEmbedder{model: "emb", dims: 2, fn: func(_ context.Context, _ []string) ([][]float32, error) {
		return nil, errors.New("embed down")
	}}
	svc := newTestService(store, nil, emb)
	q := Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓蛋糕"}
	res, err := svc.Recall(context.Background(), q)
	if err != nil {
		t.Fatalf("degrade should not error: %v", err)
	}
	if res.Mode != ModeKeywordFallback || !res.Degraded || len(res.Hits) != 1 || res.Hits[0].Sources[0] != SourceKeyword {
		t.Fatalf("degraded res = %+v", res)
	}
	if !svc.vecDown.Load() {
		t.Errorf("expected vecDown flag set")
	}
	// still degraded: wrong vector count from embedder
	emb.fn = func(_ context.Context, _ []string) ([][]float32, error) { return [][]float32{{1, 0}, {1, 0}}, nil }
	res, err = svc.Recall(context.Background(), q)
	if err != nil || res.Mode != ModeKeywordFallback || !res.Degraded || len(res.Hits) != 1 {
		t.Fatalf("wrong count res = %+v err=%v", res, err)
	}
	// wrong dims
	emb.fn = func(_ context.Context, _ []string) ([][]float32, error) { return [][]float32{{1, 0, 0}}, nil }
	res, err = svc.Recall(context.Background(), q)
	if err != nil || res.Mode != ModeKeywordFallback || !res.Degraded {
		t.Fatalf("wrong dims res = %+v err=%v", res, err)
	}
	// empty vector
	emb.fn = func(_ context.Context, _ []string) ([][]float32, error) { return [][]float32{{}}, nil }
	res, err = svc.Recall(context.Background(), q)
	if err != nil || res.Mode != ModeKeywordFallback || !res.Degraded {
		t.Fatalf("empty vec res = %+v err=%v", res, err)
	}
	// recovery
	emb.fn = func(_ context.Context, _ []string) ([][]float32, error) { return [][]float32{{1, 0}}, nil }
	res, err = svc.Recall(context.Background(), q)
	if err != nil || res.Mode != ModeHybrid || res.Degraded {
		t.Fatalf("recovered res = %+v err=%v", res, err)
	}
	if svc.vecDown.Load() {
		t.Errorf("vecDown should reset after recovery")
	}
	// scan error degrades
	store.scanErr = errors.New("scan failed")
	res, err = svc.Recall(context.Background(), q)
	if err != nil || res.Mode != ModeKeywordFallback || !res.Degraded || len(res.Hits) != 1 {
		t.Fatalf("scan error res = %+v err=%v", res, err)
	}
}

func TestRecallContextCancelAndStoreErrors(t *testing.T) {
	store := &fakeStore{}
	store.searchErr = errors.New("db down")
	svc := newTestService(store, nil, nil)
	if _, err := svc.Recall(context.Background(), Query{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "u1", Text: "天气"}); err == nil || !strings.Contains(err.Error(), "keyword search") {
		t.Fatalf("search error = %v", err)
	}

	store.searchErr = nil
	ctx, cancel := context.WithCancel(context.Background())
	emb := &fakeEmbedder{model: "emb", dims: 2, fn: func(_ context.Context, _ []string) ([][]float32, error) {
		cancel()
		return nil, context.Canceled
	}}
	svc = newTestService(store, nil, emb)
	if _, err := svc.Recall(ctx, Query{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "u1", Text: "天气"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled embed err = %v", err)
	}
	if svc.vecDown.Load() {
		t.Errorf("ctx cancellation should not mark vector lane down")
	}

	// scan context cancelled propagates
	store.scanErr = nil
	store.chunks = []Chunk{activeChunk(1, "c", channel.ScopeC2C, "u1", "s1", 1, 1, "天气", time.Now())}
	emb2 := &fakeEmbedder{model: "emb", dims: 2, fn: func(_ context.Context, _ []string) ([][]float32, error) {
		return [][]float32{{1, 0}}, nil
	}}
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	svc = newTestService(store, nil, emb2)
	if _, err := svc.Recall(ctx2, Query{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "u1", Text: "天气"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected scan cancellation error, got %v", err)
	}
}

// ---------- backfill tests ----------

func TestBackfillSessionIncrementalAndUnattributed(t *testing.T) {
	store := &fakeStore{}
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	sessions := &fakeSessions{
		sessions: map[string]session.Session{
			"s1": {ID: "s1", ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"},
			"s2": {ID: "s2"}, // missing attribution
		},
		messages: map[string][]session.Message{
			"s1": {
				{ID: 1, Role: "user", SenderID: "u1", SenderName: "小明", Content: "你好", CreatedAt: base},
				{ID: 2, Role: "assistant", Content: "你好呀", CreatedAt: base.Add(time.Second)},
				{ID: 3, Role: "user", SenderID: "u1", SenderName: "小明", Content: "今天吃什么", CreatedAt: base.Add(2 * time.Second)},
				{ID: 4, Role: "tool", Content: "ignored", CreatedAt: base.Add(3 * time.Second)},
				{ID: 5, Role: "summary", Content: "ignored", CreatedAt: base.Add(4 * time.Second)},
				{ID: 6, Role: "user", SenderID: "u1", SenderName: "小明", Content: "火锅吧", CreatedAt: base.Add(5 * time.Second)},
			},
			"s2": {
				{ID: 1, Role: "user", Content: "没有归属", CreatedAt: base},
			},
		},
	}
	svc := newTestService(store, sessions, nil)
	n, err := svc.BackfillSession(context.Background(), "s1")
	if err != nil || n != 3 {
		t.Fatalf("BackfillSession = %d, %v", n, err)
	}
	got := store.snapshot()
	if len(got) != 3 {
		t.Fatalf("chunks = %+v", got)
	}
	if got[0].SeqStart != 1 || got[0].SeqEnd != 2 || got[0].Text != "小明：你好\n助手：你好呀" {
		t.Errorf("chunk0 = %+v", got[0])
	}
	if got[1].SeqStart != 3 || got[1].SeqEnd != 3 || got[2].SeqStart != 6 || got[2].SeqEnd != 6 {
		t.Errorf("chunk seqs = %+v %+v", got[1], got[2])
	}
	for _, c := range got {
		if c.ChannelID != "qq-main" || c.Scope != channel.ScopeC2C || c.PeerID != "u1" || c.SessionID != "s1" || c.Status != StatusActive || c.Kind != KindTranscript {
			t.Errorf("chunk attribution = %+v", c)
		}
		if c.CreatedAt.IsZero() {
			t.Errorf("chunk created_at missing")
		}
	}
	// idempotent
	if n, err := svc.BackfillSession(context.Background(), "s1"); err != nil || n != 0 {
		t.Fatalf("second backfill = %d, %v", n, err)
	}
	// only new messages are picked up
	sessions.messages["s1"] = append(sessions.messages["s1"], session.Message{ID: 7, Role: "assistant", Content: "好耶", CreatedAt: base.Add(6 * time.Second)})
	if n, err := svc.BackfillSession(context.Background(), "s1"); err != nil || n != 1 {
		t.Fatalf("incremental backfill = %d, %v", n, err)
	}
	got = store.snapshot()
	if len(got) != 4 || got[3].SeqStart != 7 || got[3].Text != "助手：好耶" {
		t.Errorf("incremental chunk = %+v", got[3])
	}
	// unattributed session chunks are stored but marked unattributed
	if n, err := svc.BackfillSession(context.Background(), "s2"); err != nil || n != 1 {
		t.Fatalf("unattributed backfill = %d, %v", n, err)
	}
	got = store.snapshot()
	if got[4].Status != StatusUnattributed {
		t.Errorf("unattributed chunk status = %q", got[4].Status)
	}
	// missing session is a no-op
	if n, err := svc.BackfillSession(context.Background(), "nope"); err != nil || n != 0 {
		t.Fatalf("missing session = %d, %v", n, err)
	}
}

func TestBackfillUsesEmbedderAndDegradesGracefully(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	sessions := &fakeSessions{
		sessions: map[string]session.Session{
			"s1": {ID: "s1", ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"},
			"s2": {ID: "s2"},
		},
		messages: map[string][]session.Message{
			"s1": {{ID: 1, Role: "user", Content: "你好", CreatedAt: base}, {ID: 2, Role: "user", Content: "在吗", CreatedAt: base.Add(time.Second)}},
			"s2": {{ID: 1, Role: "user", Content: "无归属", CreatedAt: base}},
		},
	}
	store := &fakeStore{}
	emb := &fakeEmbedder{model: "emb", dims: 2, fn: func(_ context.Context, texts []string) ([][]float32, error) {
		out := make([][]float32, len(texts))
		for i := range texts {
			out[i] = []float32{float32(i + 1), 1}
		}
		return out, nil
	}}
	svc := newTestService(store, sessions, emb)
	if n, err := svc.BackfillSession(context.Background(), "s1"); err != nil || n != 2 {
		t.Fatalf("backfill = %d, %v", n, err)
	}
	got := store.snapshot()
	for i, c := range got {
		if c.EmbedModel != "emb" || c.Dims != 2 || len(c.Vector) != 2 {
			t.Errorf("chunk %d vector fields = model %q dims %d vec %v", i, c.EmbedModel, c.Dims, c.Vector)
		}
	}
	if emb.callCount() != 1 {
		t.Errorf("embedder should be called once per backfill batch, calls=%d", emb.callCount())
	}
	// unattributed session: embedder must not be called
	before := emb.callCount()
	if n, err := svc.BackfillSession(context.Background(), "s2"); err != nil || n != 1 {
		t.Fatalf("unattributed = %d, %v", n, err)
	}
	if emb.callCount() != before {
		t.Errorf("unattributed session called embedder")
	}
	// embed failure: chunks still inserted without vectors, no error
	sessions.sessions["s3"] = session.Session{ID: "s3", ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u3"}
	sessions.messages["s3"] = []session.Message{{ID: 1, Role: "user", Content: "新消息", CreatedAt: base}}
	emb.fn = func(_ context.Context, _ []string) ([][]float32, error) { return nil, errors.New("down") }
	n, err := svc.BackfillSession(context.Background(), "s3")
	if err != nil || n != 1 {
		t.Fatalf("degraded backfill = %d, %v", n, err)
	}
	for _, c := range store.snapshot() {
		if c.SessionID == "s3" && (len(c.Vector) != 0 || !svc.vecDown.Load()) {
			t.Errorf("s3 chunk = %+v vecDown=%v", c, svc.vecDown.Load())
		}
	}
	// wrong dims from embedder also degrades
	sessions.sessions["s4"] = session.Session{ID: "s4", ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u4"}
	sessions.messages["s4"] = []session.Message{{ID: 1, Role: "user", Content: "新消息四", CreatedAt: base}}
	emb.fn = func(_ context.Context, texts []string) ([][]float32, error) {
		return [][]float32{{1, 2, 3}}, nil // wrong dims
	}
	if n, err := svc.BackfillSession(context.Background(), "s4"); err != nil || n != 1 {
		t.Fatalf("dims mismatch backfill = %d, %v", n, err)
	}
}

func TestBackfillErrors(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{}
	svc := newTestService(store, sessions, nil)
	sessions.getErr = errors.New("boom")
	if _, err := svc.BackfillSession(context.Background(), "s1"); err == nil {
		t.Errorf("expected get session error")
	}
	sessions.getErr = nil
	sessions.listMsgsErr = errors.New("boom")
	sessions.sessions = map[string]session.Session{"s1": {ID: "s1", ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p"}}
	if _, err := svc.BackfillSession(context.Background(), "s1"); err == nil {
		t.Errorf("expected list messages error")
	}
	sessions.listMsgsErr = nil
	store.insertErr = errors.New("insert fail")
	sessions.messages = map[string][]session.Message{"s1": {{ID: 1, Role: "user", Content: "hi"}}}
	if _, err := svc.BackfillSession(context.Background(), "s1"); err == nil {
		t.Errorf("expected insert error")
	}
	// nil/invalid input is a no-op
	if n, err := svc.BackfillSession(context.Background(), ""); err != nil || n != 0 {
		t.Errorf("empty session id = %d, %v", n, err)
	}
}

func TestBackfillAllAndVectors(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	sessions := &fakeSessions{
		sessions: map[string]session.Session{
			"s1": {ID: "s1", ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1"},
			"s2": {ID: "s2", ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p2"},
		},
		messages: map[string][]session.Message{
			"s1": {{ID: 1, Role: "user", Content: "a"}},
			"s2": {{ID: 1, Role: "user", Content: "b"}, {ID: 2, Role: "user", Content: "c"}},
		},
	}
	store := &fakeStore{}
	svc := newTestService(store, sessions, nil)
	n, err := svc.BackfillAll(context.Background())
	if err != nil || n != 3 {
		t.Fatalf("BackfillAll = %d, %v", n, err)
	}
	if n, err := svc.BackfillAll(context.Background()); err != nil || n != 0 {
		t.Fatalf("second BackfillAll = %d, %v", n, err)
	}
	sessions.listErr = errors.New("list fail")
	if _, err := svc.BackfillAll(context.Background()); err == nil {
		t.Errorf("expected list sessions error")
	}
	sessions.listErr = nil
	// cancelled ctx stops mid-sweep
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.BackfillAll(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled BackfillAll err = %v", err)
	}

	// vector backfill over > batchSize chunks
	store2 := &fakeStore{}
	for i := 0; i < 40; i++ {
		c := activeChunk(int64(i+1), "c", channel.ScopeC2C, "p1", "s1", int64(i+1), int64(i+1), fmt.Sprintf("片段%d", i), base)
		store2.chunks = append(store2.chunks, c)
	}
	emb := &fakeEmbedder{model: "emb", dims: 2, fn: func(_ context.Context, texts []string) ([][]float32, error) {
		out := make([][]float32, len(texts))
		for i := range texts {
			out[i] = []float32{1, float32(len(texts) + i)}
		}
		return out, nil
	}}
	svc2 := newTestService(store2, nil, emb)
	done, err := svc2.BackfillVectors(context.Background())
	if err != nil || done != 40 {
		t.Fatalf("BackfillVectors = %d, %v", done, err)
	}
	for _, c := range store2.snapshot() {
		if c.EmbedModel != "emb" || c.Dims != 2 || len(c.Vector) != 2 {
			t.Errorf("chunk %d not updated: %+v", c.ID, c)
		}
	}
	if n, err := svc2.BackfillVectors(context.Background()); err != nil || n != 0 {
		t.Fatalf("second BackfillVectors = %d, %v", n, err)
	}
	// stale model/dims are re-embedded
	store2.chunks[0].EmbedModel = "old"
	if n, err := svc2.BackfillVectors(context.Background()); err != nil || n != 1 {
		t.Fatalf("stale vector = %d, %v", n, err)
	}
	// no embedder is a no-op
	if n, err := newTestService(store2, nil, nil).BackfillVectors(context.Background()); err != nil || n != 0 {
		t.Fatalf("no embedder BackfillVectors = %d, %v", n, err)
	}
	// embed error surfaces and leaves remaining pending
	store2.chunks[1].EmbedModel = "old"
	emb.fn = func(_ context.Context, _ []string) ([][]float32, error) { return nil, errors.New("down") }
	if n, err := svc2.BackfillVectors(context.Background()); err == nil || n != 0 {
		t.Fatalf("embed down BackfillVectors = %d, %v", n, err)
	}
	// update error surfaces
	emb.fn = nil
	store2.updateErr = errors.New("update fail")
	if _, err := svc2.BackfillVectors(context.Background()); err == nil {
		t.Errorf("expected update error")
	}
}

func TestServiceEnabledAndWorker(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	sessions := &fakeSessions{
		sessions: map[string]session.Session{
			"s1": {ID: "s1", ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1"},
			"s2": {ID: "s2", ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p2"},
		},
		messages: map[string][]session.Message{
			"s1": {{ID: 1, Role: "user", Content: "启动时回填"}},
			"s2": {{ID: 1, Role: "user", Content: "排队回填", CreatedAt: base}},
		},
	}
	store := &fakeStore{}
	var sw sync.RWMutex
	enabled := true
	svc := NewService(Options{
		Store: store, Sessions: sessions, Logger: discardLogger(),
		Enabled: func() bool { sw.RLock(); defer sw.RUnlock(); return enabled },
	})
	if !svc.Enabled() {
		t.Fatalf("Enabled should be true")
	}
	// Enqueue on a nil service and empty id are safe
	(*Service)(nil).EnqueueBackfill("s1")
	svc.EnqueueBackfill("")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(ctx, time.Hour)
	}()
	waitFor(t, 2*time.Second, func() bool {
		return len(store.snapshot()) >= 2
	})
	// turn off: enqueued work and sweeps are skipped
	sw.Lock()
	enabled = false
	sw.Unlock()
	sessions.messages["s2"] = append(sessions.messages["s2"], session.Message{ID: 2, Role: "user", Content: "停用期间"})
	svc.EnqueueBackfill("s2")
	time.Sleep(30 * time.Millisecond)
	if len(store.snapshot()) != 2 {
		t.Errorf("disabled worker should not backfill: %d", len(store.snapshot()))
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit on cancel")
	}

	// nil service Run returns immediately; zero interval uses default
	(*Service)(nil).Run(context.Background(), 0)
}

func TestServiceEnqueueWhenQueueFull(t *testing.T) {
	svc := NewService(Options{Logger: discardLogger()})
	for i := 0; i < cap(svc.jobs)+10; i++ {
		svc.EnqueueBackfill(fmt.Sprintf("s%d", i))
	}
	if len(svc.jobs) != cap(svc.jobs) {
		t.Fatalf("queue len = %d, want full %d", len(svc.jobs), cap(svc.jobs))
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v", timeout)
}
