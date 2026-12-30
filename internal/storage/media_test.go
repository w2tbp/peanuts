package storage

import (
	"context"
	"testing"
	"time"

	"peanuts/internal/media"
)

func TestMediaLedgerRoundTrip(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	created := time.Unix(1_800_000_000, 0).UTC()
	expires := created.Add(24 * time.Hour)

	if _, ok, err := db.FindMedia(ctx, "qq-main", "hash1"); err != nil || ok {
		t.Fatalf("missing FindMedia ok=%v err=%v", ok, err)
	}

	first := media.Entry{
		ChannelID: "qq-main", URLHash: "hash1", Path: "/data/media/a.png",
		Size: 123, MIME: "image/png", CreatedAt: created, ExpiresAt: expires,
	}
	if err := db.PutMedia(ctx, first); err != nil {
		t.Fatalf("PutMedia: %v", err)
	}
	got, ok, err := db.FindMedia(ctx, "qq-main", "hash1")
	if err != nil || !ok {
		t.Fatalf("FindMedia ok=%v err=%v", ok, err)
	}
	if got.ID == 0 || got.Path != first.Path || got.Size != 123 || got.MIME != "image/png" ||
		!got.CreatedAt.Equal(created) || !got.ExpiresAt.Equal(expires) {
		t.Fatalf("entry = %+v", got)
	}
	firstID := got.ID

	// Upsert on (channel_id, url_hash) keeps one row and updates fields.
	second := media.Entry{
		ChannelID: "qq-main", URLHash: "hash1", Path: "/data/media/b.png",
		Size: 456, MIME: "image/jpeg", CreatedAt: created.Add(time.Minute), ExpiresAt: time.Time{},
	}
	if err := db.PutMedia(ctx, second); err != nil {
		t.Fatalf("PutMedia upsert: %v", err)
	}
	got, ok, err = db.FindMedia(ctx, "qq-main", "hash1")
	if err != nil || !ok || got.ID != firstID || got.Path != second.Path || got.Size != 456 || got.MIME != "image/jpeg" {
		t.Fatalf("upserted entry = %+v ok=%v err=%v", got, ok, err)
	}
	if !got.ExpiresAt.IsZero() {
		t.Fatalf("expires should be cleared, got %v", got.ExpiresAt)
	}
	var count int
	if err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_ledger`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("row count = %d err=%v", count, err)
	}

	// Same url_hash on a different channel is a separate row.
	if err := db.PutMedia(ctx, media.Entry{ChannelID: "qq-other", URLHash: "hash1", Path: "/other/b.png", CreatedAt: created}); err != nil {
		t.Fatalf("PutMedia other channel: %v", err)
	}
	if err := db.DeleteMedia(ctx, firstID); err != nil {
		t.Fatalf("DeleteMedia: %v", err)
	}
	if _, ok, _ := db.FindMedia(ctx, "qq-main", "hash1"); ok {
		t.Fatal("row should be deleted")
	}
	if _, ok, _ := db.FindMedia(ctx, "qq-other", "hash1"); !ok {
		t.Fatal("other channel row must survive")
	}
}

func TestMediaLedgerExpired(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	base := time.Unix(1_800_000_000, 0).UTC()
	entries := []media.Entry{
		{ChannelID: "c", URLHash: "past", Path: "/p1", CreatedAt: base, ExpiresAt: base.Add(time.Hour)},
		{ChannelID: "c", URLHash: "now", Path: "/p2", CreatedAt: base, ExpiresAt: base.Add(2 * time.Hour)},
		{ChannelID: "c", URLHash: "future", Path: "/p3", CreatedAt: base, ExpiresAt: base.Add(3 * time.Hour)},
		{ChannelID: "c", URLHash: "never", Path: "/p4", CreatedAt: base},
	}
	for _, e := range entries {
		if err := db.PutMedia(ctx, e); err != nil {
			t.Fatalf("PutMedia %s: %v", e.URLHash, err)
		}
	}
	// At base+2h both "past" and the boundary "now" are expired.
	got, err := db.ExpiredMedia(ctx, base.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("ExpiredMedia: %v", err)
	}
	if len(got) != 2 || got[0].URLHash != "past" || got[1].URLHash != "now" {
		t.Fatalf("expired = %+v", got)
	}
	if got[0].ExpiresAt.IsZero() || !got[0].ExpiresAt.Equal(base.Add(time.Hour)) {
		t.Fatalf("expires roundtrip = %v", got[0].ExpiresAt)
	}
	future, err := db.ExpiredMedia(ctx, base.Add(4*time.Hour))
	if err != nil || len(future) != 3 {
		t.Fatalf("later expired count=%d err=%v", len(future), err)
	}
	for _, e := range future {
		if e.URLHash == "never" {
			t.Fatalf("null expires_at must never expire: %+v", future)
		}
	}
}
