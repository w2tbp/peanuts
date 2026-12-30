package storage

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/memory"
)

func TestUpdateSettingsAtomic(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.PutSetting(ctx, "keep.me", json.RawMessage(`1`)); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}
	if err := db.UpdateSettings(ctx,
		map[string]json.RawMessage{
			"rules.sticker_level": json.RawMessage(`"quiet"`),
			"memory.enabled":      json.RawMessage(`false`),
		},
		[]string{"keep.me"}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	m, err := db.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if string(m["rules.sticker_level"]) != `"quiet"` || string(m["memory.enabled"]) != `false` {
		t.Errorf("settings = %v", m)
	}
	if _, ok := m["keep.me"]; ok {
		t.Errorf("unset key still present: %v", m)
	}

	// Invalid JSON rejects the whole tx, including the unset.
	err = db.UpdateSettings(ctx,
		map[string]json.RawMessage{
			"a.ok":  json.RawMessage(`true`),
			"b.bad": json.RawMessage(`{`),
		},
		[]string{"rules.sticker_level"})
	if err == nil {
		t.Fatal("expected invalid json error")
	}
	m, _ = db.LoadSettings(ctx)
	if string(m["rules.sticker_level"]) != `"quiet"` {
		t.Errorf("partial update leaked: %v", m)
	}
	if _, ok := m["a.ok"]; ok {
		t.Errorf("partial set leaked: %v", m)
	}
}

func TestAdminSearchChunksAndStats(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	chunk := func(peer, text string, at time.Time) memory.Chunk {
		return memory.Chunk{
			ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: peer,
			SessionID: "s-" + peer, SeqStart: 1, SeqEnd: 2, Text: text, CreatedAt: at,
		}
	}
	id1 := insertTestChunk(t, db, chunk("p1", "我喜欢吃草莓蛋糕", at))
	id2 := insertTestChunk(t, db, chunk("p1", "周末去爬山和吃草莓", at.Add(time.Hour)))
	id3 := insertTestChunk(t, db, chunk("p2", "我喜欢吃草莓蛋糕", at.Add(2*time.Hour)))
	archived := chunk("p1", "归档的草莓记录", at.Add(3*time.Hour))
	archived.Status = memory.StatusArchived
	insertTestChunk(t, db, archived)
	// Give id2 a vector so embedded/pending counts can be asserted.
	if err := db.UpdateChunkVector(ctx, id2, []float32{0.6, 0.8}, "emb", 2); err != nil {
		t.Fatalf("UpdateChunkVector: %v", err)
	}

	// AND semantics + active only + newest first.
	hits, err := db.AdminSearchChunks(ctx, []string{"草莓", "爬山"}, AdminSearchFilter{}, 10)
	if err != nil {
		t.Fatalf("AdminSearchChunks: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != id2 {
		t.Fatalf("AND hits = %+v", hits)
	}
	// Peer/channel/scope filters.
	hits, err = db.AdminSearchChunks(ctx, []string{"草莓"}, AdminSearchFilter{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "p1",
	}, 10)
	if err != nil {
		t.Fatalf("AdminSearchChunks filtered: %v", err)
	}
	if len(hits) != 2 || hits[0].ID != id2 || hits[1].ID != id1 {
		t.Fatalf("filtered hits = %+v", hits)
	}
	// LIKE wildcards are treated literally.
	hits, err = db.AdminSearchChunks(ctx, []string{"%"}, AdminSearchFilter{}, 10)
	if err != nil {
		t.Fatalf("AdminSearchChunks wildcard: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("wildcard query matched %d chunks", len(hits))
	}
	hits, err = db.AdminSearchChunks(ctx, []string{"草莓"}, AdminSearchFilter{PeerID: "p2"}, 10)
	if err != nil || len(hits) != 1 || hits[0].ID != id3 {
		t.Fatalf("p2 hits = %+v, %v", hits, err)
	}

	// Stats with embedder configured.
	st, err := db.MemoryStats(ctx, "emb", 2)
	if err != nil {
		t.Fatalf("MemoryStats: %v", err)
	}
	if st.Total != 4 || st.Active != 3 || st.Archived != 1 || st.Embedded != 1 || st.PendingVectors != 2 {
		t.Errorf("stats = %+v", st)
	}
	if !st.LatestCreatedAt.Equal(at.Add(3 * time.Hour)) {
		t.Errorf("latest = %v", st.LatestCreatedAt)
	}
	if len(st.Peers) != 2 || st.Peers[0].PeerID != "p1" || st.Peers[0].Chunks != 3 || st.Peers[0].Active != 2 || st.Peers[0].Embedded != 1 {
		t.Fatalf("peer stats = %+v", st.Peers)
	}
	if st.Peers[1].PeerID != "p2" || st.Peers[1].Chunks != 1 {
		t.Errorf("peer stats p2 = %+v", st.Peers[1])
	}

	// Without an embedding model, unembedded chunks are not "pending".
	stNone, err := db.MemoryStats(ctx, "", 0)
	if err != nil {
		t.Fatalf("MemoryStats none: %v", err)
	}
	if stNone.PendingVectors != 0 {
		t.Errorf("pending without embedder = %d, want 0", stNone.PendingVectors)
	}

	// Archive p1 chunks; only p1 active rows change.
	n, err := db.ArchiveChunksByPeer(ctx, "qq-main", channel.ScopeC2C, "p1")
	if err != nil || n != 3 {
		t.Fatalf("ArchiveChunksByPeer = %d, %v", n, err)
	}
	active, err := db.AdminSearchChunks(ctx, []string{"草莓"}, AdminSearchFilter{}, 10)
	if err != nil || len(active) != 1 || active[0].ID != id3 {
		t.Fatalf("active after archive = %+v, %v", active, err)
	}

	// Hard delete p2; FTS rows follow via triggers.
	n, err = db.DeleteChunksByPeer(ctx, "", "", "p2")
	if err != nil || n != 1 {
		t.Fatalf("DeleteChunksByPeer = %d, %v", n, err)
	}
	st, err = db.MemoryStats(ctx, "emb", 2)
	if err != nil {
		t.Fatalf("MemoryStats after delete: %v", err)
	}
	if st.Total != 3 || st.Active != 0 || st.Archived != 3 {
		t.Errorf("stats after archive/delete = %+v", st)
	}
	if len(st.Peers) != 1 || st.Peers[0].PeerID != "p1" {
		t.Errorf("peers after delete = %+v", st.Peers)
	}
	if _, err := db.ArchiveChunksByPeer(ctx, "", "", "  "); err == nil {
		t.Error("archive empty peer should fail")
	}
	if _, err := db.DeleteChunksByPeer(ctx, "", "", ""); err == nil {
		t.Error("delete empty peer should fail")
	}
}
