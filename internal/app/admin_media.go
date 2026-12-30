package app

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"peanuts/internal/media"
	"peanuts/internal/server"
	"peanuts/internal/sticker"
)

var (
	_ server.StickerAdmin = (*App)(nil)
	_ server.MediaAdmin   = (*App)(nil)
)

func cloneStrings(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func stickerItemView(it sticker.Item) server.StickerItemView {
	v := server.StickerItemView{
		Index:        it.Index,
		Category:     it.Category,
		Name:         it.Name,
		File:         it.File,
		Tags:         cloneStrings(it.Tags),
		ExplicitTags: cloneStrings(it.ExplicitTags),
		Size:         it.Size,
	}
	if !it.UpdatedAt.IsZero() {
		t := it.UpdatedAt
		v.UpdatedAt = &t
	}
	return v
}

func mapStickerErr(err error) error {
	switch {
	case errors.Is(err, sticker.ErrInvalidInput),
		errors.Is(err, sticker.ErrUnsupported),
		errors.Is(err, sticker.ErrTooLarge),
		errors.Is(err, sticker.ErrEmpty):
		return server.NewBadRequest(err.Error())
	case errors.Is(err, sticker.ErrNotFound):
		return server.NewNotFound(err.Error())
	default:
		return err
	}
}

// Stickers implements server.StickerAdmin.
func (a *App) Stickers(ctx context.Context) (server.StickerView, error) {
	snap := a.cfgMgr.Current()
	cfg := snap.Config()
	src := snap.Source("rules.sticker_level")
	locked := ""
	if src == "file" || src == "env" {
		locked = src
	}
	view := server.StickerView{
		Level:       cfg.Rules.StickerLevel,
		LevelSource: src,
		LevelLocked: locked,
		Levels:      []string{"off", "quiet", "normal", "active"},
		Categories:  []server.StickerCategoryView{},
		Stickers:    []server.StickerItemView{},
	}
	if a.stickers == nil {
		return view, nil
	}
	items := a.stickers.List()
	view.Total = len(items)
	catIndex := make(map[string]int)
	for _, it := range items {
		if idx, ok := catIndex[it.Category]; ok {
			view.Categories[idx].Count++
		} else {
			catIndex[it.Category] = len(view.Categories)
			view.Categories = append(view.Categories, server.StickerCategoryView{Name: it.Category, Count: 1})
		}
		view.Stickers = append(view.Stickers, stickerItemView(it))
	}
	return view, nil
}

// UploadSticker implements server.StickerAdmin.
func (a *App) UploadSticker(ctx context.Context, in server.StickerUpload) (server.StickerItemView, error) {
	if a.stickers == nil {
		return server.StickerItemView{}, server.NewNotFound("sticker library unavailable")
	}
	it, err := a.stickers.Add(in.Category, in.Filename, in.Data, in.Tags)
	if err != nil {
		return server.StickerItemView{}, mapStickerErr(err)
	}
	a.log.Info("sticker uploaded", "category", it.Category, "file", it.File, "size", it.Size)
	return stickerItemView(it), nil
}

// UpdateStickerTags implements server.StickerAdmin.
func (a *App) UpdateStickerTags(ctx context.Context, category, file string, tags []string) (server.StickerItemView, error) {
	if a.stickers == nil {
		return server.StickerItemView{}, server.NewNotFound("sticker library unavailable")
	}
	it, err := a.stickers.SetTags(category, file, tags)
	if err != nil {
		return server.StickerItemView{}, mapStickerErr(err)
	}
	a.log.Info("sticker tags updated", "category", it.Category, "file", it.File, "tags", len(it.ExplicitTags))
	return stickerItemView(it), nil
}

// DeleteSticker implements server.StickerAdmin.
func (a *App) DeleteSticker(ctx context.Context, category, file string) error {
	if a.stickers == nil {
		return server.NewNotFound("sticker library unavailable")
	}
	if err := a.stickers.Delete(category, file); err != nil {
		return mapStickerErr(err)
	}
	a.log.Info("sticker deleted", "category", category, "file", file)
	return nil
}

// ReadSticker implements server.StickerAdmin.
func (a *App) ReadSticker(ctx context.Context, category, file string) ([]byte, string, error) {
	if a.stickers == nil {
		return nil, "", server.NewNotFound("sticker library unavailable")
	}
	data, mime, err := a.stickers.Read(category, file)
	if err != nil {
		return nil, "", mapStickerErr(err)
	}
	return data, mime, nil
}

// MediaView implements server.MediaAdmin.
func (a *App) MediaView(ctx context.Context) (server.MediaView, error) {
	cfg := a.cfgMgr.Current().Config()
	now := time.Now()
	usage, err := a.db.MediaUsage(ctx, now)
	if err != nil {
		return server.MediaView{}, err
	}
	entries, err := a.db.ListMedia(ctx, 500)
	if err != nil {
		return server.MediaView{}, err
	}
	view := server.MediaView{
		Enabled:    cfg.Media.Enabled,
		MaxMB:      cfg.Media.MaxMB,
		TTLHours:   cfg.Media.TTLHours,
		DailyLimit: cfg.Media.DailyLimit,
		Usage: server.MediaUsageView{
			TotalFiles:   usage.TotalFiles,
			TotalBytes:   usage.TotalBytes,
			ExpiredFiles: usage.ExpiredFiles,
			ExpiredBytes: usage.ExpiredBytes,
		},
		Channels: make([]server.MediaChannelUsageView, 0, len(usage.Channels)),
		Entries:  make([]server.MediaEntryView, 0, len(entries)),
	}
	for _, ch := range usage.Channels {
		view.Channels = append(view.Channels, server.MediaChannelUsageView{
			ChannelID: ch.ChannelID,
			Files:     ch.Files,
			Bytes:     ch.Bytes,
		})
	}
	for _, e := range entries {
		ev := server.MediaEntryView{
			ID:        e.ID,
			ChannelID: e.ChannelID,
			Size:      e.Size,
			MIME:      e.MIME,
			CreatedAt: e.CreatedAt,
		}
		if e.Path != "" {
			ev.File = filepath.Base(e.Path)
		}
		if !e.ExpiresAt.IsZero() {
			t := e.ExpiresAt
			ev.ExpiresAt = &t
			ev.Expired = !now.Before(e.ExpiresAt)
		}
		view.Entries = append(view.Entries, ev)
	}
	return view, nil
}

// RemoveMedia implements server.MediaAdmin.
func (a *App) RemoveMedia(ctx context.Context, id int64) (bool, error) {
	if a.mediaMgr == nil {
		return false, nil
	}
	res, found, err := a.mediaMgr.Remove(ctx, id)
	if err != nil {
		if errors.Is(err, media.ErrUnsafePath) {
			return false, server.NewBadRequest("媒体路径不在缓存目录内，拒绝删除")
		}
		return false, err
	}
	if !found {
		return false, nil
	}
	a.log.Info("media entry removed", "id", id, "channel", res.Entry.ChannelID, "file_removed", res.FileRemoved)
	return true, nil
}

// CleanupMedia implements server.MediaAdmin.
func (a *App) CleanupMedia(ctx context.Context) (server.MediaCleanupView, error) {
	if a.mediaMgr == nil {
		return server.MediaCleanupView{}, nil
	}
	res, err := a.mediaMgr.CleanupDetails(ctx)
	if err != nil {
		return server.MediaCleanupView{}, err
	}
	if res.Removed > 0 {
		a.log.Info("media cleanup done", "removed", res.Removed, "freed_bytes", res.FreedBytes)
	}
	return server.MediaCleanupView{Removed: res.Removed, FreedBytes: res.FreedBytes}, nil
}
