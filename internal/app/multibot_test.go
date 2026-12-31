package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/config"
	"peanuts/internal/server"
)

func requireAdminStatus(t *testing.T, err error, status int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected admin error with status %d", status)
	}
	ae := requireAdminError(t, err, status, "", "")
	_ = ae
}

func hasDynamicKey(keys []string, want string) bool {
	for _, k := range keys {
		if k == want {
			return true
		}
	}
	return false
}

func TestMultiBotChannelLifecycle(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := t.Context()

	view, err := a.CreateChannel(ctx, server.ChannelCreate{ID: "bot-two"})
	if err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}
	if view.ID != "bot-two" || !view.Enabled || view.Bound || !view.Deletable || view.State != "unbound" {
		t.Errorf("created view = %+v", view)
	}
	channels := a.Channels().Channels
	if len(channels) != 2 || channels[0].ID != "qq-main" || channels[1].ID != "bot-two" {
		t.Fatalf("channels = %+v", channels)
	}
	if channels[0].Deletable {
		t.Error("config.yaml channel must not be deletable")
	}
	if !hasDynamicKey(a.Config().Dynamic, "channels.bot-two.app_id") ||
		!hasDynamicKey(a.Rules().Dynamic, "channels.bot-two.rules.sticker_level") {
		t.Errorf("dynamic keys missing for new bot: %v", a.Config().Dynamic)
	}
	requireAdminStatus(t, func() error {
		_, err := a.CreateChannel(ctx, server.ChannelCreate{ID: "bot-two"})
		return err
	}(), http.StatusConflict)
	if _, err := a.CreateChannel(ctx, server.ChannelCreate{ID: "bad/id"}); err == nil {
		t.Error("expected invalid id rejection")
	}
	// Purely numeric IDs would collide with legacy channels.N.* aliases.
	if _, err := a.CreateChannel(ctx, server.ChannelCreate{ID: "0"}); err == nil {
		t.Error("expected purely numeric id rejection")
	} else if !strings.Contains(err.Error(), "不能为纯数字") {
		t.Errorf("numeric id error = %v", err)
	}
	if config.ValidChannelID("123") {
		t.Error("ValidChannelID(123) must be false")
	}

	// Settings written by ID only affect that bot.
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"channels.bot-two.owners": json.RawMessage(`["boss-2"]`),
	}}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	cfg := a.cfgMgr.Current().Config()
	if len(cfg.Channels) != 2 || len(cfg.Channels[1].Owners) != 1 || cfg.Channels[1].Owners[0] != "boss-2" {
		t.Errorf("bot-two owners = %v", cfg.Channels[1].Owners)
	}
	if len(cfg.Channels[0].Owners) != 1 || cfg.Channels[0].Owners[0] != "owner-1" {
		t.Errorf("qq-main owners changed: %v", cfg.Channels[0].Owners)
	}
	if got := a.cfgMgr.Current().Source("channels.bot-two.owners"); got != "db" {
		t.Errorf("source = %q", got)
	}

	// Per-bot session rows are keyed by channel ID.
	s1, err := a.db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("GetOrCreateSession 1: %v", err)
	}
	s2, err := a.db.GetOrCreateSession(ctx, "bot-two", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("GetOrCreateSession 2: %v", err)
	}
	if s1.ID == s2.ID || s2.ChannelID != "bot-two" {
		t.Errorf("sessions not isolated: %+v / %+v", s1, s2)
	}

	// A config.yaml channel cannot be deleted from the admin console.
	requireAdminStatus(t, a.DeleteChannel(ctx, "qq-main"), http.StatusConflict)
	if err := a.DeleteChannel(ctx, "bot-two"); err != nil {
		t.Fatalf("DeleteChannel: %v", err)
	}
	if len(a.Channels().Channels) != 1 || a.Channels().Channels[0].ID != "qq-main" {
		t.Errorf("channels after delete = %+v", a.Channels().Channels)
	}
	if hasDynamicKey(a.Config().Dynamic, "channels.bot-two.app_id") {
		t.Error("dynamic keys still expose deleted bot")
	}
	settings, err := a.db.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	for key := range settings {
		if strings.HasPrefix(key, "channels.bot-two.") || key == botCatalogKey("bot-two") {
			t.Errorf("stale setting after delete: %s", key)
		}
	}
	requireAdminStatus(t, a.DeleteChannel(ctx, "bot-two"), http.StatusNotFound)
}

func TestPerBotPersonaAndRules(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := t.Context()

	if _, err := a.CreateChannel(ctx, server.ChannelCreate{ID: "bot-two"}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}
	if _, err := a.WritePersonaFile(ctx, "bot-two", "direct.md", "# 专属人格 BOT-TWO"); err != nil {
		t.Fatalf("WritePersonaFile: %v", err)
	}
	global, err := a.ReadPersonaFile(ctx, "", "direct.md")
	if err != nil {
		t.Fatalf("ReadPersonaFile global: %v", err)
	}
	if strings.Contains(global.Content, "BOT-TWO") {
		t.Error("global persona was modified by a per-bot write")
	}
	bot, err := a.ReadPersonaFile(ctx, "bot-two", "direct.md")
	if err != nil || !strings.Contains(bot.Content, "BOT-TWO") {
		t.Fatalf("bot persona = %+v, %v", bot, err)
	}
	p1, err := a.personaRouter.For("qq-main").Load(ctx, channel.ScopeC2C)
	if err != nil {
		t.Fatalf("Load qq-main: %v", err)
	}
	p2, err := a.personaRouter.For("bot-two").Load(ctx, channel.ScopeC2C)
	if err != nil {
		t.Fatalf("Load bot-two: %v", err)
	}
	if !strings.Contains(p2.System, "BOT-TWO") || strings.Contains(p1.System, "BOT-TWO") {
		t.Errorf("persona loaders not isolated:\nqq-main=%q\nbot-two=%q", p1.System, p2.System)
	}
	if got := a.personaPathsFor("bot-two").direct; got != a.personaPathsForAdmin("bot-two").direct {
		t.Errorf("bot loader path = %q", got)
	}
	if _, err := a.PersonaView(ctx, "ghost"); err == nil {
		t.Error("expected unknown channel rejection for persona view")
	}

	// Per-bot rules overrides do not leak into other bots.
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"channels.bot-two.rules.sticker_level": json.RawMessage(`"quiet"`),
		"channels.bot-two.rules.wake.enabled":  json.RawMessage(`false`),
	}}); err != nil {
		t.Fatalf("UpdateSettings rules: %v", err)
	}
	if got := a.channelRules("bot-two").Wake.Enabled; got {
		t.Error("explicit false wake override was ignored")
	}
	if got := a.channelRules("qq-main").Wake.Enabled; !got {
		t.Error("global wake should remain enabled")
	}
	if got := a.wakeWordsFor("bot-two").Strong; len(got) != 0 {
		t.Errorf("bot-two wake words should be empty: %v", got)
	}
	rules := a.Rules()
	foundOverride := false
	for _, ch := range rules.Channels {
		if ch.ID == "bot-two" {
			foundOverride = ch.Rules["sticker_level"] == "quiet"
		}
	}
	if !foundOverride {
		t.Errorf("rules view override missing: %+v", rules.Channels)
	}
	if got := a.channelRules("bot-two").StickerLevel; got != "quiet" {
		t.Errorf("bot-two sticker level = %q", got)
	}
	if got := a.channelRules("qq-main").StickerLevel; got != "normal" {
		t.Errorf("qq-main sticker level = %q", got)
	}
	pv, err := a.PersonaView(ctx, "bot-two")
	if err != nil || pv.StickerLevel != "quiet" {
		t.Errorf("PersonaView bot-two = %+v, %v", pv, err)
	}
	pv, err = a.PersonaView(ctx, "qq-main")
	if err != nil || pv.StickerLevel != "normal" {
		t.Errorf("PersonaView qq-main = %+v, %v", pv, err)
	}
}

func TestPerBotRuleUpdateDoesNotRestartChannel(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	a := env.app
	ctx := t.Context()
	adapterBefore := env.adapter

	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"channels.qq-main.rules.sticker_level": json.RawMessage(`"quiet"`),
	}}); err != nil {
		t.Fatalf("UpdateSettings rules: %v", err)
	}
	if got := a.channelRules("qq-main").StickerLevel; got != "quiet" {
		t.Errorf("sticker level not applied immediately: %q", got)
	}
	if got := a.cfgMgr.Current().Source("channels.qq-main.rules.sticker_level"); got != "db" {
		t.Errorf("source = %q", got)
	}
	if env.adapter != adapterBefore {
		t.Error("rule-only update rebuilt the channel adapter (gateway reconnect)")
	}
	if ch := a.Channels().Channels[0]; !ch.Runtime || ch.State != "connected" {
		t.Errorf("channel health after rule update = %+v", ch)
	}
	// channelDynamicFields must include per-bot rules overrides so channel
	// views expose their sources/locked state.
	if got := a.Channels().Channels[0].Sources["rules.sticker_level"]; got != "db" {
		t.Errorf("channel-relative rule source = %q", got)
	}
	if got := a.Rules().Channels[0].Sources["rules.sticker_level"]; got != "db" {
		t.Errorf("rules view channel-relative rule source = %q", got)
	}

	// Non-rule channel settings must still restart the runtime.
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"channels.qq-main.text_chunk_limit": json.RawMessage(`3000`),
	}}); err != nil {
		t.Fatalf("UpdateSettings channel: %v", err)
	}
	if env.adapter == adapterBefore {
		t.Error("channel setting update should rebuild the adapter")
	}
}
