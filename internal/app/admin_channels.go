package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"peanuts/internal/config"
	"peanuts/internal/server"
)

// botCatalogKey is the settings key holding the definition of a channel
// created from the admin console. Its fields can be overridden by
// channels.<id>.* dynamic keys.
func botCatalogKey(id string) string { return "bots." + id }

// CreateChannel implements server.ChannelAdmin: it appends a new qqofficial
// bot to the effective channel list via the SQLite settings catalog.
func (a *App) CreateChannel(ctx context.Context, req server.ChannelCreate) (server.ChannelView, error) {
	id := strings.TrimSpace(req.ID)
	if !config.ValidChannelID(id) {
		return server.ChannelView{}, server.NewBadRequest("机器人 ID 只能包含字母、数字、- 或 _，且不能为纯数字")
	}
	key := botCatalogKey(id)
	entry, err := json.Marshal(map[string]any{
		"id":      id,
		"kind":    "qqofficial",
		"enabled": true,
	})
	if err != nil {
		return server.ChannelView{}, err
	}
	a.bindOp.Lock()
	defer a.bindOp.Unlock()
	// Re-check under the same lock that serializes settings writes, so two
	// concurrent create requests cannot both pass the duplicate ID check.
	for _, ch := range a.cfgMgr.Current().Config().Channels {
		if ch.ID == id {
			return server.ChannelView{}, server.NewConflict("机器人 ID 已存在: " + id)
		}
	}
	set := map[string]json.RawMessage{key: entry}
	if err := a.cfgMgr.CheckDynamic(set, nil); err != nil {
		return server.ChannelView{}, server.NewBadRequest(err.Error())
	}
	if err := a.db.UpdateSettings(ctx, set, nil); err != nil {
		return server.ChannelView{}, err
	}
	if err := a.cfgMgr.ApplyDynamic(set, nil); err != nil {
		return server.ChannelView{}, err
	}
	if err := a.ensureBotDirs(id); err != nil {
		a.log.Warn("create bot data dirs failed", "channel", id, "err", err)
	}
	a.log.Info("channel created", "channel", id)
	for _, view := range a.Channels().Channels {
		if view.ID == id {
			return view, nil
		}
	}
	return server.ChannelView{}, fmt.Errorf("channel %s missing after create", id)
}

// DeleteChannel implements server.ChannelAdmin: it removes an admin-created
// bot and all of its dynamic settings. Its persona files and memory rows are
// retained so re-adding the same ID restores its data.
func (a *App) DeleteChannel(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return server.NewBadRequest("channel id is required")
	}
	cfg := a.cfgMgr.Current().Config()
	found := false
	for _, ch := range cfg.Channels {
		if ch.ID == id {
			found = true
			break
		}
	}
	if !found {
		return server.NewNotFound("channel not found: " + id)
	}
	if a.cfgMgr.Current().Source(botCatalogKey(id)) != "db" {
		return server.NewConflict("该机器人由 config.yaml 定义，无法在管理台删除")
	}

	a.bindMu.Lock()
	if sess := a.bindSess[id]; sess != nil {
		if sess.cancel != nil {
			sess.cancel()
		}
		delete(a.bindSess, id)
	}
	a.bindMu.Unlock()

	a.bindOp.Lock()
	defer a.bindOp.Unlock()
	a.deactivateChannel(id)

	settings, err := a.db.LoadSettings(ctx)
	if err != nil {
		return err
	}
	var unset []string
	prefix := "channels." + id + "."
	for key := range settings {
		if strings.HasPrefix(key, prefix) || key == botCatalogKey(id) {
			unset = append(unset, key)
		}
	}
	if len(unset) == 0 {
		return nil
	}
	if err := a.cfgMgr.CheckDynamic(nil, unset); err != nil {
		return server.NewBadRequest(err.Error())
	}
	if err := a.db.UpdateSettings(ctx, nil, unset); err != nil {
		return err
	}
	if err := a.cfgMgr.ApplyDynamic(nil, unset); err != nil {
		return err
	}
	a.log.Info("channel deleted", "channel", id)
	return nil
}
