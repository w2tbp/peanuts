package storage

import (
	"context"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/memory"
)

func TestDiaryUpsertSearchAndStats(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	peer1 := memory.PeerRef{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1"}
	peer2 := memory.PeerRef{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p2"}

	id1, err := db.UpsertDiary(ctx, memory.Diary{
		ChannelID: peer1.ChannelID, Scope: peer1.Scope, PeerID: peer1.PeerID,
		Day: "2026-06-01", Content: "笔记：用户喜欢草莓蛋糕", Decay: 0.95, CreatedAt: at, UpdatedAt: at,
	})
	if err != nil {
		t.Fatalf("UpsertDiary: %v", err)
	}
	id2, err := db.UpsertDiary(ctx, memory.Diary{
		ChannelID: peer1.ChannelID, Scope: peer1.Scope, PeerID: peer1.PeerID,
		Day: "2026-06-01", Content: "笔记：用户喜欢草莓布丁", Decay: 0.9, CreatedAt: at.Add(time.Hour), UpdatedAt: at.Add(time.Hour),
	})
	if err != nil || id2 != id1 {
		t.Fatalf("UpsertDiary update = %d, %v; want id %d", id2, err, id1)
	}
	got, err := db.SearchDiaries(ctx, memory.DiaryQuery{
		ChannelID: peer1.ChannelID, Scope: peer1.Scope, PeerID: peer1.PeerID,
		Terms: []string{"草莓", "布丁"}, Limit: 10,
	})
	if err != nil || len(got) != 1 {
		t.Fatalf("SearchDiaries = %+v, %v", got, err)
	}
	if got[0].Content != "笔记：用户喜欢草莓布丁" || got[0].Decay != 0.9 || got[0].Status != memory.StatusActive {
		t.Errorf("diary round-trip = %+v", got[0])
	}
	if !got[0].CreatedAt.Equal(at) || !got[0].UpdatedAt.Equal(at.Add(time.Hour)) {
		t.Errorf("diary timestamps = %v / %v", got[0].CreatedAt, got[0].UpdatedAt)
	}
	if hits, err := db.SearchDiaries(ctx, memory.DiaryQuery{
		ChannelID: peer2.ChannelID, Scope: peer2.Scope, PeerID: peer2.PeerID,
		Terms: []string{"草莓"}, Limit: 10,
	}); err != nil || len(hits) != 0 {
		t.Errorf("other peer leaked diary: %+v, %v", hits, err)
	}
	if _, err := db.UpsertDiary(ctx, memory.Diary{
		ChannelID: peer2.ChannelID, Scope: peer2.Scope, PeerID: peer2.PeerID,
		Day: "2026-06-02", Content: "归档日记", Status: memory.StatusArchived, CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		t.Fatalf("UpsertDiary archived: %v", err)
	}
	if hits, err := db.SearchDiaries(ctx, memory.DiaryQuery{
		ChannelID: peer2.ChannelID, Scope: peer2.Scope, PeerID: peer2.PeerID,
		Terms: []string{"归档"}, Limit: 10,
	}); err != nil || len(hits) != 0 {
		t.Errorf("archived diary returned: %+v, %v", hits, err)
	}
	if hits, err := db.SearchDiaries(ctx, memory.DiaryQuery{
		ChannelID: peer1.ChannelID, Scope: peer1.Scope, PeerID: peer1.PeerID, Terms: nil, Limit: 10,
	}); err != nil || len(hits) != 0 {
		t.Errorf("empty terms = %+v, %v", hits, err)
	}

	st, err := db.MemoryStats(ctx, "", 0)
	if err != nil {
		t.Fatalf("MemoryStats: %v", err)
	}
	if st.Diaries != 2 || st.DiariesActive != 1 {
		t.Errorf("diary stats = %d/%d, want 2/1", st.Diaries, st.DiariesActive)
	}
	if _, err := db.UpsertDiary(ctx, memory.Diary{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1", Day: "2026-06-01", Content: "  ",
	}); err == nil {
		t.Error("empty diary content should fail")
	}
}

func TestEdgesReplaceAndSearch(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	peer1 := memory.PeerRef{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1"}
	peer2 := memory.PeerRef{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p2"}

	n, err := db.ReplaceEdges(ctx, peer1, []memory.Edge{
		{Src: "用户", Rel: "喜欢", Dst: "草莓蛋糕", Weight: 0.9, SourceFactID: 7, CreatedAt: at, UpdatedAt: at},
		{Src: "用户", Rel: "住在", Dst: "上海", Weight: 0.5, SourceFactID: 8, CreatedAt: at, UpdatedAt: at},
	})
	if err != nil || n != 2 {
		t.Fatalf("ReplaceEdges = %d, %v", n, err)
	}
	edges, err := db.SearchEdges(ctx, memory.EdgeQuery{
		ChannelID: peer1.ChannelID, Scope: peer1.Scope, PeerID: peer1.PeerID,
		Terms: []string{"草莓"}, Limit: 10,
	})
	if err != nil || len(edges) != 1 {
		t.Fatalf("SearchEdges = %+v, %v", edges, err)
	}
	e := edges[0]
	if e.Src != "用户" || e.Rel != "喜欢" || e.Dst != "草莓蛋糕" || e.Weight != 0.9 || e.SourceFactID != 7 || e.Status != memory.StatusActive {
		t.Errorf("edge round-trip = %+v", e)
	}
	edges, err = db.SearchEdges(ctx, memory.EdgeQuery{
		ChannelID: peer1.ChannelID, Scope: peer1.Scope, PeerID: peer1.PeerID,
		Terms: []string{"用户", "上海"}, Limit: 10,
	})
	if err != nil || len(edges) != 1 || edges[0].Dst != "上海" {
		t.Fatalf("AND edge search = %+v, %v", edges, err)
	}
	if edges, err := db.SearchEdges(ctx, memory.EdgeQuery{
		ChannelID: peer2.ChannelID, Scope: peer2.Scope, PeerID: peer2.PeerID,
		Terms: []string{"用户"}, Limit: 10,
	}); err != nil || len(edges) != 0 {
		t.Errorf("other peer leaked edges: %+v, %v", edges, err)
	}

	// Replace prunes the peer's previous active edges and inserts the new set.
	n, err = db.ReplaceEdges(ctx, peer1, []memory.Edge{
		{Src: "用户", Rel: "改喜欢", Dst: "草莓布丁", Weight: 0.7, SourceFactID: 9, CreatedAt: at, UpdatedAt: at},
	})
	if err != nil || n != 1 {
		t.Fatalf("ReplaceEdges second = %d, %v", n, err)
	}
	if edges, err := db.SearchEdges(ctx, memory.EdgeQuery{
		ChannelID: peer1.ChannelID, Scope: peer1.Scope, PeerID: peer1.PeerID,
		Terms: []string{"蛋糕"}, Limit: 10,
	}); err != nil || len(edges) != 0 {
		t.Errorf("stale edge kept: %+v, %v", edges, err)
	}
	st, err := db.MemoryStats(ctx, "", 0)
	if err != nil {
		t.Fatalf("MemoryStats: %v", err)
	}
	if st.Edges != 1 || st.EdgesActive != 1 {
		t.Errorf("edge stats = %d/%d, want 1/1", st.Edges, st.EdgesActive)
	}
	if _, err := db.ReplaceEdges(ctx, memory.PeerRef{}, nil); err == nil {
		t.Error("ReplaceEdges without attribution should fail")
	}
}

func TestConsolidateSourceQueries(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	day1 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)
	day3 := day1.AddDate(0, 0, 2)
	inDay1 := day1.Add(10 * time.Hour)
	inDay2 := day2.Add(10 * time.Hour)
	p1 := memory.PeerRef{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1"}

	insertChunk := func(peer string, importance float64, text string, status string, created time.Time) {
		t.Helper()
		if _, err := db.InsertChunk(ctx, memory.Chunk{
			ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: peer, SessionID: "s-" + peer,
			SeqStart: 1, SeqEnd: 2, Text: text, Importance: importance, Status: status, CreatedAt: created,
		}); err != nil {
			t.Fatalf("InsertChunk: %v", err)
		}
	}
	insertChunk("p1", 0.2, "低重要度对话", memory.StatusActive, inDay1)
	insertChunk("p1", 0.8, "高重要度对话", memory.StatusActive, inDay1.Add(time.Minute))
	insertChunk("p1", 0.9, "第二天的对话", memory.StatusActive, inDay2)
	insertChunk("p1", 0.9, "归档对话", memory.StatusArchived, inDay1)
	insertChunk("p2", 0.5, "p2 的对话", memory.StatusActive, inDay1)

	insertFact := func(peer, stmt string, importance float64, status string, created, updated time.Time) {
		t.Helper()
		if _, err := db.InsertFact(ctx, memory.Fact{
			ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: peer, Statement: stmt,
			Importance: importance, Status: status, CreatedAt: created, UpdatedAt: updated,
		}); err != nil {
			t.Fatalf("InsertFact: %v", err)
		}
	}
	insertFact("p1", "当天新增笔记", 0.7, memory.StatusActive, inDay1, inDay1)
	insertFact("p1", "当天更新旧笔记", 0.6, memory.StatusActive, day1.AddDate(0, 0, -5), inDay1)
	insertFact("p1", "另一天更新笔记", 0.9, memory.StatusActive, day1.AddDate(0, 0, -5), inDay2)
	insertFact("p1", "归档笔记", 0.9, memory.StatusArchived, inDay1, inDay1)
	insertFact("p2", "p2 笔记", 0.5, memory.StatusActive, inDay1, inDay1)

	peers, err := db.ConsolidatePeers(ctx, day1, day2, 10)
	if err != nil {
		t.Fatalf("ConsolidatePeers: %v", err)
	}
	if len(peers) != 2 || peers[0].PeerID != "p1" || peers[1].PeerID != "p2" {
		t.Fatalf("peers = %+v", peers)
	}

	chunks, err := db.ChunksBetween(ctx, p1, day1, day2, 10)
	if err != nil || len(chunks) != 2 {
		t.Fatalf("ChunksBetween = %+v, %v", chunks, err)
	}
	if chunks[0].Text != "高重要度对话" || chunks[1].Text != "低重要度对话" {
		t.Errorf("chunks order = %q, %q", chunks[0].Text, chunks[1].Text)
	}

	touched, err := db.FactsTouchedBetween(ctx, p1, day1, day2, 10)
	if err != nil || len(touched) != 2 {
		t.Fatalf("FactsTouchedBetween = %+v, %v", touched, err)
	}
	if touched[0].Statement != "当天新增笔记" || touched[1].Statement != "当天更新旧笔记" {
		t.Errorf("touched facts order = %q, %q", touched[0].Statement, touched[1].Statement)
	}
	active, err := db.ActiveFacts(ctx, p1, 10)
	if err != nil || len(active) != 3 {
		t.Fatalf("ActiveFacts = %+v, %v", active, err)
	}
	if active[0].Statement != "另一天更新笔记" || active[1].Statement != "当天新增笔记" {
		t.Errorf("active facts order = %q, %q", active[0].Statement, active[1].Statement)
	}
	if got, err := db.ConsolidatePeers(ctx, day3, day3.AddDate(0, 0, 1), 10); err != nil || len(got) != 0 {
		t.Errorf("empty day peers = %+v, %v", got, err)
	}
}
