package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"peanuts/internal/server"
)

type fakeAdmin struct {
	caughtAll    bool
	settingsReq  server.SettingsUpdate
	settingsErr  error
	channelPatch server.ChannelPatch
	channelID    string
	channelErr   error
	msgLimit     int
	personaPath  string
	personaPathW string
	memoryQuery  server.MemorySearchQuery
	peerDelete   [4]string
	tools        []server.ToolView
}

func (f *fakeAdmin) Config() server.ConfigView {
	return server.ConfigView{
		Config:   map[string]any{"server": map[string]any{"admin_token": "****"}},
		Sources:  map[string]string{"server.admin_token": "file"},
		Dynamic:  []string{"rules.sticker_level"},
		Locked:   map[string]string{"server.admin_token": "file"},
		Warnings: []string{"w"},
	}
}

func (f *fakeAdmin) Rules() server.RulesView {
	return server.RulesView{
		Rules:    map[string]any{"sticker_level": "normal"},
		Channels: []server.RulesChannelView{{Index: 0, ID: "qq-main", Enabled: true, Owners: []string{"o"}, Access: map[string]any{}, Sources: map[string]string{}, Locked: map[string]string{}}},
		Sources:  map[string]string{},
		Dynamic:  []string{},
		Locked:   map[string]string{},
	}
}

func (f *fakeAdmin) UpdateSettings(_ context.Context, req server.SettingsUpdate) (server.ConfigView, error) {
	f.settingsReq = req
	if f.settingsErr != nil {
		return server.ConfigView{}, f.settingsErr
	}
	return f.Config(), nil
}

func (f *fakeAdmin) Channels() server.ChannelsView { return server.ChannelsView{} }

func (f *fakeAdmin) PatchChannel(_ context.Context, id string, patch server.ChannelPatch) (server.ChannelView, error) {
	f.channelID = id
	f.channelPatch = patch
	if f.channelErr != nil {
		return server.ChannelView{}, f.channelErr
	}
	return server.ChannelView{Index: 0, ID: id, Kind: "qqofficial", Enabled: true, Bound: true, State: "connected", Runtime: true, Config: map[string]any{}, Sources: map[string]string{}, Locked: map[string]string{}}, nil
}

func (f *fakeAdmin) RestartChannel(_ context.Context, id string) error {
	f.channelID = id
	return f.channelErr
}

func (f *fakeAdmin) ListSessions(context.Context) ([]server.SessionView, error) {
	return nil, nil
}

func (f *fakeAdmin) SessionMessages(_ context.Context, id string, limit int) (server.SessionView, []server.MessageView, error) {
	f.channelID = id
	f.msgLimit = limit
	return server.SessionView{ID: id}, nil, nil
}

func (f *fakeAdmin) ResetSession(_ context.Context, id string) (server.SessionView, error) {
	return server.SessionView{ID: id, Epoch: 1}, nil
}

func (f *fakeAdmin) StopSession(_ context.Context, id string) (bool, error) {
	f.channelID = id
	return true, nil
}

func (f *fakeAdmin) PersonaView(context.Context) (server.PersonaView, error) {
	return server.PersonaView{Enabled: true, StickerLevel: "normal"}, nil
}

func (f *fakeAdmin) ReadPersonaFile(_ context.Context, path string) (server.PersonaFile, error) {
	f.personaPath = path
	if path == "bad.md" {
		return server.PersonaFile{}, server.NewBadRequest("unsupported persona file path")
	}
	return server.PersonaFile{Path: path, Content: "hello", Exists: true}, nil
}

func (f *fakeAdmin) WritePersonaFile(_ context.Context, path, content string) (server.PersonaFile, error) {
	f.personaPathW = path
	return server.PersonaFile{Path: path, Content: content, Exists: true, Size: int64(len(content))}, nil
}

func (f *fakeAdmin) DeletePersonaFile(_ context.Context, path string) error {
	f.personaPath = path
	if path == "missing.md" {
		return server.NewNotFound("lesson file not found")
	}
	return nil
}

func (f *fakeAdmin) MemorySearch(_ context.Context, q server.MemorySearchQuery) ([]server.MemoryChunkView, error) {
	f.memoryQuery = q
	return []server.MemoryChunkView{{ID: 1, Text: "hit"}}, nil
}

func (f *fakeAdmin) MemoryStats(context.Context) (server.MemoryStatsView, error) {
	return server.MemoryStatsView{Enabled: true}, nil
}

func (f *fakeAdmin) DeleteMemoryPeer(_ context.Context, peerID, mode, channelID, scope string) (int64, error) {
	f.peerDelete = [4]string{peerID, mode, channelID, scope}
	return 2, nil
}

func (f *fakeAdmin) Tools() []server.ToolView { return f.tools }

func adminServer(t *testing.T, admin *fakeAdmin) http.Handler {
	t.Helper()
	return newTestServer(t, func(o *server.Options) {
		o.ConfigAdmin = admin
		o.ChannelAdmin = admin
		o.SessionAdmin = admin
		o.PersonaAdmin = admin
		o.MemoryAdmin = admin
		o.ToolAdmin = admin
	}).Handler()
}

func TestAdminRoutesRequireAuthAndReturn501WhenUnavailable(t *testing.T) {
	h := newTestServer(t, nil).Handler()
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/config"},
		{http.MethodPatch, "/api/v1/settings"},
		{http.MethodGet, "/api/v1/rules"},
		{http.MethodGet, "/api/v1/channels"},
		{http.MethodPatch, "/api/v1/channels/qq-main"},
		{http.MethodPost, "/api/v1/channels/qq-main/restart"},
		{http.MethodGet, "/api/v1/sessions"},
		{http.MethodGet, "/api/v1/sessions/s1/messages"},
		{http.MethodPost, "/api/v1/sessions/s1/reset"},
		{http.MethodPost, "/api/v1/sessions/s1/stop"},
		{http.MethodGet, "/api/v1/persona"},
		{http.MethodGet, "/api/v1/persona/file?path=direct.md"},
		{http.MethodPut, "/api/v1/persona"},
		{http.MethodDelete, "/api/v1/persona/file?path=lessons/x.md"},
		{http.MethodGet, "/api/v1/memory/search?q=x"},
		{http.MethodGet, "/api/v1/memory/stats"},
		{http.MethodDelete, "/api/v1/memory/peer/u1"},
		{http.MethodGet, "/api/v1/tools"},
	}
	for _, rt := range routes {
		rec := doJSON(t, h, rt.method, rt.path, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s no token = %d, want 401", rt.method, rt.path, rec.Code)
		}
		rec = doJSON(t, h, rt.method, rt.path, testToken, nil)
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s %s without impl = %d, want 501", rt.method, rt.path, rec.Code)
		}
	}
}

func TestAdminConfigAndSettings(t *testing.T) {
	admin := &fakeAdmin{}
	h := adminServer(t, admin)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/config", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET config = %d %s", rec.Code, rec.Body.String())
	}
	var view server.ConfigView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if view.Config["server"].(map[string]any)["admin_token"] != "****" || len(view.Dynamic) != 1 || view.Locked["server.admin_token"] != "file" {
		t.Errorf("config view = %+v", view)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/config", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET config again = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/rules", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"qq-main"`) {
		t.Fatalf("GET rules = %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPatch, "/api/v1/settings", testToken, map[string]any{
		"set":   map[string]any{"rules.sticker_level": "active"},
		"unset": []string{"memory.enabled"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH settings = %d %s", rec.Code, rec.Body.String())
	}
	if string(admin.settingsReq.Set["rules.sticker_level"]) != `"active"` || len(admin.settingsReq.Unset) != 1 {
		t.Errorf("settings req = %+v", admin.settingsReq)
	}

	// Error mapping: locked config -> 400 with locked_by/key.
	admin.settingsErr = server.NewLockedError("channels.0.app_id", "file", "locked")
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/settings", testToken, map[string]any{
		"set": map[string]any{"channels.0.app_id": "2"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("locked status = %d", rec.Code)
	}
	var errBody map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
	if errBody["locked_by"] != "file" || errBody["key"] != "channels.0.app_id" {
		t.Errorf("locked body = %v", errBody)
	}

	// Generic errors must not leak details.
	admin.settingsErr = errors.New("secret internal details")
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/settings", testToken, map[string]any{
		"set": map[string]any{"rules.sticker_level": "active"},
	})
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret internal") {
		t.Fatalf("generic error = %d %s", rec.Code, rec.Body.String())
	}

	for _, tc := range []struct {
		name string
		body any
	}{
		{"empty body", ""},
		{"invalid json", "{"},
		{"trailing data", `{"set":{}} {}`},
	} {
		rec = doJSON(t, h, http.MethodPatch, "/api/v1/settings", testToken, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", tc.name, rec.Code)
		}
	}
}

func TestAdminChannelsPatchAndRestart(t *testing.T) {
	admin := &fakeAdmin{}
	h := adminServer(t, admin)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/channels", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"channels":[]`) {
		t.Fatalf("GET channels = %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPatch, "/api/v1/channels/qq-main", testToken, map[string]any{
		"enabled":          false,
		"owners":           []string{"o1", "o2"},
		"text_chunk_limit": 2000,
		"access":           map[string]any{"group_mode": "deny"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH channel = %d %s", rec.Code, rec.Body.String())
	}
	if admin.channelID != "qq-main" || admin.channelPatch.Enabled == nil || *admin.channelPatch.Enabled {
		t.Errorf("channel patch = %+v", admin.channelPatch)
	}
	if admin.channelPatch.Access == nil || *admin.channelPatch.Access.GroupMode != "deny" {
		t.Errorf("access patch = %+v", admin.channelPatch.Access)
	}

	rec = doJSON(t, h, http.MethodPatch, "/api/v1/channels/qq-main", testToken, map[string]any{"bogus": 1})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field = %d, want 400", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/channels/qq-main/restart", testToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("restart = %d %s", rec.Code, rec.Body.String())
	}
	admin.channelErr = server.NewConflict("unbound")
	rec = doJSON(t, h, http.MethodPost, "/api/v1/channels/qq-main/restart", testToken, "")
	if rec.Code != http.StatusConflict {
		t.Errorf("restart conflict = %d, want 409", rec.Code)
	}
	admin.channelErr = nil
	admin.channelID = ""
	rec = doJSON(t, h, http.MethodPost, "/api/v1/channels/qq-main/restart", testToken, "")
	if admin.channelID != "qq-main" {
		t.Errorf("restart id = %q", admin.channelID)
	}
}

func TestAdminSessionsPersonaMemoryTools(t *testing.T) {
	admin := &fakeAdmin{tools: []server.ToolView{
		{Name: "zeta", MinTier: "member", Scopes: nil},
		{Name: "alpha", MinTier: "owner", Scopes: []string{"both"}},
	}}
	h := adminServer(t, admin)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/sessions", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sessions":[]`) {
		t.Fatalf("sessions = %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/sessions/s1/messages", testToken, nil)
	if rec.Code != http.StatusOK || admin.msgLimit != 200 {
		t.Errorf("messages = %d limit=%d", rec.Code, admin.msgLimit)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/sessions/s1/messages?limit=5000", testToken, nil)
	if rec.Code != http.StatusOK || admin.msgLimit != 1000 {
		t.Errorf("messages clamp = %d limit=%d", rec.Code, admin.msgLimit)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/sessions/s1/messages?limit=-1", testToken, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid limit = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/sessions/s1/reset", testToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"epoch":1`) {
		t.Errorf("reset = %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/sessions/s1/stop", testToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"stopped":true`) {
		t.Errorf("stop = %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/persona", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"files":[]`) {
		t.Fatalf("persona view = %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/persona/file", testToken, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("persona read no path = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/persona/file?path=direct.md", testToken, nil)
	if rec.Code != http.StatusOK || admin.personaPath != "direct.md" {
		t.Errorf("persona read = %d path=%q", rec.Code, admin.personaPath)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/persona/file?path=bad.md", testToken, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("persona bad path = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPut, "/api/v1/persona", testToken, map[string]any{
		"path": "direct.md", "content": "hi",
	})
	if rec.Code != http.StatusOK || admin.personaPathW != "direct.md" {
		t.Errorf("persona write = %d path=%q", rec.Code, admin.personaPathW)
	}
	rec = doJSON(t, h, http.MethodPut, "/api/v1/persona", testToken, map[string]any{
		"path": "direct.md", "content": "hi", "extra": true,
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("persona write strict = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/persona/file?path=missing.md", testToken, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("persona delete missing = %d", rec.Code)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/memory/search", testToken, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("memory search no q = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/memory/search?q="+strings.Repeat("长", 201), testToken, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("memory search long q = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/memory/search?q=草莓&peer=u1&channel=qq-main&scope=c2c&limit=999", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("memory search = %d %s", rec.Code, rec.Body.String())
	}
	if admin.memoryQuery.Limit != 100 || admin.memoryQuery.Peer != "u1" || admin.memoryQuery.Scope != "c2c" || admin.memoryQuery.Channel != "qq-main" {
		t.Errorf("memory query = %+v", admin.memoryQuery)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/memory/stats", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"peers":[]`) {
		t.Errorf("memory stats = %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/memory/peer/u1?scope=group&channel=qq-main", testToken, nil)
	if rec.Code != http.StatusOK || admin.peerDelete != [4]string{"u1", "archive", "qq-main", "group"} {
		t.Errorf("peer delete = %d %v", rec.Code, admin.peerDelete)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/memory/peer/u1?mode=nuke", testToken, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("peer delete bad mode = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/memory/peer/u1?scope=bad", testToken, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("peer delete bad scope = %d", rec.Code)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/tools", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tools = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Index(body, `"alpha"`) > strings.Index(body, `"zeta"`) {
		t.Errorf("tools not sorted: %s", body)
	}
	if !strings.Contains(body, `"scopes":[]`) {
		t.Errorf("nil scopes not normalized: %s", body)
	}
}
