package storage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/session"
	"peanuts/internal/usage"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestOpenMigratesAndFTS(t *testing.T) {
	db := openTestDB(t)
	if !db.FTSEnabled() {
		t.Fatalf("expected FTS5 trigram migration to be available")
	}
	// Reopen must be idempotent.
	path := db.Path()
	db.Close()
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	if !db2.FTSEnabled() {
		t.Errorf("FTS should remain enabled after reopen")
	}
}

func TestFTSIndexesChunks(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if _, err := db.sql.ExecContext(ctx, `INSERT INTO mem_chunks(channel_id, scope, peer_id, session_id, seq_start, seq_end, text, created_at, updated_at) VALUES ('c','c2c','p','s',1,2,'今天天气很好我们去公园散步',0,0)`); err != nil {
		t.Fatalf("insert chunk: %v", err)
	}
	var n int
	if err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM mem_chunks_fts WHERE mem_chunks_fts MATCH '天气很'`).Scan(&n); err != nil {
		t.Fatalf("fts match: %v", err)
	}
	if n != 1 {
		t.Errorf("fts matched %d rows, want 1", n)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.PutSetting(ctx, "rules.sticker_level", json.RawMessage(`"active"`)); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}
	if err := db.PutSetting(ctx, "rules.sticker_level", json.RawMessage(`"quiet"`)); err != nil {
		t.Fatalf("PutSetting update: %v", err)
	}
	if err := db.PutSetting(ctx, "bad json", json.RawMessage(`{`)); err == nil {
		t.Errorf("expected invalid json error")
	}
	m, err := db.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if string(m["rules.sticker_level"]) != `"quiet"` {
		t.Errorf("settings = %v", m)
	}
	if err := db.DeleteSetting(ctx, "rules.sticker_level"); err != nil {
		t.Fatalf("DeleteSetting: %v", err)
	}
	m, _ = db.LoadSettings(ctx)
	if len(m) != 0 {
		t.Errorf("settings not deleted: %v", m)
	}
}

func TestSessionsAndMessages(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	s1, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeGroup, "G1")
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	if s1.ID == "" || s1.Epoch != 0 || s1.ChannelID != "qq-main" {
		t.Fatalf("unexpected session %+v", s1)
	}
	s2, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeGroup, "G1")
	if err != nil || s2.ID != s1.ID {
		t.Fatalf("GetOrCreate should be idempotent: %v %+v", err, s2)
	}
	s3, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "U1")
	if s3.ID == s1.ID {
		t.Errorf("different scope should create different session")
	}

	if _, err := db.AppendMessage(ctx, session.Message{ChannelID: "qq-main", SessionID: s1.ID, Epoch: 0, Role: "user", Content: "hi", MsgID: "m1"}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	// Duplicate msg_id in same channel must violate the partial unique index.
	if _, err := db.AppendMessage(ctx, session.Message{ChannelID: "qq-main", SessionID: s1.ID, Epoch: 0, Role: "user", Content: "dup", MsgID: "m1"}); err == nil {
		t.Errorf("expected unique msg_id violation")
	}
	// Same msg_id in another channel is allowed.
	if _, err := db.AppendMessage(ctx, session.Message{ChannelID: "qq-other", SessionID: s3.ID, Epoch: 0, Role: "user", Content: "hi", MsgID: "m1"}); err != nil {
		t.Errorf("msg_id should be unique per channel: %v", err)
	}
	for _, c := range []string{"hi 2", "hi 3"} {
		if _, err := db.AppendMessage(ctx, session.Message{ChannelID: "qq-main", SessionID: s1.ID, Epoch: 0, Role: "user", Content: c}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	msgs, err := db.RecentMessages(ctx, s1.ID, 0, 2)
	if err != nil {
		t.Fatalf("RecentMessages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Content != "hi 2" || msgs[1].Content != "hi 3" {
		t.Errorf("recent = %+v", msgs)
	}

	if err := db.UpdateSessionModel(ctx, s1.ID, "deepseek-chat"); err != nil {
		t.Fatalf("UpdateSessionModel: %v", err)
	}
	got, _ := db.GetSession(ctx, s1.ID)
	if got.Model != "deepseek-chat" {
		t.Errorf("model = %q", got.Model)
	}

	// Epoch bump: old messages are excluded from new epoch context but kept.
	sNew, err := db.ResetEpoch(ctx, s1.ID)
	if err != nil || sNew.Epoch != 1 {
		t.Fatalf("ResetEpoch: %v %+v", err, sNew)
	}
	if _, err := db.AppendMessage(ctx, session.Message{ChannelID: "qq-main", SessionID: s1.ID, Epoch: 1, Role: "user", Content: "fresh"}); err != nil {
		t.Fatalf("append new epoch: %v", err)
	}
	msgs, _ = db.RecentMessages(ctx, s1.ID, 1, 10)
	if len(msgs) != 1 || msgs[0].Content != "fresh" {
		t.Errorf("epoch 1 messages = %+v", msgs)
	}
	all, _ := db.ListMessages(ctx, s1.ID, 0)
	if len(all) != 4 || all[0].Content != "hi" {
		t.Errorf("all messages = %d, first=%q", len(all), all[0].Content)
	}

	list, _ := db.ListSessions(ctx)
	if len(list) != 2 {
		t.Errorf("ListSessions = %d, want 2", len(list))
	}

	if err := db.DeleteSession(ctx, s1.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := db.GetSession(ctx, s1.ID); err != session.ErrNotFound {
		t.Errorf("want ErrNotFound, got %v", err)
	}
	if all, _ := db.ListMessages(ctx, s1.ID, 0); len(all) != 0 {
		t.Errorf("messages should be deleted with session")
	}
}

func TestUsageAndMeta(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.RecordUsage(ctx, usage.Record{
		SessionID: "s", ChannelID: "c", Provider: "deepseek", Model: "m",
		InputTokens: 10, OutputTokens: 20, CachedTokens: 3, DurationMS: 123, IsError: false,
		CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("RecordUsage: %v", err)
	}
	var n int
	if err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_logs WHERE input_tokens=10 AND output_tokens=20`).Scan(&n); err != nil || n != 1 {
		t.Errorf("usage row missing: n=%d err=%v", n, err)
	}
	if err := db.RecordUsage(ctx, usage.Record{
		SessionID: "s", ChannelID: "c", Provider: "deepseek", Model: "m",
		InputTokens: 5, OutputTokens: 7, CachedTokens: 1, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("RecordUsage second: %v", err)
	}
	if err := db.RecordUsage(ctx, usage.Record{
		SessionID: "other", ChannelID: "c", Provider: "deepseek", Model: "m",
		InputTokens: 100, OutputTokens: 100, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("RecordUsage other: %v", err)
	}
	totals, err := db.SessionTotals(ctx, "s")
	if err != nil {
		t.Fatalf("SessionTotals: %v", err)
	}
	if totals.InputTokens != 15 || totals.OutputTokens != 27 || totals.CachedTokens != 4 || totals.Turns != 2 {
		t.Errorf("totals = %+v", totals)
	}
	empty, err := db.SessionTotals(ctx, "missing")
	if err != nil || empty.Turns != 0 || empty.InputTokens != 0 {
		t.Errorf("empty totals = %+v, %v", empty, err)
	}
	if err := db.SetMeta(ctx, "k", "v"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if v, err := db.GetMeta(ctx, "k"); err != nil || v != "v" {
		t.Errorf("GetMeta = %q, %v", v, err)
	}
}

func TestCompactToNewEpoch(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	sess, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	ids := make([]int64, 0, 4)
	for _, c := range []string{"m1", "m2", "m3", "m4"} {
		id, err := db.AppendMessage(ctx, session.Message{ChannelID: "qq-main", SessionID: sess.ID, Epoch: 0, Role: "user", Content: c})
		if err != nil {
			t.Fatalf("append %s: %v", c, err)
		}
		ids = append(ids, id)
	}
	if _, err := db.CompactToNewEpoch(ctx, "qq-main", sess.ID, 0, nil, "summary"); err == nil {
		t.Fatal("empty compactedIDs must error")
	}
	if _, err := db.CompactToNewEpoch(ctx, "qq-main", sess.ID, 0, ids[:2], "   "); err == nil {
		t.Fatal("empty summary must error")
	}
	if _, err := db.CompactToNewEpoch(ctx, "qq-main", "missing", 0, ids[:2], "summary"); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("missing session err = %v, want ErrNotFound", err)
	}
	updated, err := db.CompactToNewEpoch(ctx, "qq-main", sess.ID, 0, ids[:2], "  第一段摘要  ")
	if err != nil {
		t.Fatalf("CompactToNewEpoch: %v", err)
	}
	if updated.Epoch != 1 {
		t.Fatalf("updated epoch = %d, want 1", updated.Epoch)
	}
	oldActive, err := db.EpochMessages(ctx, sess.ID, 0)
	if err != nil || len(oldActive) != 0 {
		t.Fatalf("old epoch active = %+v, %v", oldActive, err)
	}
	active, err := db.EpochMessages(ctx, sess.ID, 1)
	if err != nil {
		t.Fatalf("EpochMessages: %v", err)
	}
	if len(active) != 3 || active[0].Content != "m3" || active[1].Content != "m4" || active[2].Role != "summary" || active[2].Content != "第一段摘要" {
		t.Fatalf("active after compact = %+v", active)
	}
	for _, m := range active {
		if m.Epoch != 1 {
			t.Fatalf("active message epoch = %d, want 1: %+v", m.Epoch, m)
		}
	}
	recent, err := db.RecentMessages(ctx, sess.ID, 1, 10)
	if err != nil {
		t.Fatalf("RecentMessages: %v", err)
	}
	if len(recent) != 3 || recent[0].Content != "m3" || recent[2].Role != "summary" {
		t.Fatalf("recent after compact = %+v", recent)
	}
	// Compacting against a stale epoch must roll back the whole txn.
	if _, err := db.CompactToNewEpoch(ctx, "qq-main", sess.ID, 0, []int64{ids[0], ids[2]}, "第二段摘要"); err == nil {
		t.Fatal("stale epoch compact must fail")
	}
	active, _ = db.EpochMessages(ctx, sess.ID, 1)
	if len(active) != 3 || active[2].Content != "第一段摘要" {
		t.Fatalf("failed compact must not mutate state: %+v", active)
	}
	// Compacting an already compacted row must also roll back the whole txn.
	if _, err := db.CompactToNewEpoch(ctx, "qq-main", sess.ID, 1, []int64{ids[0], active[0].ID}, "第二段摘要"); err == nil {
		t.Fatal("compacting stale id must fail")
	}
	next, err := db.CompactToNewEpoch(ctx, "qq-main", sess.ID, 1, []int64{active[0].ID, active[2].ID}, "第二段摘要")
	if err != nil || next.Epoch != 2 {
		t.Fatalf("second CompactToNewEpoch = %+v, %v", next, err)
	}
	oldActive, _ = db.EpochMessages(ctx, sess.ID, 1)
	if len(oldActive) != 0 {
		t.Fatalf("epoch 1 active after second compact = %+v", oldActive)
	}
	active2, _ := db.EpochMessages(ctx, sess.ID, 2)
	if len(active2) != 2 || active2[0].Content != "m4" || active2[1].Role != "summary" || active2[1].Content != "第二段摘要" {
		t.Fatalf("active after second compact = %+v", active2)
	}
	all, _ := db.ListMessages(ctx, sess.ID, 0)
	if len(all) != 6 {
		t.Fatalf("ListMessages len = %d, want 6", len(all))
	}
	compacted := 0
	for _, m := range all {
		if m.Compacted {
			compacted++
		}
	}
	if compacted != 4 {
		t.Fatalf("compacted rows = %d, want 4", compacted)
	}
}
