package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/command"
	"peanuts/internal/config"
	"peanuts/internal/memory"
	"peanuts/internal/persona"
	"peanuts/internal/server"
	"peanuts/internal/session"
	"peanuts/internal/storage"
)

var (
	_ server.ConfigAdmin  = (*App)(nil)
	_ server.ChannelAdmin = (*App)(nil)
	_ server.SessionAdmin = (*App)(nil)
	_ server.PersonaAdmin = (*App)(nil)
	_ server.MemoryAdmin  = (*App)(nil)
	_ server.ToolAdmin    = (*App)(nil)
	_ command.Forgetter   = (*App)(nil)
)

type personaPaths struct {
	direct        string
	group         string
	lessons       string
	worldbook     string
	stickerLevels string
}

const (
	personaPathDirect        = "direct.md"
	personaPathGroup         = "group.md"
	personaPathStickerLevels = "sticker-levels.md"
	personaMaxBytes          = 512 << 10
)

// channelDynamicFields lists channel-relative keys exposed as editable and
// carrying source information on channel/rules views.
var channelDynamicFields = []string{
	"enabled", "app_id", "app_secret", "streaming", "text_chunk_limit", "owners",
	"access.c2c_mode", "access.c2c_allow", "access.c2c_deny",
	"access.group_mode", "access.group_allow", "access.group_deny",
	"rules.sticker_level", "rules.wake.enabled", "rules.wake.strong",
	"rules.wake.weak", "rules.wake.excludes",
	"rules.quiet_window.idle_ms", "rules.quiet_window.empty_shell_ms",
	"rules.quiet_window.max_wait_ms", "rules.quiet_window.max_fragments",
}

func maskSecretField(m map[string]any, key string) {
	if s, ok := m[key].(string); ok && s != "" {
		m[key] = server.MaskedSecret
	}
}

func maskSecrets(raw map[string]any) {
	if sc, ok := raw["server"].(map[string]any); ok {
		maskSecretField(sc, "admin_token")
	}
	if llm, ok := raw["llm"].(map[string]any); ok {
		if provs, ok := llm["providers"].(map[string]any); ok {
			for _, pv := range provs {
				if pm, ok := pv.(map[string]any); ok {
					maskSecretField(pm, "api_key")
				}
			}
		}
	}
	if chans, ok := raw["channels"].([]any); ok {
		for _, cv := range chans {
			if cm, ok := cv.(map[string]any); ok {
				maskSecretField(cm, "app_secret")
			}
		}
	}
	if mem, ok := raw["memory"].(map[string]any); ok {
		if emb, ok := mem["embedder"].(map[string]any); ok {
			maskSecretField(emb, "api_key")
		}
	}
	if kbCfg, ok := raw["kb"].(map[string]any); ok {
		if emb, ok := kbCfg["embedder"].(map[string]any); ok {
			maskSecretField(emb, "api_key")
		}
		if rr, ok := kbCfg["reranker"].(map[string]any); ok {
			maskSecretField(rr, "api_key")
		}
	}
}

func splitSources(snap *config.Snapshot) (map[string]string, map[string]string) {
	srcs := snap.Sources()
	locked := make(map[string]string)
	for k, v := range srcs {
		if v == "file" || v == "env" {
			locked[k] = v
		}
	}
	return srcs, locked
}

func channelRelativeSources(snap *config.Snapshot, channelID string) (map[string]string, map[string]string) {
	prefix := "channels." + channelID + "."
	src := make(map[string]string, len(channelDynamicFields))
	locked := make(map[string]string)
	for _, field := range channelDynamicFields {
		s := snap.Source(prefix + field)
		src[field] = s
		if s == "file" || s == "env" {
			locked[field] = s
		}
	}
	return src, locked
}

func toStringList(v any) []string {
	switch t := v.(type) {
	case []string:
		if t == nil {
			return []string{}
		}
		return append([]string{}, t...)
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return []string{}
	}
}

func toMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// Config implements server.ConfigAdmin.
func (a *App) Config() server.ConfigView {
	snap := a.cfgMgr.Current()
	raw := snap.Map()
	maskSecrets(raw)
	sources, locked := splitSources(snap)
	return server.ConfigView{
		Config:   raw,
		Sources:  sources,
		Dynamic:  config.DynamicKeysFor(config.ChannelIDs(snap.Config()), snap.Config().LLM.Providers),
		Locked:   locked,
		Warnings: a.currentWarnings(),
	}
}

// Rules implements server.ConfigAdmin.
func (a *App) Rules() server.RulesView {
	snap := a.cfgMgr.Current()
	raw := snap.Map()
	sources, locked := splitSources(snap)
	rules := toMap(raw["rules"])
	chans, _ := raw["channels"].([]any)
	views := make([]server.RulesChannelView, 0, len(chans))
	for i, item := range chans {
		cm := toMap(item)
		src, lk := channelRelativeSources(snap, stringField(cm, "id"))
		owners, _ := cm["owners"].([]any)
		access := toMap(cm["access"])
		views = append(views, server.RulesChannelView{
			Index:   i,
			ID:      stringField(cm, "id"),
			Enabled: boolField(cm, "enabled"),
			Owners:  toStringList(owners),
			Access:  access,
			Rules:   toMap(cm["rules"]),
			Sources: src,
			Locked:  lk,
		})
	}
	return server.RulesView{
		Rules:    rules,
		Channels: views,
		Sources:  sources,
		Dynamic:  config.DynamicKeysFor(config.ChannelIDs(snap.Config()), snap.Config().LLM.Providers),
		Locked:   locked,
	}
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func boolField(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

func normalizeStringList(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// canonicalSettingsKey rewrites the legacy channels.<index>.<field> form to
// the stable channels.<id>.<field> form. Admin writes are always persisted by
// ID so renaming or inserting a bot never shifts another bot's settings.
func (a *App) canonicalSettingsKey(key string) string {
	id, ok := config.ChannelIDFromKey(key)
	if !ok {
		return key
	}
	idx, err := strconv.Atoi(id)
	if err != nil || idx < 0 {
		return key
	}
	channels := a.cfgMgr.Current().Config().Channels
	if idx >= len(channels) {
		return key
	}
	return "channels." + channels[idx].ID + "." + strings.TrimPrefix(key, "channels."+id+".")
}

// channelRuntimeKey reports the channel ID when modifying key requires
// activating, restarting or stopping that channel runtime. Per-bot rule
// overrides (channels.<id>.rules.*) are read dynamically on each message and
// do not need a gateway reconnect.
func channelRuntimeKey(key string) (string, bool) {
	id, ok := config.ChannelIDFromKey(key)
	if !ok {
		return "", false
	}
	rest := strings.TrimPrefix(key, "channels."+id+".")
	if strings.HasPrefix(rest, "rules.") {
		return "", false
	}
	return id, true
}

// UpdateSettings implements server.ConfigAdmin.
func (a *App) UpdateSettings(ctx context.Context, req server.SettingsUpdate) (server.ConfigView, error) {
	if len(req.Set) == 0 && len(req.Unset) == 0 {
		return server.ConfigView{}, server.NewBadRequest("no settings provided")
	}
	set := make(map[string]json.RawMessage, len(req.Set))
	unsetSeen := make(map[string]bool, len(req.Unset)+1)
	var unset []string
	addUnset := func(k string) error {
		k = a.canonicalSettingsKey(strings.TrimSpace(k))
		if k == "" {
			return server.NewBadRequest("setting key must not be empty")
		}
		if unsetSeen[k] {
			return nil
		}
		unsetSeen[k] = true
		unset = append(unset, k)
		return nil
	}
	for rawKey, rawVal := range req.Set {
		key := a.canonicalSettingsKey(strings.TrimSpace(rawKey))
		if key == "" {
			return server.ConfigView{}, server.NewBadRequest("setting key must not be empty")
		}
		val := bytes.TrimSpace(rawVal)
		if len(val) == 0 {
			return server.ConfigView{}, server.NewBadRequest("empty value for setting " + key)
		}
		var s string
		if err := json.Unmarshal(val, &s); err == nil && s == server.MaskedSecret {
			continue
		}
		if string(val) == "null" {
			if err := addUnset(key); err != nil {
				return server.ConfigView{}, err
			}
			continue
		}
		set[key] = append(json.RawMessage(nil), val...)
	}
	for _, rawKey := range req.Unset {
		if err := addUnset(rawKey); err != nil {
			return server.ConfigView{}, err
		}
	}
	for k := range set {
		if unsetSeen[k] {
			return server.ConfigView{}, server.NewBadRequest(fmt.Sprintf("setting %s appears in both set and unset", k))
		}
	}
	sort.Strings(unset)
	if len(set) == 0 && len(unset) == 0 {
		return a.Config(), nil
	}

	a.bindOp.Lock()
	defer a.bindOp.Unlock()

	if err := a.cfgMgr.CheckDynamic(set, unset); err != nil {
		var le *config.LockedError
		if errors.As(err, &le) {
			return server.ConfigView{}, server.NewLockedError(le.Key, le.By, fmt.Sprintf("配置项 %s 由 %s 锁定，无法在管理台修改", le.Key, le.By))
		}
		return server.ConfigView{}, server.NewBadRequest(err.Error())
	}
	if err := a.db.UpdateSettings(ctx, set, unset); err != nil {
		return server.ConfigView{}, err
	}
	if err := a.cfgMgr.ApplyDynamic(set, unset); err != nil {
		return server.ConfigView{}, err
	}
	a.syncTTSTool()

	touched := make(map[string]bool)
	for k := range set {
		if id, ok := channelRuntimeKey(k); ok {
			touched[id] = true
		}
	}
	for _, k := range unset {
		if id, ok := channelRuntimeKey(k); ok {
			touched[id] = true
		}
	}
	if len(touched) > 0 {
		cfg := a.cfgMgr.Current().Config()
		for _, cc := range cfg.Channels {
			if !touched[cc.ID] {
				continue
			}
			if cc.Enabled && cc.Kind == "qqofficial" && cc.AppID != "" && cc.AppSecret != "" {
				if err := a.activateChannel(cc); err != nil {
					a.log.Error("channel restart after settings update failed", "channel", cc.ID, "err", err)
				}
			} else {
				a.deactivateChannel(cc.ID)
			}
		}
	}
	return a.Config(), nil
}

func (a *App) channelRuntimeStatus(cc config.ChannelConfig) (runtime bool, state string, since *time.Time, lastErr string, lastEvent *time.Time) {
	a.chMu.RLock()
	cr := a.channelLocked(cc.ID)
	a.chMu.RUnlock()
	if cr == nil {
		switch {
		case !cc.Enabled:
			state = "disabled"
		case cc.AppID == "" || cc.AppSecret == "":
			state = "unbound"
		default:
			state = "stopped"
		}
		return false, state, nil, "", nil
	}
	h := cr.adapter.Health()
	return true, h.State, nonZeroTime(h.Since), h.LastError, nonZeroTime(h.LastEventAt)
}

// Channels implements server.ChannelAdmin.
func (a *App) Channels() server.ChannelsView {
	snap := a.cfgMgr.Current()
	cfg := snap.Config()
	raw := snap.Map()
	maskSecrets(raw)
	rawChans, _ := raw["channels"].([]any)
	out := make([]server.ChannelView, 0, len(cfg.Channels))
	for i, cc := range cfg.Channels {
		cm := map[string]any{}
		if i < len(rawChans) {
			cm = toMap(rawChans[i])
		}
		src, locked := channelRelativeSources(snap, cc.ID)
		rt, state, since, lastErr, lastEvent := a.channelRuntimeStatus(cc)
		out = append(out, server.ChannelView{
			Index:       i,
			ID:          cc.ID,
			Kind:        cc.Kind,
			Enabled:     cc.Enabled,
			Bound:       cc.AppID != "" && cc.AppSecret != "",
			State:       state,
			Runtime:     rt,
			Since:       since,
			LastError:   lastErr,
			LastEventAt: lastEvent,
			Config:      cm,
			Sources:     src,
			Locked:      locked,
			Deletable:   snap.Source(botCatalogKey(cc.ID)) == "db",
		})
	}
	return server.ChannelsView{Channels: out}
}

// PatchChannel implements server.ChannelAdmin.
func (a *App) PatchChannel(ctx context.Context, id string, patch server.ChannelPatch) (server.ChannelView, error) {
	cfg := a.cfgMgr.Current().Config()
	idx := -1
	for i, cc := range cfg.Channels {
		if cc.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return server.ChannelView{}, server.NewNotFound("channel not found: " + id)
	}
	prefix := "channels." + id + "."
	set := make(map[string]json.RawMessage)
	add := func(field string, val any) error {
		b, err := json.Marshal(val)
		if err != nil {
			return err
		}
		set[prefix+field] = b
		return nil
	}
	if patch.Enabled != nil {
		_ = add("enabled", *patch.Enabled)
	}
	if patch.AppID != nil {
		_ = add("app_id", strings.TrimSpace(*patch.AppID))
	}
	if patch.AppSecret != nil && strings.TrimSpace(*patch.AppSecret) != server.MaskedSecret {
		_ = add("app_secret", *patch.AppSecret)
	}
	if patch.Streaming != nil {
		_ = add("streaming", *patch.Streaming)
	}
	if patch.TextChunkLimit != nil {
		_ = add("text_chunk_limit", *patch.TextChunkLimit)
	}
	if patch.Owners != nil {
		_ = add("owners", normalizeStringList(*patch.Owners))
	}
	if ac := patch.Access; ac != nil {
		if ac.C2CMode != nil {
			_ = add("access.c2c_mode", strings.TrimSpace(*ac.C2CMode))
		}
		if ac.C2CAllow != nil {
			_ = add("access.c2c_allow", normalizeStringList(*ac.C2CAllow))
		}
		if ac.C2CDeny != nil {
			_ = add("access.c2c_deny", normalizeStringList(*ac.C2CDeny))
		}
		if ac.GroupMode != nil {
			_ = add("access.group_mode", strings.TrimSpace(*ac.GroupMode))
		}
		if ac.GroupAllow != nil {
			_ = add("access.group_allow", normalizeStringList(*ac.GroupAllow))
		}
		if ac.GroupDeny != nil {
			_ = add("access.group_deny", normalizeStringList(*ac.GroupDeny))
		}
	}
	if len(set) == 0 {
		return server.ChannelView{}, server.NewBadRequest("no channel fields to update")
	}
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: set}); err != nil {
		return server.ChannelView{}, err
	}
	for _, ch := range a.Channels().Channels {
		if ch.ID == id {
			return ch, nil
		}
	}
	return server.ChannelView{}, server.NewNotFound("channel not found: " + id)
}

// RestartChannel implements server.ChannelAdmin.
func (a *App) RestartChannel(ctx context.Context, id string) error {
	cfg := a.cfgMgr.Current().Config()
	var target config.ChannelConfig
	found := false
	for _, cc := range cfg.Channels {
		if cc.ID == id {
			target = cc
			found = true
			break
		}
	}
	if !found {
		return server.NewNotFound("channel not found: " + id)
	}
	if !target.Enabled || target.Kind != "qqofficial" || target.AppID == "" || target.AppSecret == "" {
		return server.NewConflict("通道未启用或尚未绑定机器人凭据，无法重启")
	}
	a.bindOp.Lock()
	defer a.bindOp.Unlock()
	if err := a.activateChannel(target); err != nil {
		return server.NewConflict("通道重启失败: " + err.Error())
	}
	return nil
}

func (a *App) sessionView(s session.Session) server.SessionView {
	var q session.QueueStatus
	if a.sessions != nil {
		q = a.sessions.QueueStatus(s.ID)
	}
	running := q.Running
	busy := q.Busy()
	if a.runtime != nil && a.runtime.Busy(s.ID) {
		busy = true
		if running == 0 {
			running = 1
		}
	}
	return server.SessionView{
		ID:        s.ID,
		ChannelID: s.ChannelID,
		Scope:     string(s.Scope),
		PeerID:    s.PeerID,
		Title:     s.Title,
		Model:     s.Model,
		Preset:    s.Preset,
		Epoch:     s.Epoch,
		CreatedAt: s.CreatedAt,
		UpdatedAt: s.UpdatedAt,
		Pending:   q.Pending,
		Running:   running,
		Busy:      busy,
	}
}

func mapSessionErr(err error) error {
	if errors.Is(err, session.ErrNotFound) {
		return server.NewNotFound("session not found")
	}
	return err
}

// ListSessions implements server.SessionAdmin.
func (a *App) ListSessions(ctx context.Context) ([]server.SessionView, error) {
	list, err := a.sessions.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]server.SessionView, 0, len(list))
	for _, s := range list {
		out = append(out, a.sessionView(s))
	}
	return out, nil
}

// SessionMessages implements server.SessionAdmin.
func (a *App) SessionMessages(ctx context.Context, id string, limit int) (server.SessionView, []server.MessageView, error) {
	s, err := a.sessions.GetByID(ctx, id)
	if err != nil {
		return server.SessionView{}, nil, mapSessionErr(err)
	}
	msgs, err := a.db.ListMessages(ctx, id, limit)
	if err != nil {
		return server.SessionView{}, nil, err
	}
	out := make([]server.MessageView, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, server.MessageView{
			ID:         m.ID,
			Epoch:      m.Epoch,
			Role:       m.Role,
			SenderID:   m.SenderID,
			SenderName: m.SenderName,
			Content:    m.Content,
			Compacted:  m.Compacted,
			CreatedAt:  m.CreatedAt,
		})
	}
	return a.sessionView(s), out, nil
}

// ResetSession implements server.SessionAdmin.
func (a *App) ResetSession(ctx context.Context, id string) (server.SessionView, error) {
	s, err := a.sessions.GetByID(ctx, id)
	if err != nil {
		return server.SessionView{}, mapSessionErr(err)
	}
	key := s.Key()
	updated, err := a.sessions.ResetEpoch(ctx, key)
	if err != nil {
		return server.SessionView{}, mapSessionErr(err)
	}
	if a.mw.history != nil {
		a.mw.history.Reset(key.String())
	}
	a.publishSessionEvent(s.ChannelID, s.ID, "reset")
	return a.sessionView(updated), nil
}

// StopSession implements server.SessionAdmin.
func (a *App) StopSession(ctx context.Context, id string) (bool, error) {
	s, err := a.sessions.GetByID(ctx, id)
	if err != nil {
		return false, mapSessionErr(err)
	}
	if a.runtime == nil {
		return false, nil
	}
	stopped := a.runtime.Stop(s.ID)
	if stopped {
		a.publishSessionEvent(s.ChannelID, s.ID, "stopped")
	}
	return stopped, nil
}

// DeleteSession removes a session, its transcript and in-memory cache. An
// in-flight run is stopped first; if the queue does not drain shortly the
// delete is rejected with a conflict instead of racing transcript writes.
func (a *App) DeleteSession(ctx context.Context, id string) error {
	s, err := a.sessions.GetByID(ctx, id)
	if err != nil {
		return mapSessionErr(err)
	}
	if a.runtime != nil {
		a.runtime.Stop(s.ID)
	}
	if a.sessions.QueueStatus(s.ID).Busy() {
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := a.sessions.SubmitWait(waitCtx, s.ID, func(context.Context) error { return nil })
		cancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, session.ErrQueueFull) {
				return server.NewConflict("会话仍在处理中，请稍后重试")
			}
			return err
		}
	}
	if a.mw.history != nil {
		a.mw.history.Reset(s.Key().String())
	}
	if err := a.sessions.Delete(ctx, s.ID); err != nil {
		return mapSessionErr(err)
	}
	a.publishSessionEvent(s.ChannelID, s.ID, "deleted")
	return nil
}

// personaPathsForAdmin returns the persona file set for a bot; bot files fall
// back to global defaults for reading and previewing, but writes always target
// the bot's own directory.
func (a *App) personaPathsForAdmin(channelID string) personaPaths {
	if channelID == "" || !config.ValidChannelID(channelID) {
		return a.personaFiles
	}
	root := filepath.Join(a.botRoot(channelID), "persona")
	return personaPaths{
		direct:        filepath.Join(root, personaPathDirect),
		group:         filepath.Join(root, personaPathGroup),
		lessons:       filepath.Join(root, "lessons"),
		worldbook:     filepath.Join(root, "worldbook"),
		stickerLevels: filepath.Join(root, personaPathStickerLevels),
	}
}

func (a *App) resolvePersonaPath(channelID, path string) (kind, full string, err error) {
	paths := a.personaPathsForAdmin(channelID)
	if path == "" || strings.TrimSpace(path) != path || strings.ContainsAny(path, "\\\x00") {
		return "", "", server.NewBadRequest("invalid persona file path")
	}
	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return "", "", server.NewBadRequest("invalid persona file path")
		}
	}
	switch path {
	case personaPathDirect:
		if paths.direct == "" {
			return "", "", server.NewBadRequest("persona direct file is not configured")
		}
		return "direct", paths.direct, nil
	case personaPathGroup:
		if paths.group == "" {
			return "", "", server.NewBadRequest("persona group file is not configured")
		}
		return "group", paths.group, nil
	case personaPathStickerLevels:
		if paths.stickerLevels == "" {
			return "", "", server.NewBadRequest("persona sticker-levels file is not configured")
		}
		return "sticker_levels", paths.stickerLevels, nil
	}
	for _, sub := range []struct {
		prefix string
		kind   string
		dir    string
		label  string
	}{
		{"lessons/", "lessons", paths.lessons, "lesson"},
		{"worldbook/", "worldbook", paths.worldbook, "worldbook"},
	} {
		if !strings.HasPrefix(path, sub.prefix) {
			continue
		}
		name := strings.TrimPrefix(path, sub.prefix)
		if name == "" || len(name) > 120 || name == "." || name == ".." ||
			strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\:") ||
			!strings.HasSuffix(strings.ToLower(name), ".md") || len(name) <= 3 {
			return "", "", server.NewBadRequest("invalid " + sub.label + " file name")
		}
		if sub.dir == "" {
			return "", "", server.NewBadRequest("persona " + sub.kind + " dir is not configured")
		}
		return sub.kind, filepath.Join(sub.dir, name), nil
	}
	return "", "", server.NewBadRequest("unsupported persona file path")
}

func statPersonaFile(full string) (exists bool, size int64, updated *time.Time) {
	if full == "" {
		return false, 0, nil
	}
	info, err := os.Stat(full)
	if err != nil || !info.Mode().IsRegular() {
		return false, 0, nil
	}
	mt := info.ModTime()
	return true, info.Size(), &mt
}

// validatePersonaChannel prevents writing persona files into a directory that
// does not belong to an existing bot.
func (a *App) validatePersonaChannel(channelID string) error {
	if channelID == "" {
		return nil
	}
	for _, ch := range a.cfgMgr.Current().Config().Channels {
		if ch.ID == channelID {
			return nil
		}
	}
	return server.NewNotFound("channel not found: " + channelID)
}

// PersonaView implements server.PersonaAdmin.
func (a *App) PersonaView(ctx context.Context, channelID string) (server.PersonaView, error) {
	if err := a.validatePersonaChannel(channelID); err != nil {
		return server.PersonaView{}, err
	}
	cfg := a.cfgMgr.Current().Config()
	paths := a.personaPathsForAdmin(channelID)
	level := a.channelRules(channelID).StickerLevel
	view := server.PersonaView{
		Enabled:      cfg.Persona.Enabled,
		StickerLevel: level,
		Files:        []server.PersonaFileInfo{},
	}
	add := func(path, kind, full string) {
		ex, sz, mt := statPersonaFile(full)
		view.Files = append(view.Files, server.PersonaFileInfo{Path: path, Kind: kind, Exists: ex, Size: sz, UpdatedAt: mt})
	}
	add(personaPathDirect, "direct", paths.direct)
	add(personaPathGroup, "group", paths.group)
	add(personaPathStickerLevels, "sticker_levels", paths.stickerLevels)
	for _, sub := range []struct {
		prefix string
		kind   string
		dir    string
	}{
		{"lessons/", "lessons", paths.lessons},
		{"worldbook/", "worldbook", paths.worldbook},
	} {
		if sub.dir == "" {
			continue
		}
		entries, err := os.ReadDir(sub.dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return server.PersonaView{}, err
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".md") {
				continue
			}
			add(sub.prefix+name, sub.kind, filepath.Join(sub.dir, name))
		}
	}
	var loader persona.Loader = a.persona
	if a.personaRouter != nil {
		loader = a.personaRouter.For(channelID)
	}
	if loader != nil {
		sl, ok := loader.(persona.StickerLoader)
		if !ok {
			return server.PersonaView{}, fmt.Errorf("persona loader does not support sticker levels")
		}
		direct, err := sl.LoadWithLevel(ctx, channel.ScopeC2C, level)
		if err != nil {
			return server.PersonaView{}, err
		}
		group, err := sl.LoadWithLevel(ctx, channel.ScopeGroup, level)
		if err != nil {
			return server.PersonaView{}, err
		}
		view.Preview = server.PersonaPreview{Direct: direct.System, Group: group.System}
	}
	return view, nil
}

// ReadPersonaFile implements server.PersonaAdmin.
func (a *App) ReadPersonaFile(ctx context.Context, channelID, path string) (server.PersonaFile, error) {
	if err := a.validatePersonaChannel(channelID); err != nil {
		return server.PersonaFile{}, err
	}

	_, full, err := a.resolvePersonaPath(channelID, path)
	if err != nil {
		return server.PersonaFile{}, err
	}
	ex, sz, mt := statPersonaFile(full)
	if !ex {
		return server.PersonaFile{Path: path, Exists: false}, nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return server.PersonaFile{Path: path, Exists: false}, nil
		}
		return server.PersonaFile{}, err
	}
	return server.PersonaFile{Path: path, Content: string(data), Exists: true, Size: sz, UpdatedAt: mt}, nil
}

// WritePersonaFile implements server.PersonaAdmin.
func (a *App) WritePersonaFile(ctx context.Context, channelID, path, content string) (server.PersonaFile, error) {
	if err := a.validatePersonaChannel(channelID); err != nil {
		return server.PersonaFile{}, err
	}

	_, full, err := a.resolvePersonaPath(channelID, path)
	if err != nil {
		return server.PersonaFile{}, err
	}
	if len(content) > personaMaxBytes {
		return server.PersonaFile{}, server.NewBadRequest(fmt.Sprintf("persona file too large (max %d KB)", personaMaxBytes>>10))
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return server.PersonaFile{}, err
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return server.PersonaFile{}, err
	}
	if a.personaRouter != nil {
		a.personaRouter.ClearCache()
	}
	ex, sz, mt := statPersonaFile(full)
	return server.PersonaFile{Path: path, Content: content, Exists: ex, Size: sz, UpdatedAt: mt}, nil
}

// DeletePersonaFile implements server.PersonaAdmin.
func (a *App) DeletePersonaFile(ctx context.Context, channelID, path string) error {
	if err := a.validatePersonaChannel(channelID); err != nil {
		return err
	}

	kind, full, err := a.resolvePersonaPath(channelID, path)
	if err != nil {
		return err
	}
	if kind != "lessons" && kind != "worldbook" {
		return server.NewBadRequest("only lesson or worldbook files can be deleted")
	}
	if err := os.Remove(full); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return server.NewNotFound(kind + " file not found")
		}
		return err
	}
	if a.personaRouter != nil {
		a.personaRouter.ClearCache()
	}
	return nil
}

// MemorySearch implements server.MemoryAdmin.
func (a *App) MemorySearch(ctx context.Context, q server.MemorySearchQuery) ([]server.MemoryChunkView, error) {
	terms := memory.ExtractTerms(q.Q)
	if len(terms) == 0 {
		return []server.MemoryChunkView{}, nil
	}
	chunks, err := a.db.AdminSearchChunks(ctx, terms, storage.AdminSearchFilter{
		ChannelID: q.Channel,
		Scope:     channel.Scope(q.Scope),
		PeerID:    q.Peer,
	}, q.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]server.MemoryChunkView, 0, len(chunks))
	for _, c := range chunks {
		out = append(out, server.MemoryChunkView{
			ID:         c.ID,
			ChannelID:  c.ChannelID,
			Scope:      string(c.Scope),
			PeerID:     c.PeerID,
			SessionID:  c.SessionID,
			SeqStart:   c.SeqStart,
			SeqEnd:     c.SeqEnd,
			Kind:       c.Kind,
			Text:       c.Text,
			Status:     c.Status,
			EmbedModel: c.EmbedModel,
			Dims:       c.Dims,
			HasVector:  c.Dims > 0,
			CreatedAt:  c.CreatedAt,
		})
	}
	return out, nil
}

// MemoryStats implements server.MemoryAdmin.
func (a *App) MemoryStats(ctx context.Context) (server.MemoryStatsView, error) {
	cfg := a.cfgMgr.Current().Config()
	ec := cfg.Memory.Embedder
	model, dims := "", 0
	if ec.Type == "openai-compatible" {
		model, dims = ec.Model, ec.Dims
	}
	st, err := a.db.MemoryStats(ctx, model, dims)
	if err != nil {
		return server.MemoryStatsView{}, err
	}
	view := server.MemoryStatsView{
		Enabled:        cfg.Memory.Enabled,
		Total:          st.Total,
		Active:         st.Active,
		Archived:       st.Archived,
		Unattributed:   st.Unattributed,
		Embedded:       st.Embedded,
		PendingVectors: st.PendingVectors,
		Facts:          st.Facts,
		FactsActive:    st.FactsActive,
		Diaries:        st.Diaries,
		DiariesActive:  st.DiariesActive,
		Edges:          st.Edges,
		EdgesActive:    st.EdgesActive,
		Embedder:       server.MemoryEmbedderView{Type: ec.Type, Model: ec.Model, Dims: ec.Dims},
		Retrieval: map[string]int{
			"top_k": cfg.Memory.Retrieval.TopK,
			"rrf_k": cfg.Memory.Retrieval.RRFK,
		},
		Peers: make([]server.MemoryPeerStat, 0, len(st.Peers)),
	}
	if !st.LatestCreatedAt.IsZero() {
		t := st.LatestCreatedAt
		view.LatestAt = &t
	}
	for _, p := range st.Peers {
		item := server.MemoryPeerStat{
			ChannelID: p.ChannelID,
			Scope:     string(p.Scope),
			PeerID:    p.PeerID,
			Chunks:    p.Chunks,
			Active:    p.Active,
			Embedded:  p.Embedded,
		}
		if !p.LastAt.IsZero() {
			t := p.LastAt
			item.LastAt = &t
		}
		view.Peers = append(view.Peers, item)
	}
	return view, nil
}

// DeleteMemoryPeer implements server.MemoryAdmin.
func (a *App) DeleteMemoryPeer(ctx context.Context, peerID, mode, channelID, scope string) (int64, error) {
	peerID = strings.TrimSpace(peerID)
	if peerID == "" {
		return 0, server.NewBadRequest("peer id is required")
	}
	sc := channel.Scope(strings.TrimSpace(scope))
	switch sc {
	case "", channel.ScopeC2C, channel.ScopeGroup:
	default:
		return 0, server.NewBadRequest("invalid scope")
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "break", "archive", "delete":
	default:
		return 0, server.NewBadRequest("mode must be break, archive or delete")
	}
	if a.memoryMgr == nil {
		return 0, memory.ErrUnavailable
	}
	res, err := a.memoryMgr.Forget(ctx, strings.TrimSpace(channelID), sc, peerID, memory.ForgetMode(mode))
	if err != nil {
		if errors.Is(err, memory.ErrInvalid) {
			return 0, server.NewBadRequest(err.Error())
		}
		return 0, err
	}
	return res.Total(), nil
}

// ConsolidateMemory implements server.MemoryAdmin. An empty day consolidates
// yesterday in the service's local time.
func (a *App) ConsolidateMemory(ctx context.Context, day string) (server.MemoryConsolidateView, error) {
	if a.memoryMgr == nil {
		return server.MemoryConsolidateView{}, memory.ErrUnavailable
	}
	res, err := a.memoryMgr.Consolidate(ctx, strings.TrimSpace(day))
	if err != nil {
		if errors.Is(err, memory.ErrInvalid) {
			return server.MemoryConsolidateView{}, server.NewBadRequest("day must be YYYY-MM-DD")
		}
		if errors.Is(err, memory.ErrDisabled) {
			return server.MemoryConsolidateView{}, server.NewBadRequest("memory is disabled")
		}
		return server.MemoryConsolidateView{}, err
	}
	return server.MemoryConsolidateView{
		Day:     res.Day,
		Peers:   res.Peers,
		Diaries: res.Diaries,
		Edges:   res.Edges,
	}, nil
}

// ForgetPeer implements command.Forgetter.
func (a *App) ForgetPeer(ctx context.Context, channelID string, scope channel.Scope, peerID, mode string) (command.ForgetResult, error) {
	if a.memoryMgr == nil {
		return command.ForgetResult{}, memory.ErrUnavailable
	}
	res, err := a.memoryMgr.Forget(ctx, channelID, scope, peerID, memory.ForgetMode(mode))
	if err != nil {
		return command.ForgetResult{}, err
	}
	return command.ForgetResult{Chunks: res.Chunks, Facts: res.Facts, Diaries: res.Diaries}, nil
}

// Tools implements server.ToolAdmin.
func (a *App) Tools() []server.ToolView {
	if a.tools == nil {
		return nil
	}
	all := a.tools.All()
	out := make([]server.ToolView, 0, len(all))
	for _, t := range all {
		tv := server.ToolView{
			Name:        t.Name(),
			Description: t.Description(),
			MinTier:     t.MinTier().String(),
			Scopes:      append([]string{}, t.Scopes()...),
		}
		if sourced, ok := t.(interface{ ToolSource() (string, string) }); ok {
			tv.Source, tv.Extension = sourced.ToolSource()
		}
		out = append(out, tv)
	}
	return out
}
