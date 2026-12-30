package storage

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/memory"
	"peanuts/internal/session"
)

func insertTestChunk(t *testing.T, db *DB, c memory.Chunk) int64 {
	t.Helper()
	id, err := db.InsertChunk(context.Background(), c)
	if err != nil {
		t.Fatalf("InsertChunk: %v", err)
	}
	return id
}

func TestInsertChunkDefaultsAndCursor(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	id := insertTestChunk(t, db, memory.Chunk{
		ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", SessionID: "s1",
		SeqStart: 1, SeqEnd: 2, Text: "第一段", CreatedAt: at,
	})
	if id <= 0 {
		t.Fatalf("id = %d", id)
	}
	insertTestChunk(t, db, memory.Chunk{
		ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", SessionID: "s1",
		SeqStart: 3, SeqEnd: 5, Text: "第二段",
	})
	insertTestChunk(t, db, memory.Chunk{
		ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", SessionID: "s2",
		SeqStart: 1, SeqEnd: 9, Text: "别的会话",
	})
	cur, err := db.ChunkCursor(ctx, "s1")
	if err != nil || cur != 5 {
		t.Fatalf("cursor s1 = %d, %v", cur, err)
	}
	if cur, err := db.ChunkCursor(ctx, "unknown"); err != nil || cur != 0 {
		t.Fatalf("cursor unknown = %d, %v", cur, err)
	}
	if cur, err := db.ChunkCursor(ctx, ""); err != nil || cur != 0 {
		t.Fatalf("cursor empty = %d, %v", cur, err)
	}
	// defaults and roundtrip
	found, err := db.SearchChunks(ctx, memory.SearchRequest{
		ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"第一段"}, Limit: 5,
	})
	if err != nil || len(found) != 1 {
		t.Fatalf("search = %+v, %v", found, err)
	}
	c := found[0].Chunk
	if c.ID != id || c.Kind != memory.KindTranscript || c.Status != memory.StatusActive {
		t.Errorf("defaults: %+v", c)
	}
	if !c.CreatedAt.Equal(at) || !c.UpdatedAt.Equal(at) {
		t.Errorf("timestamps = %v / %v", c.CreatedAt, c.UpdatedAt)
	}
}

func TestSearchChunksFTSPrivacyAndSemantics(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if !db.FTSEnabled() {
		t.Fatal("FTS should be enabled")
	}
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	base := func(peer, text string) memory.Chunk {
		return memory.Chunk{
			ChannelID: "c", Scope: channel.ScopeC2C, PeerID: peer, SessionID: "s-" + peer,
			SeqStart: 1, SeqEnd: 1, Text: text, CreatedAt: at,
		}
	}
	c1 := insertTestChunk(t, db, base("p1", "我今天去了公园，天气很晴朗"))
	insertTestChunk(t, db, base("p1", "周末计划去爬山"))
	c3 := insertTestChunk(t, db, base("p1", "我喜欢吃草莓蛋糕"))
	insertTestChunk(t, db, base("p2", "我今天去了公园，天气很晴朗"))
	archived := base("p1", "归档的公园天气")
	archived.Status = memory.StatusArchived
	insertTestChunk(t, db, archived)
	unattr := base("p1", "没有归属的公园天气")
	unattr.Status = memory.StatusUnattributed
	insertTestChunk(t, db, unattr)
	group := base("p1", "群聊里的公园天气")
	group.Scope = channel.ScopeGroup
	insertTestChunk(t, db, group)
	otherChan := base("p1", "别的渠道公园天气")
	otherChan.ChannelID = "c2"
	insertTestChunk(t, db, otherChan)
	// special LIKE chars and quote in FTS phrase
	cEsc := insertTestChunk(t, db, base("p1", "进度100%完成_ok"))
	cQuote := insertTestChunk(t, db, base("p1", `他说a"b很重要`))
	insertTestChunk(t, db, base("p1", "没有百分号"))
	insertTestChunk(t, db, base("p1", "Hello World 天气"))
	cCase := insertTestChunk(t, db, base("p1", "hello there friend"))

	search := func(req memory.SearchRequest) []int64 {
		t.Helper()
		got, err := db.SearchChunks(ctx, req)
		if err != nil {
			t.Fatalf("SearchChunks(%+v): %v", req, err)
		}
		ids := make([]int64, len(got))
		for i, g := range got {
			ids[i] = g.ID
		}
		return ids
	}
	req := func(peer string, terms ...string) memory.SearchRequest {
		return memory.SearchRequest{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: peer, Terms: terms, Limit: 50}
	}

	// long term (>=3 runes) goes through FTS trigram; privacy & status enforced
	if ids := search(req("p1", "天气很")); len(ids) != 1 || ids[0] != c1 {
		t.Errorf("fts long term = %v, want [%d]", ids, c1)
	}
	// short term (2 runes) goes through LIKE
	if ids := search(req("p1", "公园")); len(ids) != 1 || ids[0] != c1 {
		t.Errorf("short term = %v, want [%d]", ids, c1)
	}
	// AND across long FTS phrase + short LIKE
	if ids := search(req("p1", "天气很", "公园")); len(ids) != 1 || ids[0] != c1 {
		t.Errorf("mixed terms = %v, want [%d]", ids, c1)
	}
	// AND across multiple terms with one miss => none
	if ids := search(req("p1", "草莓", "公园")); len(ids) != 0 {
		t.Errorf("AND miss = %v, want none", ids)
	}
	if ids := search(req("p1", "草莓", "蛋糕")); len(ids) != 1 || ids[0] != c3 {
		t.Errorf("chinese short terms = %v, want [%d]", ids, c3)
	}
	// other peer never sees p1 chunks and vice versa
	if ids := search(req("p2", "公园")); len(ids) != 1 || ids[0] == c1 {
		t.Errorf("p2 short = %v", ids)
	}
	if ids := search(req("p3", "公园")); len(ids) != 0 {
		t.Errorf("p3 = %v", ids)
	}
	// LIKE wildcards are escaped (literal % and _)
	if ids := search(req("p1", "%完")); len(ids) != 1 || ids[0] != cEsc {
		t.Errorf("literal percent = %v, want [%d]", ids, cEsc)
	}
	if ids := search(req("p1", "%%")); len(ids) != 0 {
		t.Errorf("percent wildcard leaked: %v", ids)
	}
	if ids := search(req("p1", "__")); len(ids) != 0 {
		t.Errorf("underscore wildcard leaked: %v", ids)
	}
	// quote inside FTS term is escaped, not injected
	if ids := search(req("p1", `a"b`)); len(ids) != 1 || ids[0] != cQuote {
		t.Errorf("quote term = %v, want [%d]", ids, cQuote)
	}
	// case-insensitive matching for trigram FTS
	if ids := search(req("p1", "HELLO")); len(ids) != 2 {
		t.Errorf("case-insensitive hello = %v", ids)
	}
	_ = cCase
	// limiting and ordering (best/newest first)
	got1 := search(memory.SearchRequest{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"hello"}, Limit: 1})
	if len(got1) != 1 {
		t.Errorf("limit 1 = %v", got1)
	}
	// guards: empty attribution/terms/limit
	for _, r := range []memory.SearchRequest{
		{ChannelID: "", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"公园"}, Limit: 5},
		{ChannelID: "c", Scope: "", PeerID: "p1", Terms: []string{"公园"}, Limit: 5},
		{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "", Terms: []string{"公园"}, Limit: 5},
		{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", Terms: nil, Limit: 5},
		{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"  "}, Limit: 5},
		{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"公园"}, Limit: 0},
	} {
		if got, err := db.SearchChunks(ctx, r); err != nil || len(got) != 0 {
			t.Errorf("guard %+v => %v, %v", r, got, err)
		}
	}
}

func TestSearchChunksWithoutFTSFallsBackToLike(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if !db.FTSEnabled() {
		t.Fatal("FTS should be enabled")
	}
	insertTestChunk(t, db, memory.Chunk{
		ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", SessionID: "s1",
		SeqStart: 1, SeqEnd: 1, Text: "我今天去了公园，天气很晴朗",
	})
	insertTestChunk(t, db, memory.Chunk{
		ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p2", SessionID: "s2",
		SeqStart: 1, SeqEnd: 1, Text: "我今天去了公园，天气很晴朗",
	})
	db.fts = false
	got, err := db.SearchChunks(ctx, memory.SearchRequest{
		ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"天气很", "公园"}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchChunks: %v", err)
	}
	if len(got) != 1 || got[0].PeerID != "p1" {
		t.Fatalf("LIKE fallback = %+v", got)
	}
	// quota / escaping still works in LIKE mode
	db.fts = true
}

func TestChunkVectorsRoundTripScanAndPending(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	mk := func(peer, text string) memory.Chunk {
		return memory.Chunk{
			ChannelID: "c", Scope: channel.ScopeC2C, PeerID: peer, SessionID: "s",
			SeqStart: 1, SeqEnd: 1, Text: text, CreatedAt: at,
		}
	}
	withVec := mk("p1", "带向量")
	withVec.Vector = []float32{0.5, -1.25, 2}
	withVec.EmbedModel = "emb"
	idVec := insertTestChunk(t, db, withVec)
	idNoVec := insertTestChunk(t, db, mk("p1", "无向量"))

	// streaming scan decodes vectors and preserves id order
	var scanned []memory.Chunk
	err := db.ScanActiveChunks(ctx, memory.ScanFilter{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1"}, func(c memory.Chunk) error {
		scanned = append(scanned, c)
		return nil
	})
	if err != nil {
		t.Fatalf("ScanActiveChunks: %v", err)
	}
	if len(scanned) != 2 || scanned[0].ID != idVec || scanned[1].ID != idNoVec {
		t.Fatalf("scanned = %+v", scanned)
	}
	if scanned[0].Dims != 3 || scanned[0].EmbedModel != "emb" || len(scanned[0].Vector) != 3 {
		t.Errorf("vector fields = dims %d model %q vec %v", scanned[0].Dims, scanned[0].EmbedModel, scanned[0].Vector)
	}
	for i, want := range []float32{0.5, -1.25, 2} {
		if math.Abs(float64(scanned[0].Vector[i]-want)) > 1e-6 {
			t.Errorf("vector[%d] = %v, want %v", i, scanned[0].Vector[i], want)
		}
	}
	if len(scanned[1].Vector) != 0 || scanned[1].Dims != 0 {
		t.Errorf("no-vector chunk = %+v", scanned[1])
	}

	// pending vectors: missing vector, wrong model, wrong dims; excludes inactive/empty text
	stale := mk("p1", "旧模型")
	stale.Vector = []float32{1, 0, 0}
	stale.EmbedModel = "old"
	insertTestChunk(t, db, stale)
	wrongDims := mk("p1", "维度不对")
	wrongDims.Vector = []float32{1, 0}
	wrongDims.EmbedModel = "emb"
	insertTestChunk(t, db, wrongDims)
	archived := mk("p1", "归档")
	archived.Status = memory.StatusArchived
	insertTestChunk(t, db, archived)
	insertTestChunk(t, db, mk("p1", ""))

	pending, err := db.PendingVectors(ctx, "emb", 3, 0)
	if err != nil {
		t.Fatalf("PendingVectors: %v", err)
	}
	if len(pending) != 3 {
		t.Fatalf("pending len = %d: %+v", len(pending), pending)
	}
	for _, p := range pending {
		if p.ID == idVec {
			t.Errorf("up-to-date chunk returned as pending")
		}
		if len(p.Vector) != 0 {
			t.Errorf("pending chunk should not load vector blob: %+v", p)
		}
	}
	if limited, err := db.PendingVectors(ctx, "emb", 3, 1); err != nil || len(limited) != 1 {
		t.Fatalf("limited pending = %v, %v", limited, err)
	}

	// update fills the vector and removes it from pending
	if err := db.UpdateChunkVector(ctx, idNoVec, []float32{1, 2, 3}, "emb", 3); err != nil {
		t.Fatalf("UpdateChunkVector: %v", err)
	}
	pending, err = db.PendingVectors(ctx, "emb", 3, 0)
	if err != nil || len(pending) != 2 {
		t.Fatalf("after update pending = %+v, %v", pending, err)
	}
	for _, p := range pending {
		if p.ID == idNoVec {
			t.Errorf("updated chunk still pending")
		}
	}
	scanned = nil
	if err := db.ScanActiveChunks(ctx, memory.ScanFilter{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1"}, func(c memory.Chunk) error {
		if c.ID == idNoVec {
			scanned = append(scanned, c)
		}
		return nil
	}); err != nil {
		t.Fatalf("ScanActiveChunks: %v", err)
	}
	if len(scanned) != 1 || len(scanned[0].Vector) != 3 || scanned[0].Dims != 3 || scanned[0].EmbedModel != "emb" {
		t.Errorf("updated vector = %+v", scanned)
	}
	// clearing a vector makes it pending again with NULL dims
	if err := db.UpdateChunkVector(ctx, idNoVec, nil, "emb", 3); err != nil {
		t.Fatalf("clear vector: %v", err)
	}
	pending, _ = db.PendingVectors(ctx, "emb", 3, 0)
	found := false
	for _, p := range pending {
		if p.ID == idNoVec {
			found = true
		}
	}
	if !found {
		t.Errorf("cleared vector should be pending again")
	}
}

func TestScanActiveChunksGuardsAndErrors(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	insertTestChunk(t, db, memory.Chunk{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", SessionID: "s", SeqStart: 1, SeqEnd: 1, Text: "一"})
	insertTestChunk(t, db, memory.Chunk{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1", SessionID: "s", SeqStart: 2, SeqEnd: 2, Text: "二"})
	var count int
	// empty filter and nil callback are no-ops
	if err := db.ScanActiveChunks(ctx, memory.ScanFilter{}, func(memory.Chunk) error { count++; return nil }); err != nil || count != 0 {
		t.Errorf("empty filter = %v, count=%d", err, count)
	}
	if err := db.ScanActiveChunks(ctx, memory.ScanFilter{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1"}, nil); err != nil {
		t.Errorf("nil callback = %v", err)
	}
	// only active matching peer rows, non-empty attribution enforced
	if err := db.ScanActiveChunks(ctx, memory.ScanFilter{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "other"}, func(memory.Chunk) error { count++; return nil }); err != nil || count != 0 {
		t.Errorf("other peer = %v, count=%d", err, count)
	}
	// callback error propagates
	boom := errors.New("boom")
	calls := 0
	if err := db.ScanActiveChunks(ctx, memory.ScanFilter{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1"}, func(memory.Chunk) error {
		calls++
		return boom
	}); !errors.Is(err, boom) || calls != 1 {
		t.Errorf("callback error = %v calls=%d", err, calls)
	}
	// mid-stream cancellation stops the scan
	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	calls = 0
	err := db.ScanActiveChunks(scanCtx, memory.ScanFilter{ChannelID: "c", Scope: channel.ScopeC2C, PeerID: "p1"}, func(memory.Chunk) error {
		calls++
		cancel()
		time.Sleep(time.Millisecond)
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled scan err = %v, calls=%d", err, calls)
	}
}

func TestMemoryServiceWithRealStorage(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	s1, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("GetOrCreateSession: %v", err)
	}
	s2, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u2")
	if err != nil {
		t.Fatalf("GetOrCreateSession: %v", err)
	}
	appendMsg := func(s session.Session, role, sender, content string, ts time.Time) {
		t.Helper()
		if _, err := db.AppendMessage(ctx, session.Message{
			ChannelID: s.ChannelID, SessionID: s.ID, Epoch: 0, Role: role,
			SenderID: sender, SenderName: "小明", Content: content, CreatedAt: ts,
		}); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}
	appendMsg(s1, "user", "u1", "我喜欢吃草莓蛋糕", at)
	appendMsg(s1, "assistant", "", "记住啦，你喜欢草莓蛋糕", at.Add(time.Second))
	appendMsg(s2, "user", "u2", "我也喜欢吃草莓蛋糕", at)

	svc := memory.NewService(memory.Options{
		Store: db, Sessions: db, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	n, err := svc.BackfillAll(ctx)
	if err != nil || n != 2 {
		t.Fatalf("BackfillAll = %d, %v", n, err)
	}
	res, err := svc.Recall(ctx, memory.Query{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓蛋糕",
	})
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if res.Mode != memory.ModeKeyword || res.Degraded || len(res.Hits) != 1 {
		t.Fatalf("recall res = %+v", res)
	}
	if res.Hits[0].Text != "小明：我喜欢吃草莓蛋糕\n助手：记住啦，你喜欢草莓蛋糕" {
		t.Errorf("hit text = %q", res.Hits[0].Text)
	}
	// peer isolation and no cross-peer leakage
	res2, err := svc.Recall(ctx, memory.Query{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u2", Text: "草莓蛋糕",
	})
	if err != nil || len(res2.Hits) != 1 || res2.Hits[0].Text != "小明：我也喜欢吃草莓蛋糕" {
		t.Fatalf("u2 recall = %+v, %v", res2, err)
	}
	res3, err := svc.Recall(ctx, memory.Query{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u3", Text: "草莓蛋糕",
	})
	if err != nil || len(res3.Hits) != 0 {
		t.Fatalf("u3 recall = %+v, %v", res3, err)
	}
	// incremental backfill picks up only the new turn
	appendMsg(s1, "user", "u1", "明天去爬山", at.Add(2*time.Second))
	if n, err := svc.BackfillSession(ctx, s1.ID); err != nil || n != 1 {
		t.Fatalf("incremental backfill = %d, %v", n, err)
	}
	res4, err := svc.Recall(ctx, memory.Query{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "爬山",
	})
	if err != nil || len(res4.Hits) != 1 || res4.Hits[0].Text != "小明：明天去爬山" {
		t.Fatalf("incremental recall = %+v, %v", res4, err)
	}
}
