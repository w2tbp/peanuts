package storage

import (
	"context"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/memory"
)

func TestFactInsertSearchAndStats(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	fact := func(peer, scope, statement, status string, importance float64) memory.Fact {
		return memory.Fact{
			ChannelID: "qq-main", Scope: channel.Scope(scope), PeerID: peer,
			Statement: statement, Importance: importance, Confidence: 0.8,
			Status: status, CreatedAt: at, UpdatedAt: at,
		}
	}
	mustInsert := func(f memory.Fact) int64 {
		t.Helper()
		id, err := db.InsertFact(ctx, f)
		if err != nil {
			t.Fatalf("InsertFact(%q): %v", f.Statement, err)
		}
		return id
	}
	idA := mustInsert(fact("p1", "c2c", "用户喜欢草莓蛋糕", memory.StatusActive, 0.4))
	idB := mustInsert(memory.Fact{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1",
		Subject: "用户", Predicate: "过敏", Object: "草莓",
		Statement: "用户对草莓过敏", Importance: 0.9, Confidence: 0.8,
		Status: memory.StatusActive, Shared: true, SourceChunkID: 42,
		CreatedAt: at, UpdatedAt: at,
	})
	idC := mustInsert(fact("p1", "c2c", "Likes Strawberry Cake", memory.StatusActive, 0.6))
	mustInsert(fact("p1", "c2c", "归档的草莓笔记", memory.StatusArchived, 0.99))
	mustInsert(fact("p1", "c2c", "遗忘的草莓笔记", memory.StatusForgotten, 0.98))
	mustInsert(fact("p2", "c2c", "p2 也喜欢草莓", memory.StatusActive, 0.7))
	mustInsert(fact("p1", "group", "群里的草莓讨论", memory.StatusActive, 0.5))

	if idA != 1 || idB != 2 || idC != 3 {
		t.Fatalf("ids = %d %d %d", idA, idB, idC)
	}
	// Shared and source chunk round-trip and validation rejects bad rows.
	gotB, err := db.SearchFacts(ctx, memory.FactQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"过敏"}, Limit: 10,
	})
	if err != nil || len(gotB) != 1 {
		t.Fatalf("search 过敏 = %+v, %v", gotB, err)
	}
	if !gotB[0].Shared || gotB[0].SourceChunkID != 42 || gotB[0].Subject != "用户" || gotB[0].Predicate != "过敏" || gotB[0].Object != "草莓" {
		t.Errorf("fact round-trip = %+v", gotB[0])
	}
	if _, err := db.InsertFact(ctx, memory.Fact{Statement: "x"}); err == nil {
		t.Error("InsertFact empty attribution should fail")
	}
	if _, err := db.InsertFact(ctx, memory.Fact{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Statement: "  ",
	}); err == nil {
		t.Error("InsertFact empty statement should fail")
	}

	// Active-only, same-peer, AND semantics, importance ordering, limit.
	hits, err := db.SearchFacts(ctx, memory.FactQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"草莓"}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchFacts: %v", err)
	}
	if len(hits) != 2 || hits[0].ID != idB || hits[1].ID != idA {
		t.Fatalf("草莓 hits = %+v", hits)
	}
	hits, err = db.SearchFacts(ctx, memory.FactQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"草莓", "过敏"}, Limit: 10,
	})
	if err != nil || len(hits) != 1 || hits[0].ID != idB {
		t.Fatalf("AND hits = %+v, %v", hits, err)
	}
	hits, err = db.SearchFacts(ctx, memory.FactQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"strawberry"}, Limit: 10,
	})
	if err != nil || len(hits) != 1 || hits[0].ID != idC {
		t.Fatalf("case-insensitive hits = %+v, %v", hits, err)
	}
	hits, err = db.SearchFacts(ctx, memory.FactQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"草莓"}, Limit: 1,
	})
	if err != nil || len(hits) != 1 || hits[0].ID != idB {
		t.Fatalf("limit hits = %+v, %v", hits, err)
	}
	// LIKE wildcards are matched literally.
	hits, err = db.SearchFacts(ctx, memory.FactQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"%"}, Limit: 10,
	})
	if err != nil || len(hits) != 0 {
		t.Fatalf("wildcard hits = %+v, %v", hits, err)
	}
	// Invalid queries are no-ops.
	for _, q := range []memory.FactQuery{
		{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: nil, Limit: 10},
		{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"草莓"}, Limit: 0},
		{ChannelID: "qq-main", Scope: channel.ScopeC2C, Terms: []string{"草莓"}, Limit: 10},
	} {
		if hits, err := db.SearchFacts(ctx, q); err != nil || len(hits) != 0 {
			t.Errorf("invalid query %+v = %+v, %v", q, hits, err)
		}
	}

	st, err := db.MemoryStats(ctx, "", 0)
	if err != nil {
		t.Fatalf("MemoryStats: %v", err)
	}
	if st.Facts != 7 || st.FactsActive != 5 {
		t.Errorf("fact stats = total %d active %d, want 7/5", st.Facts, st.FactsActive)
	}
}

func TestForgetPeerThreeModes(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)

	seed := func(peer string) {
		t.Helper()
		chunk := memory.Chunk{
			ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: peer,
			SessionID: "s-" + peer, SeqStart: 1, SeqEnd: 2, Text: peer + " 草莓记忆",
			Status: memory.StatusActive, CreatedAt: at,
		}
		if _, err := db.InsertChunk(ctx, chunk); err != nil {
			t.Fatalf("InsertChunk %s: %v", peer, err)
		}
		if _, err := db.InsertFact(ctx, memory.Fact{
			ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: peer,
			Statement: peer + " 的笔记", Status: memory.StatusActive, CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatalf("InsertFact %s: %v", peer, err)
		}
		if _, err := db.sql.ExecContext(ctx,
			`INSERT INTO mem_diary (channel_id, scope, peer_id, day, content, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			"qq-main", "c2c", peer, "2026-06-02", peer+" 日记", at.Unix(), at.Unix()); err != nil {
			t.Fatalf("insert diary %s: %v", peer, err)
		}
		for i := 0; i < 2; i++ {
			if _, err := db.sql.ExecContext(ctx,
				`INSERT INTO mem_edges (channel_id, scope, peer_id, src, rel, dst, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				"qq-main", "c2c", peer, peer, "likes", "草莓", at.Unix(), at.Unix()); err != nil {
				t.Fatalf("insert edge %s: %v", peer, err)
			}
		}
	}
	seed("p1")
	seed("p2")

	count := func(table, where string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE `+where, args...).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}

	// break: chunks/facts/diaries forgotten, edges removed; other peer untouched.
	res, err := db.ForgetPeer(ctx, "qq-main", channel.ScopeC2C, "p1", memory.ForgetBreak)
	if err != nil {
		t.Fatalf("ForgetBreak: %v", err)
	}
	if res.Chunks != 1 || res.Facts != 1 || res.Diaries != 1 || res.Edges != 2 || res.Total() != 3 {
		t.Fatalf("break result = %+v", res)
	}
	if n := count("mem_chunks", "peer_id = ? AND status = 'forgotten'", "p1"); n != 1 {
		t.Errorf("forgotten chunks = %d", n)
	}
	if n := count("mem_facts", "peer_id = ? AND status = 'forgotten'", "p1"); n != 1 {
		t.Errorf("forgotten facts = %d", n)
	}
	if n := count("mem_edges", "peer_id = ?", "p1"); n != 0 {
		t.Errorf("p1 edges after break = %d", n)
	}
	if n := count("mem_diary", "peer_id = ? AND status = 'forgotten'", "p1"); n != 1 {
		t.Errorf("p1 diary after break = %d", n)
	}
	if n := count("mem_chunks", "peer_id = ? AND status = 'active'", "p2"); n != 1 {
		t.Errorf("p2 chunk touched by break: %d", n)
	}
	if hits, err := db.SearchFacts(ctx, memory.FactQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"笔记"}, Limit: 10,
	}); err != nil || len(hits) != 0 {
		t.Errorf("break should hide facts: %+v, %v", hits, err)
	}
	if diaries, err := db.SearchDiaries(ctx, memory.DiaryQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Terms: []string{"日记"}, Limit: 10,
	}); err != nil || len(diaries) != 0 {
		t.Errorf("break should hide diaries: %+v, %v", diaries, err)
	}

	// archive: status archived, edges and diaries kept but hidden.
	res, err = db.ForgetPeer(ctx, "qq-main", channel.ScopeC2C, "p2", memory.ForgetArchive)
	if err != nil {
		t.Fatalf("ForgetArchive: %v", err)
	}
	if res.Chunks != 1 || res.Facts != 1 || res.Diaries != 1 || res.Edges != 2 || res.Total() != 3 {
		t.Fatalf("archive result = %+v", res)
	}
	if n := count("mem_chunks", "peer_id = ? AND status = 'archived'", "p2"); n != 1 {
		t.Errorf("archived chunks = %d", n)
	}
	if n := count("mem_facts", "peer_id = ? AND status = 'archived'", "p2"); n != 1 {
		t.Errorf("archived facts = %d", n)
	}
	if n := count("mem_edges", "peer_id = ? AND status = 'archived'", "p2"); n != 2 {
		t.Errorf("p2 edges after archive = %d", n)
	}
	if n := count("mem_diary", "peer_id = ? AND status = 'archived'", "p2"); n != 1 {
		t.Errorf("p2 diary after archive = %d", n)
	}
	if edges, err := db.SearchEdges(ctx, memory.EdgeQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p2", Terms: []string{"草莓"}, Limit: 10,
	}); err != nil || len(edges) != 0 {
		t.Errorf("archive should hide edges: %+v, %v", edges, err)
	}
	if diaries, err := db.SearchDiaries(ctx, memory.DiaryQuery{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p2", Terms: []string{"日记"}, Limit: 10,
	}); err != nil || len(diaries) != 0 {
		t.Errorf("archive should hide diaries: %+v, %v", diaries, err)
	}

	// delete: all rows for the peer removed.
	res, err = db.ForgetPeer(ctx, "qq-main", channel.ScopeC2C, "p2", memory.ForgetDelete)
	if err != nil {
		t.Fatalf("ForgetDelete: %v", err)
	}
	if res.Chunks != 1 || res.Facts != 1 || res.Diaries != 1 || res.Edges != 2 || res.Total() != 3 {
		t.Fatalf("delete result = %+v", res)
	}
	for _, table := range []string{"mem_chunks", "mem_facts", "mem_diary", "mem_edges"} {
		if n := count(table, "peer_id = ?", "p2"); n != 0 {
			t.Errorf("%s rows after delete = %d", table, n)
		}
	}
	if cur, err := db.ChunkCursor(ctx, "s-p2"); err != nil || cur != 2 {
		t.Errorf("cursor after delete = %d, %v; want 2 (must not re-backfill)", cur, err)
	}

	if _, err := db.ForgetPeer(ctx, "", "", "", memory.ForgetBreak); err == nil {
		t.Error("empty peer should fail")
	}
	if _, err := db.ForgetPeer(ctx, "", "", "p1", "nuke"); err == nil {
		t.Error("invalid mode should fail")
	}
}

func TestDeleteChunksByPeerPreservesCursor(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)
	if _, err := db.InsertChunk(ctx, memory.Chunk{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", SessionID: "sx",
		SeqStart: 3, SeqEnd: 7, Text: "要被删除的记忆", Status: memory.StatusActive, CreatedAt: at,
	}); err != nil {
		t.Fatalf("InsertChunk: %v", err)
	}
	n, err := db.DeleteChunksByPeer(ctx, "qq-main", channel.ScopeC2C, "p1")
	if err != nil || n != 1 {
		t.Fatalf("DeleteChunksByPeer = %d, %v", n, err)
	}
	if cur, err := db.ChunkCursor(ctx, "sx"); err != nil || cur != 7 {
		t.Fatalf("cursor after DeleteChunksByPeer = %d, %v; want 7", cur, err)
	}
	if _, err := db.InsertChunk(ctx, memory.Chunk{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", SessionID: "sx",
		SeqStart: 8, SeqEnd: 9, Text: "删除后的新记忆", Status: memory.StatusActive, CreatedAt: at,
	}); err != nil {
		t.Fatalf("InsertChunk new: %v", err)
	}
	if cur, err := db.ChunkCursor(ctx, "sx"); err != nil || cur != 9 {
		t.Fatalf("cursor after new chunk = %d, %v; want 9", cur, err)
	}
}
