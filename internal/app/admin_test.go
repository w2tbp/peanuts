package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/memory"
	"peanuts/internal/server"
	"peanuts/internal/session"
)

func requireAdminError(t *testing.T, err error, status int, lockedBy, key string) *server.AdminError {
	t.Helper()
	var ae *server.AdminError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want AdminError", err)
	}
	if ae.Status != status {
		t.Errorf("status = %d, want %d (%v)", ae.Status, status, err)
	}
	if ae.LockedBy != lockedBy || ae.Key != key {
		t.Errorf("locked_by/key = %q/%q, want %q/%q", ae.LockedBy, ae.Key, lockedBy, key)
	}
	return ae
}

func TestAdminConfigMaskingSourcesRulesAndTools(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app

	view := a.Config()
	llm := view.Config["llm"].(map[string]any)
	prov := llm["providers"].(map[string]any)["fake"].(map[string]any)
	if prov["api_key"] != server.MaskedSecret {
		t.Errorf("api_key not masked: %v", prov["api_key"])
	}
	ch := view.Config["channels"].([]any)[0].(map[string]any)
	if ch["app_secret"] != server.MaskedSecret {
		t.Errorf("app_secret not masked: %v", ch["app_secret"])
	}
	if ch["app_id"] != "1001" {
		t.Errorf("app_id should stay visible: %v", ch["app_id"])
	}
	if view.Sources["channels.0.app_id"] != "file" {
		t.Errorf("app_id source = %q", view.Sources["channels.0.app_id"])
	}
	if view.Locked["channels.0.app_id"] != "file" || view.Locked["llm.providers.fake.api_key"] != "file" {
		t.Errorf("locked = %v", view.Locked)
	}
	if _, ok := view.Sources["rules.sticker_level"]; ok {
		t.Errorf("default key should have no explicit source: %v", view.Sources)
	}
	var hasSticker, hasEnabled bool
	for _, k := range view.Dynamic {
		switch k {
		case "rules.sticker_level":
			hasSticker = true
		case "channels.qq-main.enabled":
			hasEnabled = true
		}
	}
	if !hasSticker || !hasEnabled {
		t.Errorf("dynamic keys missing expected entries: %v", view.Dynamic)
	}

	rv := a.Rules()
	if len(rv.Channels) != 1 {
		t.Fatalf("rules channels = %+v", rv.Channels)
	}
	rc := rv.Channels[0]
	if rc.ID != "qq-main" || !rc.Enabled || len(rc.Owners) != 1 || rc.Owners[0] != "owner-1" {
		t.Errorf("rules channel = %+v", rc)
	}
	if rc.Locked["app_id"] != "file" || rc.Sources["enabled"] != "file" {
		t.Errorf("channel sources/locked = %v / %v", rc.Sources, rc.Locked)
	}
	if rv.Rules["sticker_level"] != "normal" {
		t.Errorf("rules = %v", rv.Rules)
	}

	tools := a.Tools()
	if len(tools) == 0 {
		t.Fatal("expected registered tools")
	}
	var sawRecall bool
	for i, tl := range tools {
		if i > 0 && tools[i-1].Name > tl.Name {
			t.Errorf("tools not sorted: %q before %q", tools[i-1].Name, tl.Name)
		}
		if tl.Name == "recall" {
			sawRecall = true
			if tl.MinTier == "" || len(tl.Scopes) == 0 {
				t.Errorf("recall tool view = %+v", tl)
			}
		}
	}
	if !sawRecall {
		t.Error("recall tool missing")
	}
}

func TestAdminUpdateSettingsHotReloadAndValidation(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return strings.Replace(baseConfigYAML(u), "    enabled: true\n", "", 1)
	})
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	a := env.app
	ctx := t.Context()

	view, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"rules.sticker_level": json.RawMessage(`"active"`),
		"memory.enabled":      json.RawMessage(`false`),
	}})
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if view.Config["rules"].(map[string]any)["sticker_level"] != "active" {
		t.Errorf("view not updated: %v", view.Config["rules"])
	}
	if view.Sources["rules.sticker_level"] != "db" || view.Sources["memory.enabled"] != "db" {
		t.Errorf("sources = %q / %q", view.Sources["rules.sticker_level"], view.Sources["memory.enabled"])
	}
	settings, err := a.db.LoadSettings(ctx)
	if err != nil || string(settings["rules.sticker_level"]) != `"active"` {
		t.Fatalf("persisted settings = %v, %v", settings, err)
	}
	if a.cfgMgr.Current().Config().Memory.Enabled {
		t.Error("memory.enabled should be false in snapshot")
	}

	// Masked secrets are ignored (no lock error, stored value untouched).
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"channels.0.app_secret": json.RawMessage(`"` + server.MaskedSecret + `"`),
	}}); err != nil {
		t.Fatalf("masked secret update: %v", err)
	}
	if got := a.cfgMgr.Current().Config().Channels[0].AppSecret; got != "secret" {
		t.Errorf("app_secret changed to %q", got)
	}

	// Locked keys return structured lock info.
	_, err = a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"channels.0.app_id": json.RawMessage(`"2002"`),
	}})
	requireAdminError(t, err, http.StatusBadRequest, "file", "channels.qq-main.app_id")

	// Invalid values and unknown keys are bad requests.
	_, err = a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"rules.sticker_level": json.RawMessage(`"bogus"`),
	}})
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"foo.bar": json.RawMessage(`1`),
	}})
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.UpdateSettings(ctx, server.SettingsUpdate{})
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.UpdateSettings(ctx, server.SettingsUpdate{
		Set:   map[string]json.RawMessage{"rules.sticker_level": json.RawMessage(`"quiet"`)},
		Unset: []string{"rules.sticker_level"},
	})
	requireAdminError(t, err, http.StatusBadRequest, "", "")

	// JSON null acts as unset and restores the default.
	view, err = a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"memory.enabled": json.RawMessage("null"),
	}})
	if err != nil {
		t.Fatalf("null unset: %v", err)
	}
	if _, ok := view.Sources["memory.enabled"]; ok || !a.cfgMgr.Current().Config().Memory.Enabled {
		t.Errorf("memory.enabled after null unset: sources=%v enabled=%v",
			view.Sources, a.cfgMgr.Current().Config().Memory.Enabled)
	}
	settings, _ = a.db.LoadSettings(ctx)
	if _, ok := settings["memory.enabled"]; ok {
		t.Errorf("memory.enabled still in db after unset: %v", settings)
	}

	// Disabling a channel deactivates its runtime; enabling restarts it.
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"channels.0.enabled": json.RawMessage(`false`),
	}}); err != nil {
		t.Fatalf("disable channel: %v", err)
	}
	ch := a.Channels().Channels[0]
	if ch.Enabled || ch.Runtime || ch.State != "disabled" {
		t.Fatalf("channel after disable = %+v", ch)
	}
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"channels.0.enabled": json.RawMessage(`true`),
	}}); err != nil {
		t.Fatalf("enable channel: %v", err)
	}
	waitForCondition(t, 3*time.Second, func() bool {
		ch := a.Channels().Channels[0]
		return ch.Enabled && ch.Runtime && ch.State == "connected"
	})
	select {
	case <-env.adapter.started:
	case <-time.After(3 * time.Second):
		t.Fatal("re-enabled channel adapter did not start")
	}
}

func TestAdminChannelsPatchAndRestart(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return strings.Replace(baseConfigYAML(u), "    enabled: true\n", "", 1)
	})
	defer env.app.Close()
	a := env.app
	ctx := t.Context()

	if _, err := a.PatchChannel(ctx, "missing", server.ChannelPatch{}); err == nil {
		t.Fatal("expected not found")
	} else {
		requireAdminError(t, err, http.StatusNotFound, "", "")
	}

	// Locked fields surface the lock.
	owners := []string{"x"}
	_, err := a.PatchChannel(ctx, "qq-main", server.ChannelPatch{Owners: &owners})
	requireAdminError(t, err, http.StatusBadRequest, "file", "channels.qq-main.owners")

	// Masked-only secret patch is a no-op rejected as empty.
	masked := server.MaskedSecret
	_, err = a.PatchChannel(ctx, "qq-main", server.ChannelPatch{AppSecret: &masked})
	requireAdminError(t, err, http.StatusBadRequest, "", "")

	limit := 2000
	c2cDeny := []string{" bad-1 ", "bad-1", "", "bad-2"}
	view, err := a.PatchChannel(ctx, "qq-main", server.ChannelPatch{
		TextChunkLimit: &limit,
		Access:         &server.AccessPatch{C2CDeny: &c2cDeny},
	})
	if err != nil {
		t.Fatalf("PatchChannel: %v", err)
	}
	if !view.Enabled || !view.Bound || !view.Runtime || view.State != "connected" {
		t.Errorf("channel view = %+v", view)
	}
	if got := a.cfgMgr.Current().Config().Channels[0].TextChunkLimit; got != 2000 {
		t.Errorf("text_chunk_limit = %d", got)
	}
	if view.Sources["text_chunk_limit"] != "db" || view.Sources["access.c2c_deny"] != "db" {
		t.Errorf("sources = %v", view.Sources)
	}
	cfg := a.cfgMgr.Current().Config()
	if got := cfg.Channels[0].Access.C2CDeny; len(got) != 2 || got[0] != "bad-1" || got[1] != "bad-2" {
		t.Errorf("normalized c2c_deny = %v", got)
	}

	// Restart builds a runtime; once running, restart swaps adapters.
	if err := a.RestartChannel(ctx, "qq-main"); err != nil {
		t.Fatalf("RestartChannel: %v", err)
	}
	if ch := a.Channels().Channels[0]; !ch.Runtime {
		t.Errorf("channel runtime not installed: %+v", ch)
	}
	if err := a.RestartChannel(ctx, "missing"); err == nil {
		t.Fatal("expected not found restart")
	} else {
		requireAdminError(t, err, http.StatusNotFound, "", "")
	}

	// Disable then restart -> conflict.
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"channels.0.enabled": json.RawMessage(`false`),
	}}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	err = a.RestartChannel(ctx, "qq-main")
	requireAdminError(t, err, http.StatusConflict, "", "")
}

func TestAdminSessionsListMessagesResetStop(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	a := env.app
	ctx := t.Context()

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "你好呀", "m1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:你好呀" {
		t.Fatalf("reply = %q", out.Text)
	}
	sess, err := a.db.FindSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("find session: %v", err)
	}
	var sv server.SessionView
	waitForCondition(t, 3*time.Second, func() bool {
		list, err := a.ListSessions(ctx)
		if err != nil || len(list) != 1 {
			return false
		}
		if list[0].Busy {
			return false
		}
		sv = list[0]
		return true
	})
	if sv.ID != sess.ID || sv.ChannelID != "qq-main" || sv.Scope != "c2c" || sv.PeerID != "u1" || sv.Epoch != 0 {
		t.Errorf("session view = %+v", sv)
	}

	gotSess, msgs, err := a.SessionMessages(ctx, sess.ID, 100)
	if err != nil {
		t.Fatalf("SessionMessages: %v", err)
	}
	if gotSess.ID != sess.ID || len(msgs) < 2 {
		t.Fatalf("messages = %+v (session %+v)", msgs, gotSess)
	}
	if msgs[0].Role != "user" || msgs[0].Content != "你好呀" {
		t.Errorf("first message = %+v", msgs[0])
	}
	_, limited, err := a.SessionMessages(ctx, sess.ID, 1)
	if err != nil || len(limited) != 1 {
		t.Errorf("limited messages = %+v, %v", limited, err)
	}

	updated, err := a.ResetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("ResetSession: %v", err)
	}
	if updated.Epoch != 1 {
		t.Errorf("epoch after reset = %d", updated.Epoch)
	}
	if stored, err := a.sessions.GetByID(ctx, sess.ID); err != nil || stored.Epoch != 1 {
		t.Errorf("stored epoch = %d, %v", stored.Epoch, err)
	}

	stopped, err := a.StopSession(ctx, sess.ID)
	if err != nil || stopped {
		t.Errorf("idle StopSession = %v, %v", stopped, err)
	}
	if _, _, err := a.SessionMessages(ctx, "nope", 10); err == nil {
		t.Error("expected not found")
	} else {
		requireAdminError(t, err, http.StatusNotFound, "", "")
	}
	if _, err := a.ResetSession(ctx, "nope"); err == nil {
		t.Error("expected reset not found")
	} else {
		requireAdminError(t, err, http.StatusNotFound, "", "")
	}
	if _, err := a.StopSession(ctx, "nope"); err == nil {
		t.Error("expected stop not found")
	} else {
		requireAdminError(t, err, http.StatusNotFound, "", "")
	}
	if err := a.DeleteSession(ctx, "nope"); err == nil {
		t.Error("expected delete not found")
	} else {
		requireAdminError(t, err, http.StatusNotFound, "", "")
	}
	if err := a.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := a.sessions.GetByID(ctx, sess.ID); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("session still available after delete: %v", err)
	}
	if list, err := a.ListSessions(ctx); err != nil || len(list) != 0 {
		t.Errorf("sessions after delete = %+v, %v", list, err)
	}
	if msgs, err := a.db.ListMessages(ctx, sess.ID, 10); err != nil || len(msgs) != 0 {
		t.Errorf("messages after delete = %+v, %v", msgs, err)
	}
}

func TestAdminPersonaFilesAndPreview(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := t.Context()

	view, err := a.PersonaView(ctx, "")
	if err != nil {
		t.Fatalf("PersonaView: %v", err)
	}
	if !view.Enabled || view.StickerLevel != "normal" || len(view.Files) != 3 {
		t.Fatalf("persona view = %+v", view)
	}
	for _, f := range view.Files {
		if f.Path == "sticker-levels.md" {
			if !f.Exists {
				t.Error("sticker-levels.md should be seeded on startup")
			}
			continue
		}
		if f.Exists {
			t.Errorf("file %s should not exist yet", f.Path)
		}
	}
	if !strings.Contains(view.Preview.Direct, "peanuts") || view.Preview.Direct == "" {
		t.Errorf("expected base rules in preview: %q", view.Preview.Direct)
	}
	if strings.Contains(view.Preview.Direct, "测试人格") {
		t.Errorf("preview unexpectedly contains persona text")
	}

	missing, err := a.ReadPersonaFile(ctx, "", "direct.md")
	if err != nil || missing.Exists {
		t.Fatalf("read missing direct = %+v, %v", missing, err)
	}
	written, err := a.WritePersonaFile(ctx, "", "direct.md", "你是测试人格，喜欢猫。")
	if err != nil || !written.Exists || written.Size == 0 {
		t.Fatalf("write direct = %+v, %v", written, err)
	}
	read, err := a.ReadPersonaFile(ctx, "", "direct.md")
	if err != nil || read.Content != "你是测试人格，喜欢猫。" {
		t.Fatalf("read direct = %+v, %v", read, err)
	}
	view, err = a.PersonaView(ctx, "")
	if err != nil {
		t.Fatalf("PersonaView after write: %v", err)
	}
	if !strings.Contains(view.Preview.Direct, "测试人格") {
		t.Errorf("direct preview missing persona: %q", view.Preview.Direct)
	}
	if strings.Contains(view.Preview.Group, "测试人格") {
		t.Errorf("group preview should not include direct persona")
	}

	if _, err := a.WritePersonaFile(ctx, "", "lessons/语气.md", "经验：称呼对方为小明。"); err != nil {
		t.Fatalf("write lesson: %v", err)
	}
	view, _ = a.PersonaView(ctx, "")
	var lessonListed bool
	for _, f := range view.Files {
		if f.Path == "lessons/语气.md" && f.Kind == "lessons" && f.Exists {
			lessonListed = true
		}
	}
	if !lessonListed {
		t.Errorf("lesson not listed: %+v", view.Files)
	}
	if !strings.Contains(view.Preview.Group, "称呼对方为小明") || !strings.Contains(view.Preview.Direct, "称呼对方为小明") {
		t.Errorf("lesson missing from previews")
	}
	if err := a.DeletePersonaFile(ctx, "", "lessons/语气.md"); err != nil {
		t.Fatalf("delete lesson: %v", err)
	}
	if _, err := a.ReadPersonaFile(ctx, "", "lessons/语气.md"); err != nil {
		t.Fatalf("read deleted lesson: %v", err)
	}
	if err := a.DeletePersonaFile(ctx, "", "lessons/missing.md"); err == nil {
		t.Error("expected not found")
	} else {
		requireAdminError(t, err, http.StatusNotFound, "", "")
	}
	if _, err := a.WritePersonaFile(ctx, "", "worldbook/咖啡.md", "---\nkeywords: [咖啡]\nscope: all\n---\n咖啡设定"); err != nil {
		t.Fatalf("write worldbook: %v", err)
	}
	view, _ = a.PersonaView(ctx, "")
	foundWorldbook := false
	for _, f := range view.Files {
		if f.Path == "worldbook/咖啡.md" && f.Kind == "worldbook" && f.Exists {
			foundWorldbook = true
		}
	}
	if !foundWorldbook {
		t.Errorf("worldbook file not listed: %+v", view.Files)
	}
	if err := a.DeletePersonaFile(ctx, "", "worldbook/咖啡.md"); err != nil {
		t.Fatalf("delete worldbook: %v", err)
	}
	if _, err := a.ReadPersonaFile(ctx, "", "worldbook/咖啡.md"); err != nil || func() bool {
		f, _ := a.ReadPersonaFile(ctx, "", "worldbook/咖啡.md")
		return f.Exists
	}() {
		t.Errorf("worldbook still exists after delete")
	}
	if err := a.DeletePersonaFile(ctx, "", "direct.md"); err == nil {
		t.Error("expected delete direct to fail")
	} else {
		requireAdminError(t, err, http.StatusBadRequest, "", "")
	}

	// Path traversal and unsupported names are rejected.
	for _, p := range []string{
		"", "../direct.md", "lessons/../x.md", "lessons/sub/x.md",
		"lessons/.hidden.md", "lessons/x.txt", "lessons/", "persona/direct.md",
		"direct.md ", "lessons/a\\b.md", "worldbook/../x.md", "worldbook/bad.txt", "worldbook/",
	} {
		if _, err := a.ReadPersonaFile(ctx, "", p); err == nil {
			t.Errorf("path %q should be rejected", p)
			continue
		} else {
			requireAdminError(t, err, http.StatusBadRequest, "", "")
		}
		if _, err := a.WritePersonaFile(ctx, "", p, "x"); err == nil {
			t.Errorf("write path %q should be rejected", p)
		}
	}
	if _, err := a.WritePersonaFile(ctx, "", "group.md", strings.Repeat("x", personaMaxBytes+1)); err == nil {
		t.Error("oversized persona write should fail")
	} else {
		requireAdminError(t, err, http.StatusBadRequest, "", "")
	}
}

func TestAdminMemorySearchStatsAndPeerDelete(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := t.Context()
	at := time.Date(2026, 4, 1, 8, 0, 0, 0, time.UTC)
	insert := func(peer, text, status string, created time.Time) int64 {
		c := memory.Chunk{
			ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: peer,
			SessionID: "s-" + peer, SeqStart: 1, SeqEnd: 2, Text: text,
			Status: status, CreatedAt: created,
		}
		id, err := a.db.InsertChunk(ctx, c)
		if err != nil {
			t.Fatalf("InsertChunk: %v", err)
		}
		return id
	}
	id1 := insert("u1", "我喜欢吃草莓蛋糕", memory.StatusActive, at)
	insert("u2", "草莓布丁也很好吃", memory.StatusActive, at.Add(time.Hour))
	insert("u2", "归档的草莓记录", memory.StatusArchived, at.Add(2*time.Hour))
	if err := a.db.UpdateChunkVector(ctx, id1, []float32{0.6, 0.8}, "emb", 2); err != nil {
		t.Fatalf("UpdateChunkVector: %v", err)
	}

	hits, err := a.MemorySearch(ctx, server.MemorySearchQuery{Q: "草莓", Limit: 20})
	if err != nil {
		t.Fatalf("MemorySearch: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("hits = %+v", hits)
	}
	for _, h := range hits {
		if h.Status != memory.StatusActive {
			t.Errorf("archived chunk leaked: %+v", h)
		}
		if h.PeerID == "u1" && !h.HasVector {
			t.Errorf("u1 chunk should have vector: %+v", h)
		}
	}
	hits, err = a.MemorySearch(ctx, server.MemorySearchQuery{Q: "草莓", Peer: "u1", Limit: 20})
	if err != nil || len(hits) != 1 || hits[0].Text != "我喜欢吃草莓蛋糕" {
		t.Fatalf("peer filtered hits = %+v, %v", hits, err)
	}
	hits, err = a.MemorySearch(ctx, server.MemorySearchQuery{Q: "草莓?", Limit: 20})
	if err != nil {
		t.Fatalf("MemorySearch punctuation: %v", err)
	}
	if hits == nil {
		t.Error("MemorySearch should return a non-nil slice")
	}

	stats, err := a.MemoryStats(ctx)
	if err != nil {
		t.Fatalf("MemoryStats: %v", err)
	}
	if !stats.Enabled || stats.Total != 3 || stats.Active != 2 || stats.Archived != 1 || stats.Embedded != 1 || stats.PendingVectors != 0 {
		t.Errorf("stats = %+v", stats)
	}
	if stats.Embedder.Type != "none" || stats.Retrieval["top_k"] != 6 || stats.Retrieval["rrf_k"] != 60 {
		t.Errorf("embedder/retrieval = %+v / %v", stats.Embedder, stats.Retrieval)
	}
	if stats.LatestAt == nil || !stats.LatestAt.Equal(at.Add(2*time.Hour)) {
		t.Errorf("latest = %v", stats.LatestAt)
	}
	if len(stats.Peers) != 2 || stats.Peers[0].PeerID != "u2" || stats.Peers[0].Chunks != 2 || stats.Peers[0].Active != 1 {
		t.Fatalf("peers = %+v", stats.Peers)
	}

	n, err := a.DeleteMemoryPeer(ctx, "u2", "archive", "qq-main", "c2c")
	if err != nil || n != 2 {
		t.Fatalf("archive u2 = %d, %v", n, err)
	}
	stats, _ = a.MemoryStats(ctx)
	if stats.Active != 1 || stats.Archived != 2 {
		t.Errorf("stats after archive = %+v", stats)
	}
	n, err = a.DeleteMemoryPeer(ctx, "u2", "delete", "qq-main", "c2c")
	if err != nil || n != 2 {
		t.Fatalf("delete u2 = %d, %v", n, err)
	}
	stats, _ = a.MemoryStats(ctx)
	if stats.Total != 1 || len(stats.Peers) != 1 || stats.Peers[0].PeerID != "u1" {
		t.Errorf("stats after delete = %+v", stats)
	}

	_, err = a.DeleteMemoryPeer(ctx, "", "archive", "", "")
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.DeleteMemoryPeer(ctx, "u1", "nuke", "", "")
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.DeleteMemoryPeer(ctx, "u1", "archive", "", "bad")
	requireAdminError(t, err, http.StatusBadRequest, "", "")
}

func TestAdminMemoryForgetModesWithFacts(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := t.Context()
	at := time.Date(2026, 4, 2, 8, 0, 0, 0, time.UTC)
	seed := func(peer string) {
		t.Helper()
		if _, err := a.db.InsertChunk(ctx, memory.Chunk{
			ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: peer,
			SessionID: "s-" + peer, SeqStart: 1, SeqEnd: 2, Text: peer + " 的草莓记忆",
			Status: memory.StatusActive, CreatedAt: at,
		}); err != nil {
			t.Fatalf("InsertChunk %s: %v", peer, err)
		}
		if _, err := a.db.InsertFact(ctx, memory.Fact{
			ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: peer,
			Statement: peer + " 喜欢草莓", Status: memory.StatusActive, CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatalf("InsertFact %s: %v", peer, err)
		}
	}
	seed("u1")
	seed("u2")
	seed("u3")

	stats, err := a.MemoryStats(ctx)
	if err != nil || stats.Facts != 3 || stats.FactsActive != 3 {
		t.Fatalf("stats before = %+v, %v", stats, err)
	}
	search := func(peer string) []memory.Fact {
		t.Helper()
		facts, err := a.memoryMgr.SearchFacts(ctx, memory.Query{
			ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: peer, Text: "草莓", TopK: 5,
		})
		if err != nil {
			t.Fatalf("SearchFacts %s: %v", peer, err)
		}
		return facts
	}

	// break: rows retained but hidden from recall/search.
	n, err := a.DeleteMemoryPeer(ctx, "u1", "break", "qq-main", "c2c")
	if err != nil || n != 2 {
		t.Fatalf("break u1 = %d, %v", n, err)
	}
	if facts := search("u1"); len(facts) != 0 {
		t.Errorf("u1 facts after break = %+v", facts)
	}
	if facts := search("u2"); len(facts) != 1 || facts[0].Statement != "u2 喜欢草莓" {
		t.Errorf("u2 facts after u1 break = %+v", facts)
	}
	stats, _ = a.MemoryStats(ctx)
	if stats.Total != 3 || stats.Active != 2 || stats.Facts != 3 || stats.FactsActive != 2 {
		t.Errorf("stats after break = %+v", stats)
	}

	// archive: snapshot retained but hidden.
	n, err = a.DeleteMemoryPeer(ctx, "u2", "archive", "qq-main", "c2c")
	if err != nil || n != 2 {
		t.Fatalf("archive u2 = %d, %v", n, err)
	}
	if facts := search("u2"); len(facts) != 0 {
		t.Errorf("u2 facts after archive = %+v", facts)
	}
	stats, _ = a.MemoryStats(ctx)
	if stats.Total != 3 || stats.Active != 1 || stats.Archived != 1 || stats.Facts != 3 || stats.FactsActive != 1 {
		t.Errorf("stats after archive = %+v", stats)
	}

	// delete (mode normalized): rows removed completely.
	n, err = a.DeleteMemoryPeer(ctx, "u3", " DELETE ", "qq-main", "c2c")
	if err != nil || n != 2 {
		t.Fatalf("delete u3 = %d, %v", n, err)
	}
	if facts := search("u3"); len(facts) != 0 {
		t.Errorf("u3 facts after delete = %+v", facts)
	}
	stats, _ = a.MemoryStats(ctx)
	if stats.Total != 2 || stats.Active != 0 || stats.Archived != 1 || stats.Facts != 2 || stats.FactsActive != 0 {
		t.Errorf("stats after delete = %+v", stats)
	}

	_, err = a.DeleteMemoryPeer(ctx, "u1", "nuke", "", "")
	ae := requireAdminError(t, err, http.StatusBadRequest, "", "")
	if ae.Message != "mode must be break, archive or delete" {
		t.Errorf("invalid mode message = %q", ae.Message)
	}
}

func TestAdminMemoryConsolidateAndDiaryEdgeRecall(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := t.Context()
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	yStart := today.AddDate(0, 0, -1)
	yDay := yStart.Format("2006-01-02")
	at := yStart.Add(10 * time.Hour)

	if _, err := a.db.InsertChunk(ctx, memory.Chunk{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", SessionID: "s1",
		SeqStart: 1, SeqEnd: 2, Text: "聊到周末想买草莓蛋糕",
		Status: memory.StatusActive, CreatedAt: at,
	}); err != nil {
		t.Fatalf("InsertChunk: %v", err)
	}
	if _, err := a.db.InsertFact(ctx, memory.Fact{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1",
		Statement: "用户喜欢草莓蛋糕", Subject: "用户", Predicate: "喜欢", Object: "草莓蛋糕",
		Importance: 0.8, Status: memory.StatusActive, CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		t.Fatalf("InsertFact u1: %v", err)
	}
	if _, err := a.db.InsertFact(ctx, memory.Fact{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u2",
		Statement: "u2 也喜欢草莓", Subject: "u2", Predicate: "喜欢", Object: "草莓",
		Importance: 0.5, Status: memory.StatusActive, CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		t.Fatalf("InsertFact u2: %v", err)
	}

	res, err := a.ConsolidateMemory(ctx, "")
	if err != nil {
		t.Fatalf("ConsolidateMemory: %v", err)
	}
	if res.Day != yDay || res.Peers != 2 || res.Diaries != 2 || res.Edges != 2 {
		t.Fatalf("consolidate = %+v, want day %s peers 2 diaries 2 edges 2", res, yDay)
	}
	res2, err := a.ConsolidateMemory(ctx, yDay)
	if err != nil || res2 != res {
		t.Fatalf("replay = %+v, %v; want %+v", res2, err, res)
	}
	stats, err := a.MemoryStats(ctx)
	if err != nil {
		t.Fatalf("MemoryStats: %v", err)
	}
	if stats.Diaries != 2 || stats.DiariesActive != 2 || stats.Edges != 2 || stats.EdgesActive != 2 {
		t.Errorf("stats = diaries %d/%d edges %d/%d", stats.Diaries, stats.DiariesActive, stats.Edges, stats.EdgesActive)
	}

	recalled, err := a.memoryMgr.Recall(ctx, memory.Query{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓",
	})
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if len(recalled.Diaries) != 1 || len(recalled.Edges) != 1 || recalled.Diaries[0].PeerID != "u1" || recalled.Edges[0].PeerID != "u1" {
		t.Fatalf("recalled layers = diaries %+v edges %+v", recalled.Diaries, recalled.Edges)
	}
	out := memory.FormatResult(recalled)
	for _, want := range []string{"（日记）", "（关系）", "用户 —喜欢→ 草莓蛋糕"} {
		if !strings.Contains(out, want) {
			t.Errorf("FormatResult missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "u2 也喜欢草莓") {
		t.Errorf("u2 diary leaked into u1 recall:\n%s", out)
	}

	_, err = a.ConsolidateMemory(ctx, "2026/06/01")
	ae := requireAdminError(t, err, http.StatusBadRequest, "", "")
	if ae.Message != "day must be YYYY-MM-DD" {
		t.Errorf("invalid day message = %q", ae.Message)
	}

	// break forgets the diary and removes edges together with chunks/facts.
	n, err := a.DeleteMemoryPeer(ctx, "u1", "break", "qq-main", "c2c")
	if err != nil || n != 3 {
		t.Fatalf("break u1 = %d, %v; want 3", n, err)
	}
	stats, _ = a.MemoryStats(ctx)
	if stats.Diaries != 2 || stats.DiariesActive != 1 || stats.Edges != 1 || stats.EdgesActive != 1 {
		t.Errorf("stats after break = diaries %d/%d edges %d/%d", stats.Diaries, stats.DiariesActive, stats.Edges, stats.EdgesActive)
	}
	recalled, err = a.memoryMgr.Recall(ctx, memory.Query{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓",
	})
	if err != nil {
		t.Fatalf("Recall after break: %v", err)
	}
	if len(recalled.Diaries) != 0 || len(recalled.Edges) != 0 {
		t.Errorf("broken peer still recalls layers: %+v / %+v", recalled.Diaries, recalled.Edges)
	}

	if err := a.cfgMgr.ApplyDynamic(map[string]json.RawMessage{
		"memory.enabled": json.RawMessage(`false`),
	}, nil); err != nil {
		t.Fatalf("disable memory: %v", err)
	}
	_, err = a.ConsolidateMemory(ctx, "")
	ae = requireAdminError(t, err, http.StatusBadRequest, "", "")
	if ae.Message != "memory is disabled" {
		t.Errorf("disabled message = %q", ae.Message)
	}
}
