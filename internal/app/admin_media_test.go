package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"peanuts/internal/media"
	"peanuts/internal/server"
)

var testPNG = append([]byte("\x89PNG\r\n\x1a\n"), []byte("sticker-payload")...)

func TestAdminStickersUploadTagsDelete(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := context.Background()

	view, err := a.Stickers(ctx)
	if err != nil {
		t.Fatalf("Stickers: %v", err)
	}
	if view.Level != "normal" || view.LevelSource != "default" || view.LevelLocked != "" || view.Total != 0 || len(view.Levels) != 4 {
		t.Fatalf("initial view = %+v", view)
	}

	item, err := a.UploadSticker(ctx, server.StickerUpload{
		Category: "开心", Filename: "大笑.png", Tags: []string{"笑死, 开心"}, Data: testPNG,
	})
	if err != nil {
		t.Fatalf("UploadSticker: %v", err)
	}
	if item.Index != 1 || item.Category != "开心" || item.File != "大笑.png" || item.Size != int64(len(testPNG)) {
		t.Fatalf("uploaded item = %+v", item)
	}
	if len(item.ExplicitTags) != 2 || item.ExplicitTags[0] != "笑死" || item.ExplicitTags[1] != "开心" {
		t.Fatalf("explicit tags = %v", item.ExplicitTags)
	}
	onDisk := filepath.Join(env.dir, "stickers", "开心", "大笑.png")
	if got, err := os.ReadFile(onDisk); err != nil || !bytes.Equal(got, testPNG) {
		t.Fatalf("uploaded file on disk err=%v", err)
	}

	view, err = a.Stickers(ctx)
	if err != nil {
		t.Fatalf("Stickers after upload: %v", err)
	}
	if view.Total != 1 || len(view.Categories) != 1 || view.Categories[0].Name != "开心" || view.Categories[0].Count != 1 {
		t.Fatalf("view after upload = %+v", view)
	}
	if view.Stickers[0].UpdatedAt == nil {
		t.Errorf("updated_at missing: %+v", view.Stickers[0])
	}

	// rules.sticker_level is hot-updatable and reflected with its source.
	b, _ := json.Marshal("active")
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{"rules.sticker_level": b}}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	view, _ = a.Stickers(ctx)
	if view.Level != "active" || view.LevelSource != "db" || view.LevelLocked != "" {
		t.Fatalf("level after update = %q source=%q locked=%q", view.Level, view.LevelSource, view.LevelLocked)
	}

	updated, err := a.UpdateStickerTags(ctx, "开心", "大笑.png", []string{"爆笑", "开心"})
	if err != nil {
		t.Fatalf("UpdateStickerTags: %v", err)
	}
	if len(updated.ExplicitTags) != 2 || updated.ExplicitTags[0] != "爆笑" {
		t.Fatalf("updated tags = %v", updated.ExplicitTags)
	}
	if data, mime, err := a.ReadSticker(ctx, "开心", "大笑.png"); err != nil || mime != "image/png" || !bytes.Equal(data, testPNG) {
		t.Fatalf("ReadSticker mime=%q err=%v", mime, err)
	}

	for _, tc := range []struct {
		name string
		in   server.StickerUpload
	}{
		{"bad category", server.StickerUpload{Category: "../evil", Filename: "a.png", Data: testPNG}},
		{"bad magic", server.StickerUpload{Category: "开心", Filename: "a.png", Data: []byte("not image")}},
		{"bad ext", server.StickerUpload{Category: "开心", Filename: "a.exe", Data: testPNG}},
		{"empty data", server.StickerUpload{Category: "开心", Filename: "a.png"}},
	} {
		_, err := a.UploadSticker(ctx, tc.in)
		requireAdminError(t, err, http.StatusBadRequest, "", "")
	}

	if err := a.DeleteSticker(ctx, "开心", "大笑.png"); err != nil {
		t.Fatalf("DeleteSticker: %v", err)
	}
	if _, err := os.Stat(onDisk); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file still exists: %v", err)
	}
	_, _, err = a.ReadSticker(ctx, "开心", "大笑.png")
	requireAdminError(t, err, http.StatusNotFound, "", "")
	err = a.DeleteSticker(ctx, "开心", "大笑.png")
	requireAdminError(t, err, http.StatusNotFound, "", "")
}

func TestAdminMediaViewRemoveCleanup(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := context.Background()
	now := time.Now()
	root := filepath.Join(env.dir, "media")

	write := func(rel string, data []byte) string {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		return p
	}
	expiredPath := write(filepath.Join("qq-main", "20261229", "old.png"), []byte("old"))
	freshPath := write(filepath.Join("qq-main", "20261230", "new.png"), []byte("fresh-data"))
	if err := a.db.PutMedia(ctx, media.Entry{
		ChannelID: "qq-main", URLHash: "old", Path: expiredPath, Size: 3, MIME: "image/png",
		CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("put old: %v", err)
	}
	if err := a.db.PutMedia(ctx, media.Entry{
		ChannelID: "qq-main", URLHash: "new", Path: freshPath, Size: 10, MIME: "image/png",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("put new: %v", err)
	}

	view, err := a.MediaView(ctx)
	if err != nil {
		t.Fatalf("MediaView: %v", err)
	}
	if !view.Enabled || view.MaxMB != 200 || view.TTLHours != 24 || view.DailyLimit != 200 {
		t.Fatalf("policy = %+v", view)
	}
	if view.Usage.TotalFiles != 2 || view.Usage.TotalBytes != 13 || view.Usage.ExpiredFiles != 1 || view.Usage.ExpiredBytes != 3 {
		t.Fatalf("usage = %+v", view.Usage)
	}
	if len(view.Channels) != 1 || view.Channels[0].ChannelID != "qq-main" || view.Channels[0].Files != 2 || view.Channels[0].Bytes != 13 {
		t.Fatalf("channels = %+v", view.Channels)
	}
	if len(view.Entries) != 2 {
		t.Fatalf("entries = %+v", view.Entries)
	}
	for _, e := range view.Entries {
		if e.File != "old.png" && e.File != "new.png" {
			t.Errorf("entry file should be a base name, got %q", e.File)
		}
		if e.Expired != (e.File == "old.png") {
			t.Errorf("entry expired = %+v", e)
		}
	}
	freshID := view.Entries[0].ID
	if view.Entries[0].File == "old.png" {
		freshID = view.Entries[1].ID
	}

	clean, err := a.CleanupMedia(ctx)
	if err != nil || clean.Removed != 1 || clean.FreedBytes != 3 {
		t.Fatalf("CleanupMedia = %+v, %v", clean, err)
	}
	if _, err := os.Stat(expiredPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired file still present: %v", err)
	}

	removed, err := a.RemoveMedia(ctx, freshID)
	if err != nil || !removed {
		t.Fatalf("RemoveMedia = %v, %v", removed, err)
	}
	if _, err := os.Stat(freshPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fresh file still present: %v", err)
	}
	if removed, err = a.RemoveMedia(ctx, freshID); err != nil || removed {
		t.Fatalf("RemoveMedia again = %v, %v", removed, err)
	}

	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := a.db.PutMedia(ctx, media.Entry{ChannelID: "qq-main", URLHash: "evil", Path: outside, Size: 4, CreatedAt: now}); err != nil {
		t.Fatalf("put evil: %v", err)
	}
	view, err = a.MediaView(ctx)
	if err != nil || len(view.Entries) != 1 {
		t.Fatalf("view before evil remove = %+v, %v", view, err)
	}
	removed, err = a.RemoveMedia(ctx, view.Entries[0].ID)
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	if removed {
		t.Fatal("unsafe media entry must not be reported removed")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file touched: %v", err)
	}
}
