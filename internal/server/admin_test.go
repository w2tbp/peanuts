package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"peanuts/internal/server"
)

type fakeAdmin struct {
	caughtAll        bool
	settingsReq      server.SettingsUpdate
	settingsErr      error
	channelPatch     server.ChannelPatch
	channelID        string
	channelErr       error
	msgLimit         int
	personaPath      string
	personaPathW     string
	memoryQuery      server.MemorySearchQuery
	peerDelete       [4]string
	consolidate      string
	tools            []server.ToolView
	uploadReq        server.StickerUpload
	tagsUpdate       server.StickerTagsUpdate
	stickerDel       [2]string
	mediaRemoved     []int64
	mediaClean       server.MediaCleanupView
	usageDays        int
	jobID            string
	jobInput         server.JobInput
	jobDelete        string
	jobRun           server.JobRunView
	jobErr           error
	sessionDeleteID  string
	sessionDeleteErr error

	extName  string
	extReq   server.ExtensionRequest
	extPatch server.ExtensionToolPatch
	extAct   string
	extErr   error

	backupName    string
	backupList    []server.BackupInfo
	backupCreate  server.BackupInfo
	backupZip     []byte
	backupUpload  []byte
	backupRestore server.BackupRestoreResult
	backupErr     error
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

func (f *fakeAdmin) DeleteSession(_ context.Context, id string) error {
	f.sessionDeleteID = id
	return f.sessionDeleteErr
}

func (f *fakeAdmin) PersonaView(context.Context, string) (server.PersonaView, error) {
	return server.PersonaView{Enabled: true, StickerLevel: "normal"}, nil
}

func (f *fakeAdmin) ReadPersonaFile(_ context.Context, _, path string) (server.PersonaFile, error) {
	f.personaPath = path
	if path == "bad.md" {
		return server.PersonaFile{}, server.NewBadRequest("unsupported persona file path")
	}
	return server.PersonaFile{Path: path, Content: "hello", Exists: true}, nil
}

func (f *fakeAdmin) WritePersonaFile(_ context.Context, _, path, content string) (server.PersonaFile, error) {
	f.personaPathW = path
	return server.PersonaFile{Path: path, Content: content, Exists: true, Size: int64(len(content))}, nil
}

func (f *fakeAdmin) DeletePersonaFile(_ context.Context, _, path string) error {
	f.personaPath = path
	if path == "missing.md" {
		return server.NewNotFound("lesson file not found")
	}
	return nil
}

func (f *fakeAdmin) CreateChannel(_ context.Context, req server.ChannelCreate) (server.ChannelView, error) {
	return server.ChannelView{ID: req.ID, Deletable: true}, nil
}

func (f *fakeAdmin) DeleteChannel(_ context.Context, id string) error {
	if id == "missing" {
		return server.NewNotFound("channel not found")
	}
	return nil
}

func (f *fakeAdmin) MemorySearch(_ context.Context, q server.MemorySearchQuery) ([]server.MemoryChunkView, error) {
	f.memoryQuery = q
	return []server.MemoryChunkView{{ID: 1, Text: "hit"}}, nil
}

func (f *fakeAdmin) MemoryStats(context.Context) (server.MemoryStatsView, error) {
	return server.MemoryStatsView{Enabled: true, Facts: 3, FactsActive: 2}, nil
}

func (f *fakeAdmin) DeleteMemoryPeer(_ context.Context, peerID, mode, channelID, scope string) (int64, error) {
	f.peerDelete = [4]string{peerID, mode, channelID, scope}
	return 2, nil
}

func (f *fakeAdmin) ConsolidateMemory(_ context.Context, day string) (server.MemoryConsolidateView, error) {
	f.consolidate = day
	if day == "" {
		day = "2026-06-01"
	}
	return server.MemoryConsolidateView{Day: day, Peers: 2, Diaries: 1, Edges: 3}, nil
}

func (f *fakeAdmin) Tools() []server.ToolView { return f.tools }

func (f *fakeAdmin) Stickers(context.Context) (server.StickerView, error) {
	return server.StickerView{Level: "normal", LevelSource: "default", Levels: []string{"off", "quiet", "normal", "active"}}, nil
}

func (f *fakeAdmin) UploadSticker(_ context.Context, in server.StickerUpload) (server.StickerItemView, error) {
	f.uploadReq = in
	if in.Filename == "empty.png" {
		return server.StickerItemView{}, server.NewBadRequest("梗图参数无效：文件为空")
	}
	return server.StickerItemView{Index: 1, Category: in.Category, File: in.Filename, Tags: in.Tags, ExplicitTags: in.Tags, Size: int64(len(in.Data))}, nil
}

func (f *fakeAdmin) UpdateStickerTags(_ context.Context, category, file string, tags []string) (server.StickerItemView, error) {
	f.tagsUpdate = server.StickerTagsUpdate{Category: category, File: file, Tags: tags}
	if file == "missing.png" {
		return server.StickerItemView{}, server.NewNotFound("not found")
	}
	return server.StickerItemView{Index: 1, Category: category, File: file, ExplicitTags: tags, Tags: tags}, nil
}

func (f *fakeAdmin) DeleteSticker(_ context.Context, category, file string) error {
	f.stickerDel = [2]string{category, file}
	if file == "missing.png" {
		return server.NewNotFound("not found")
	}
	return nil
}

func (f *fakeAdmin) ReadSticker(_ context.Context, category, file string) ([]byte, string, error) {
	if file == "大笑.png" {
		return []byte("PNGDATA"), "image/png", nil
	}
	return nil, "", server.NewNotFound("not found")
}

func (f *fakeAdmin) MediaView(context.Context) (server.MediaView, error) {
	return server.MediaView{
		Enabled: true, MaxMB: 200, TTLHours: 24, DailyLimit: 200,
		Usage: server.MediaUsageView{TotalFiles: 1, TotalBytes: 5},
	}, nil
}

func (f *fakeAdmin) RemoveMedia(_ context.Context, id int64) (bool, error) {
	f.mediaRemoved = append(f.mediaRemoved, id)
	if id == 999 {
		return false, nil
	}
	return true, nil
}

func (f *fakeAdmin) CleanupMedia(context.Context) (server.MediaCleanupView, error) {
	return f.mediaClean, nil
}

func (f *fakeAdmin) UsageTrend(_ context.Context, days int) (server.UsageView, error) {
	f.usageDays = days
	return server.UsageView{
		Days:   days,
		From:   "2026-03-01",
		To:     "2026-03-07",
		Totals: server.UsageTotalsView{Turns: 3, InputTokens: 100, OutputTokens: 20},
	}, nil
}

func (f *fakeAdmin) ListJobs(context.Context) ([]server.JobView, error) {
	return []server.JobView{{
		ID:      "job-1",
		Kind:    "cleanup",
		Spec:    server.JobSpecView{Trigger: "cron", Cron: "0 4 * * *"},
		Enabled: true,
	}}, nil
}

func (f *fakeAdmin) CreateJob(_ context.Context, in server.JobInput) (server.JobView, error) {
	f.jobInput = in
	if f.jobErr != nil {
		return server.JobView{}, f.jobErr
	}
	v := server.JobView{ID: "job-new", Kind: in.Kind, Enabled: in.Enabled == nil || *in.Enabled}
	if in.Spec != nil {
		v.Spec = *in.Spec
	}
	return v, nil
}

func (f *fakeAdmin) UpdateJob(_ context.Context, id string, in server.JobInput) (server.JobView, error) {
	f.jobID = id
	f.jobInput = in
	if f.jobErr != nil {
		return server.JobView{}, f.jobErr
	}
	v := server.JobView{ID: id, Kind: "cleanup", Spec: server.JobSpecView{Trigger: "interval", Every: "1h"}, Enabled: false}
	if in.Enabled != nil {
		v.Enabled = *in.Enabled
	}
	return v, nil
}

func (f *fakeAdmin) DeleteJob(_ context.Context, id string) error {
	f.jobDelete = id
	return f.jobErr
}

func (f *fakeAdmin) RunJob(_ context.Context, id string) (server.JobRunView, error) {
	f.jobID = id
	if f.jobErr != nil {
		return server.JobRunView{}, f.jobErr
	}
	if f.jobRun.JobID == "" {
		return server.JobRunView{JobID: id, Kind: "cleanup", Summary: "done"}, nil
	}
	return f.jobRun, nil
}

func (f *fakeAdmin) Extensions(context.Context) ([]server.ExtensionView, error) {
	if f.extErr != nil {
		return nil, f.extErr
	}
	return []server.ExtensionView{{
		Name: "helper", Transport: "stdio", Enabled: true, Status: "ready",
		Tools:     []server.ExtensionToolView{{Name: "mcp_helper_echo", Tool: "echo"}},
		CreatedAt: time.Unix(1700000000, 0), UpdatedAt: time.Unix(1700000060, 0),
	}}, nil
}

func (f *fakeAdmin) extView(name, status string) server.ExtensionView {
	return server.ExtensionView{Name: name, Transport: "stdio", Enabled: status == "ready", Status: status}
}

func (f *fakeAdmin) InstallExtension(_ context.Context, req server.ExtensionRequest) (server.ExtensionView, error) {
	f.extReq = req
	if f.extErr != nil {
		return server.ExtensionView{}, f.extErr
	}
	status := "disabled"
	if req.Enabled != nil && *req.Enabled {
		status = "ready"
	}
	return f.extView(req.Name, status), nil
}

func (f *fakeAdmin) UpdateExtension(_ context.Context, name string, req server.ExtensionRequest) (server.ExtensionView, error) {
	f.extName = name
	f.extReq = req
	if f.extErr != nil {
		return server.ExtensionView{}, f.extErr
	}
	return f.extView(name, "stopped"), nil
}

func (f *fakeAdmin) UninstallExtension(_ context.Context, name string) error {
	f.extName = name
	return f.extErr
}

func (f *fakeAdmin) EnableExtension(_ context.Context, name string) (server.ExtensionView, error) {
	f.extName, f.extAct = name, "enable"
	if f.extErr != nil {
		return server.ExtensionView{}, f.extErr
	}
	return f.extView(name, "ready"), nil
}

func (f *fakeAdmin) DisableExtension(_ context.Context, name string) (server.ExtensionView, error) {
	f.extName, f.extAct = name, "disable"
	if f.extErr != nil {
		return server.ExtensionView{}, f.extErr
	}
	return f.extView(name, "disabled"), nil
}

func (f *fakeAdmin) ReloadExtension(_ context.Context, name string) (server.ExtensionView, error) {
	f.extName, f.extAct = name, "reload"
	if f.extErr != nil {
		return server.ExtensionView{}, f.extErr
	}
	return f.extView(name, "ready"), nil
}

func (f *fakeAdmin) UpdateExtensionTool(_ context.Context, name string, patch server.ExtensionToolPatch) (server.ExtensionView, error) {
	f.extName = name
	f.extPatch = patch
	if f.extErr != nil {
		return server.ExtensionView{}, f.extErr
	}
	return server.ExtensionView{
		Name: "helper", Transport: "stdio", Enabled: true, Status: "ready",
		Tools: []server.ExtensionToolView{{Name: name, Tool: "echo", MinTier: "member", Scopes: []string{"group"}, Enabled: true}},
	}, nil
}

func (f *fakeAdmin) ListBackups(context.Context) ([]server.BackupInfo, error) {
	if f.backupErr != nil {
		return nil, f.backupErr
	}
	return f.backupList, nil
}

func (f *fakeAdmin) CreateBackup(context.Context) (server.BackupInfo, error) {
	if f.backupErr != nil {
		return server.BackupInfo{}, f.backupErr
	}
	if f.backupCreate.Name == "" {
		return server.BackupInfo{Name: "backup-1.zip", Size: 10, CreatedAt: time.Unix(1700000000, 0).UTC(), Files: 2, DatabaseBytes: 5}, nil
	}
	return f.backupCreate, nil
}

func (f *fakeAdmin) OpenBackup(_ context.Context, name string) (io.ReadCloser, server.BackupInfo, error) {
	f.backupName = name
	if f.backupErr != nil {
		return nil, server.BackupInfo{}, f.backupErr
	}
	body := f.backupZip
	if body == nil {
		body = []byte("PK-fake-backup")
	}
	return io.NopCloser(bytes.NewReader(body)), server.BackupInfo{Name: name, Size: int64(len(body))}, nil
}

func (f *fakeAdmin) DeleteBackup(_ context.Context, name string) error {
	f.backupName = name
	return f.backupErr
}

func (f *fakeAdmin) RestoreBackup(_ context.Context, name string) (server.BackupRestoreResult, error) {
	f.backupName = name
	if f.backupErr != nil {
		return server.BackupRestoreResult{}, f.backupErr
	}
	if f.backupRestore.RestoredAt.IsZero() {
		return server.BackupRestoreResult{RestoredAt: time.Unix(1700000000, 0).UTC(), Source: name, PreRestoreBackup: "pre-restore.zip", Files: 1, DatabaseBytes: 5, RestartRequired: true, Message: "ok"}, nil
	}
	return f.backupRestore, nil
}

func (f *fakeAdmin) RestoreBackupUpload(_ context.Context, r io.Reader) (server.BackupRestoreResult, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return server.BackupRestoreResult{}, err
	}
	f.backupUpload = data
	if f.backupErr != nil {
		return server.BackupRestoreResult{}, f.backupErr
	}
	if f.backupRestore.RestoredAt.IsZero() {
		return server.BackupRestoreResult{RestoredAt: time.Unix(1700000000, 0).UTC(), Source: "upload", PreRestoreBackup: "pre-restore.zip", Files: 1, DatabaseBytes: 5, RestartRequired: true, Message: "ok"}, nil
	}
	res := f.backupRestore
	res.Source = "upload"
	return res, nil
}

func adminServer(t *testing.T, admin *fakeAdmin) http.Handler {
	t.Helper()
	return newTestServer(t, func(o *server.Options) {
		o.ConfigAdmin = admin
		o.ChannelAdmin = admin
		o.SessionAdmin = admin
		o.PersonaAdmin = admin
		o.MemoryAdmin = admin
		o.ToolAdmin = admin
		o.StickerAdmin = admin
		o.MediaAdmin = admin
		o.UsageAdmin = admin
		o.JobAdmin = admin
		o.ExtensionAdmin = admin
		o.BackupAdmin = admin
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
		{http.MethodDelete, "/api/v1/sessions/s1"},
		{http.MethodGet, "/api/v1/persona"},
		{http.MethodGet, "/api/v1/persona/file?path=direct.md"},
		{http.MethodPut, "/api/v1/persona"},
		{http.MethodDelete, "/api/v1/persona/file?path=lessons/x.md"},
		{http.MethodGet, "/api/v1/memory/search?q=x"},
		{http.MethodGet, "/api/v1/memory/stats"},
		{http.MethodPost, "/api/v1/memory/consolidate"},
		{http.MethodDelete, "/api/v1/memory/peer/u1"},
		{http.MethodGet, "/api/v1/tools"},
		{http.MethodPut, "/api/v1/tools/mcp_helper_echo"},
		{http.MethodGet, "/api/v1/extensions"},
		{http.MethodPost, "/api/v1/extensions"},
		{http.MethodPut, "/api/v1/extensions/helper"},
		{http.MethodDelete, "/api/v1/extensions/helper"},
		{http.MethodPost, "/api/v1/extensions/helper/enable"},
		{http.MethodPost, "/api/v1/extensions/helper/disable"},
		{http.MethodPost, "/api/v1/extensions/helper/reload"},
		{http.MethodGet, "/api/v1/stickers"},
		{http.MethodPost, "/api/v1/stickers/upload"},
		{http.MethodGet, "/api/v1/stickers/file?category=cat&file=x.png"},
		{http.MethodPut, "/api/v1/stickers/tags"},
		{http.MethodDelete, "/api/v1/stickers?category=cat&file=x.png"},
		{http.MethodGet, "/api/v1/media"},
		{http.MethodPost, "/api/v1/media/cleanup"},
		{http.MethodDelete, "/api/v1/media/1"},
		{http.MethodGet, "/api/v1/usage"},
		{http.MethodGet, "/api/v1/jobs"},
		{http.MethodPost, "/api/v1/jobs"},
		{http.MethodPatch, "/api/v1/jobs/job-1"},
		{http.MethodDelete, "/api/v1/jobs/job-1"},
		{http.MethodPost, "/api/v1/jobs/job-1/run"},
		{http.MethodGet, "/api/v1/backups"},
		{http.MethodPost, "/api/v1/backups"},
		{http.MethodGet, "/api/v1/backups/backup-1.zip/download"},
		{http.MethodDelete, "/api/v1/backups/backup-1.zip"},
		{http.MethodPost, "/api/v1/backups/restore"},
		{http.MethodPost, "/api/v1/backups/backup-1.zip/restore"},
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
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/sessions/s1", testToken, nil)
	if rec.Code != http.StatusOK || admin.sessionDeleteID != "s1" || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("delete = %d id=%q %s", rec.Code, admin.sessionDeleteID, rec.Body.String())
	}
	admin.sessionDeleteErr = server.NewNotFound("session not found")
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/sessions/nope", testToken, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("delete not found = %d %s", rec.Code, rec.Body.String())
	}
	admin.sessionDeleteErr = nil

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
	if !strings.Contains(rec.Body.String(), `"facts":3`) || !strings.Contains(rec.Body.String(), `"facts_active":2`) {
		t.Errorf("memory stats missing fact counts: %s", rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/memory/consolidate", testToken, map[string]string{"day": "2026-06-02"})
	if rec.Code != http.StatusOK || admin.consolidate != "2026-06-02" || !strings.Contains(rec.Body.String(), `"diaries":1`) || !strings.Contains(rec.Body.String(), `"edges":3`) {
		t.Errorf("memory consolidate = %d %s day=%q", rec.Code, rec.Body.String(), admin.consolidate)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/memory/consolidate", testToken, map[string]string{})
	if rec.Code != http.StatusOK || admin.consolidate != "" {
		t.Errorf("memory consolidate default day = %d day=%q", rec.Code, admin.consolidate)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/memory/consolidate", testToken, map[string]string{"day": "2026/06/02"})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("memory consolidate bad day = %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/memory/peer/u1?scope=group&channel=qq-main", testToken, nil)
	if rec.Code != http.StatusOK || admin.peerDelete != [4]string{"u1", "archive", "qq-main", "group"} {
		t.Errorf("peer delete = %d %v", rec.Code, admin.peerDelete)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/memory/peer/u2?mode=break&scope=c2c&channel=qq-main", testToken, nil)
	if rec.Code != http.StatusOK || admin.peerDelete != [4]string{"u2", "break", "qq-main", "c2c"} {
		t.Errorf("peer break = %d %v", rec.Code, admin.peerDelete)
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

func doMultipart(t *testing.T, h http.Handler, path, token, category, tags string, data []byte, filename string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if category != "" {
		if err := mw.WriteField("category", category); err != nil {
			t.Fatalf("write category: %v", err)
		}
	}
	if tags != "" {
		if err := mw.WriteField("tags", tags); err != nil {
			t.Fatalf("write tags: %v", err)
		}
	}
	if filename != "" {
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatalf("create file field: %v", err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatalf("write file field: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAdminStickers(t *testing.T) {
	admin := &fakeAdmin{}
	h := adminServer(t, admin)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/stickers", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"stickers":[]`) || !strings.Contains(rec.Body.String(), `"categories":[]`) {
		t.Fatalf("stickers = %d %s", rec.Code, rec.Body.String())
	}

	rec = doMultipart(t, h, "/api/v1/stickers/upload", testToken, "开心", "笑死, 开心", []byte("PNGDATA"), "大笑.png")
	if rec.Code != http.StatusOK {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body.String())
	}
	if admin.uploadReq.Category != "开心" || admin.uploadReq.Filename != "大笑.png" || len(admin.uploadReq.Data) != 7 {
		t.Errorf("upload req = %+v", admin.uploadReq)
	}
	if len(admin.uploadReq.Tags) != 1 || admin.uploadReq.Tags[0] != "笑死, 开心" {
		t.Errorf("upload tags = %v", admin.uploadReq.Tags)
	}
	if rec = doMultipart(t, h, "/api/v1/stickers/upload", testToken, "", "", []byte("PNGDATA"), "大笑.png"); rec.Code != http.StatusBadRequest {
		t.Errorf("upload no category = %d", rec.Code)
	}
	if rec = doMultipart(t, h, "/api/v1/stickers/upload", testToken, "开心", "", []byte("PNGDATA"), ""); rec.Code != http.StatusBadRequest {
		t.Errorf("upload no file = %d", rec.Code)
	}
	admin.uploadReq = server.StickerUpload{}
	if rec = doMultipart(t, h, "/api/v1/stickers/upload", testToken, "开心", "", []byte("PNGDATA"), "empty.png"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "梗图参数无效") {
		t.Errorf("upload domain error = %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/stickers/file?category="+"%E5%BC%80%E5%BF%83&file="+"%E5%A4%A7%E7%AC%91.png", testToken, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "PNGDATA" {
		t.Fatalf("sticker file = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("sticker file headers = %v", rec.Header())
	}
	if rec = doJSON(t, h, http.MethodGet, "/api/v1/stickers/file?category=cat", testToken, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("sticker file missing params = %d", rec.Code)
	}
	if rec = doJSON(t, h, http.MethodGet, "/api/v1/stickers/file?category=cat&file=nope.png", testToken, nil); rec.Code != http.StatusNotFound {
		t.Errorf("sticker file not found = %d", rec.Code)
	}

	rec = doJSON(t, h, http.MethodPut, "/api/v1/stickers/tags", testToken, map[string]any{
		"category": "开心", "file": "大笑.png", "tags": []string{"爆笑"},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"explicit_tags":["爆笑"]`) {
		t.Fatalf("update tags = %d %s", rec.Code, rec.Body.String())
	}
	if admin.tagsUpdate.File != "大笑.png" || len(admin.tagsUpdate.Tags) != 1 {
		t.Errorf("tags update = %+v", admin.tagsUpdate)
	}
	if rec = doJSON(t, h, http.MethodPut, "/api/v1/stickers/tags", testToken, map[string]any{
		"category": "开心", "file": "大笑.png", "tags": []string{"x"}, "extra": 1,
	}); rec.Code != http.StatusBadRequest {
		t.Errorf("update tags strict = %d", rec.Code)
	}
	if rec = doJSON(t, h, http.MethodPut, "/api/v1/stickers/tags", testToken, map[string]any{
		"category": "开心", "file": "missing.png", "tags": []string{"x"},
	}); rec.Code != http.StatusNotFound {
		t.Errorf("update tags missing = %d", rec.Code)
	}

	rec = doJSON(t, h, http.MethodDelete, "/api/v1/stickers?category=cat&file=x.png", testToken, nil)
	if rec.Code != http.StatusOK || admin.stickerDel != [2]string{"cat", "x.png"} {
		t.Fatalf("delete sticker = %d %v", rec.Code, admin.stickerDel)
	}
	if rec = doJSON(t, h, http.MethodDelete, "/api/v1/stickers?category=cat&file=missing.png", testToken, nil); rec.Code != http.StatusNotFound {
		t.Errorf("delete missing sticker = %d", rec.Code)
	}
	if rec = doJSON(t, h, http.MethodDelete, "/api/v1/stickers?category=cat", testToken, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("delete sticker missing file = %d", rec.Code)
	}
}

func TestAdminMedia(t *testing.T) {
	admin := &fakeAdmin{mediaClean: server.MediaCleanupView{Removed: 2, FreedBytes: 1024}}
	h := adminServer(t, admin)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/media", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"entries":[]`) || !strings.Contains(rec.Body.String(), `"channels":[]`) {
		t.Fatalf("media view = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"total_bytes":5`) {
		t.Errorf("media usage missing: %s", rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/media/cleanup", testToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"removed":2`) || !strings.Contains(rec.Body.String(), `"freed_bytes":1024`) {
		t.Fatalf("media cleanup = %d %s", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		id   string
		want int
	}{
		{"abc", http.StatusBadRequest},
		{"0", http.StatusBadRequest},
		{"999", http.StatusNotFound},
		{"5", http.StatusOK},
	} {
		rec = doJSON(t, h, http.MethodDelete, "/api/v1/media/"+tc.id, testToken, nil)
		if rec.Code != tc.want {
			t.Errorf("delete media %s = %d, want %d", tc.id, rec.Code, tc.want)
		}
	}
	if len(admin.mediaRemoved) != 2 || admin.mediaRemoved[0] != 999 || admin.mediaRemoved[1] != 5 {
		t.Errorf("removed ids = %v", admin.mediaRemoved)
	}
}

func TestAdminUsage(t *testing.T) {
	admin := &fakeAdmin{}
	h := adminServer(t, admin)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/usage", testToken, nil)
	if rec.Code != http.StatusOK || admin.usageDays != 30 {
		t.Fatalf("default usage = %d days=%d body=%s", rec.Code, admin.usageDays, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"series":[]`) || !strings.Contains(rec.Body.String(), `"input_tokens":100`) {
		t.Errorf("usage body = %s", rec.Body.String())
	}
	for _, tc := range []struct {
		days string
		want int
	}{
		{"7", http.StatusOK},
		{"90", http.StatusOK},
		{"14", http.StatusBadRequest},
		{"abc", http.StatusBadRequest},
		{"0", http.StatusBadRequest},
	} {
		rec = doJSON(t, h, http.MethodGet, "/api/v1/usage?days="+tc.days, testToken, nil)
		if rec.Code != tc.want {
			t.Errorf("usage days=%s = %d, want %d", tc.days, rec.Code, tc.want)
		}
		if tc.want == http.StatusOK && admin.usageDays != map[string]int{"7": 7, "90": 90}[tc.days] {
			t.Errorf("handler passed days=%d for %s", admin.usageDays, tc.days)
		}
	}
}

func TestAdminJobs(t *testing.T) {
	admin := &fakeAdmin{}
	h := adminServer(t, admin)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/jobs", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"job-1"`) || !strings.Contains(rec.Body.String(), `"jobs":[`) {
		t.Fatalf("list jobs = %d %s", rec.Code, rec.Body.String())
	}

	body := `{"kind":"proactive","spec":{"trigger":"interval","every":"1h","target":{"channel_id":"qq-main","scope":"c2c","peer_id":"u1"},"occasion":"miss"}}`
	rec = doJSON(t, h, http.MethodPost, "/api/v1/jobs", testToken, body)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"id":"job-new"`) || !strings.Contains(rec.Body.String(), `"enabled":true`) {
		t.Fatalf("create job = %d %s", rec.Code, rec.Body.String())
	}
	if admin.jobInput.Kind != "proactive" || admin.jobInput.Spec == nil || admin.jobInput.Spec.Target == nil || admin.jobInput.Spec.Target.PeerID != "u1" {
		t.Errorf("create input = %+v", admin.jobInput)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/jobs", testToken, `{"kind":"proactive"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("create without spec = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/jobs", testToken, `{"kind":"proactive","spec":{"trigger":"interval","every":"1h"},"bogus":1}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("create unknown field = %d", rec.Code)
	}
	admin.jobErr = server.NewBadRequest("bad spec")
	rec = doJSON(t, h, http.MethodPost, "/api/v1/jobs", testToken, body)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bad spec") {
		t.Errorf("create error = %d %s", rec.Code, rec.Body.String())
	}
	admin.jobErr = nil

	rec = doJSON(t, h, http.MethodPatch, "/api/v1/jobs/job-1", testToken, `{"enabled":false}`)
	if rec.Code != http.StatusOK || admin.jobID != "job-1" || admin.jobInput.Spec != nil || admin.jobInput.Enabled == nil || *admin.jobInput.Enabled {
		t.Fatalf("patch job = %d %s input=%+v", rec.Code, rec.Body.String(), admin.jobInput)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/jobs/job-1/run", testToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"summary":"done"`) {
		t.Fatalf("run job = %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodDelete, "/api/v1/jobs/job-1", testToken, nil)
	if rec.Code != http.StatusOK || admin.jobDelete != "job-1" || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("delete job = %d %s", rec.Code, rec.Body.String())
	}

	admin.jobErr = server.NewNotFound("missing")
	rec = doJSON(t, h, http.MethodPost, "/api/v1/jobs/nope/run", testToken, "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("run missing job = %d", rec.Code)
	}
	admin.jobErr = server.NewConflict("busy")
	rec = doJSON(t, h, http.MethodPost, "/api/v1/jobs/job-1/run", testToken, "")
	if rec.Code != http.StatusConflict {
		t.Errorf("run busy job = %d", rec.Code)
	}
	admin.jobErr = nil

	admin.jobRun = server.JobRunView{JobID: "job-1", Kind: "proactive", Summary: "已发送", Error: "boom"}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/jobs/job-1/run", testToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"error":"boom"`) {
		t.Errorf("run job with error summary = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAdminExtensionsAndToolPolicy(t *testing.T) {
	admin := &fakeAdmin{}
	h := adminServer(t, admin)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/extensions", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET extensions = %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Extensions []server.ExtensionView `json:"extensions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode extensions: %v", err)
	}
	if len(list.Extensions) != 1 || list.Extensions[0].Name != "helper" || len(list.Extensions[0].Tools) != 1 {
		t.Fatalf("extensions = %+v", list.Extensions)
	}
	tool := list.Extensions[0].Tools[0]
	if tool.Scopes == nil || len(tool.Scopes) != 0 || tool.DefaultMinTier != "owner" || tool.DefaultScopes == nil || len(tool.DefaultScopes) != 1 || tool.DefaultScopes[0] != "both" {
		t.Fatalf("normalized tool view = %+v", tool)
	}

	installBody := `{"name":"helper","description":"d","transport":"stdio","command":"echo","args":["a"],"env":{"TOKEN":"****"},"config_schema":{"type":"object","properties":{"token":{"type":"string","secret":true}}},"config":{"token":"****"},"enabled":true}`
	rec = doJSON(t, h, http.MethodPost, "/api/v1/extensions", testToken, installBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST extensions = %d %s", rec.Code, rec.Body.String())
	}
	if admin.extReq.Name != "helper" || admin.extReq.Transport != "stdio" || admin.extReq.Enabled == nil || !*admin.extReq.Enabled ||
		admin.extReq.Env["TOKEN"] != "****" || len(admin.extReq.Args) != 1 || !strings.Contains(string(admin.extReq.ConfigSchema), `"token"`) {
		t.Fatalf("install req = %+v", admin.extReq)
	}
	if !strings.Contains(rec.Body.String(), `"tools":[]`) {
		t.Fatalf("install response tools not normalized: %s", rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/extensions", testToken, `{"name":"helper","transport":"stdio","bogus":1}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST unknown field = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/extensions", testToken, `{bad`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST malformed = %d", rec.Code)
	}
	admin.extErr = server.NewConflict("扩展名称已存在")
	rec = doJSON(t, h, http.MethodPost, "/api/v1/extensions", testToken, installBody)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "已存在") {
		t.Fatalf("POST duplicate = %d %s", rec.Code, rec.Body.String())
	}
	admin.extErr = nil

	rec = doJSON(t, h, http.MethodPut, "/api/v1/extensions/helper", testToken, `{"name":"helper","transport":"http","url":"https://example.com/mcp","enabled":false}`)
	if rec.Code != http.StatusOK || admin.extName != "helper" || admin.extReq.URL != "https://example.com/mcp" || admin.extReq.Enabled == nil || *admin.extReq.Enabled {
		t.Fatalf("PUT extension = %d %s name=%q req=%+v", rec.Code, rec.Body.String(), admin.extName, admin.extReq)
	}
	rec = doJSON(t, h, http.MethodPut, "/api/v1/extensions/helper", testToken, `{"transport":"http","extra":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT unknown field = %d", rec.Code)
	}

	for _, act := range []string{"enable", "disable", "reload"} {
		admin.extAct = ""
		rec = doJSON(t, h, http.MethodPost, "/api/v1/extensions/helper/"+act, testToken, "")
		if rec.Code != http.StatusOK || admin.extName != "helper" || admin.extAct != act {
			t.Fatalf("POST %s = %d %s name=%q act=%q", act, rec.Code, rec.Body.String(), admin.extName, admin.extAct)
		}
	}
	admin.extErr = server.NewNotFound("扩展不存在")
	rec = doJSON(t, h, http.MethodPost, "/api/v1/extensions/missing/enable", testToken, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("enable missing = %d %s", rec.Code, rec.Body.String())
	}
	admin.extErr = server.NewConflict("扩展连接失败：boom")
	rec = doJSON(t, h, http.MethodPost, "/api/v1/extensions/helper/reload", testToken, "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "连接失败") {
		t.Fatalf("reload failure = %d %s", rec.Code, rec.Body.String())
	}
	admin.extErr = nil

	rec = doJSON(t, h, http.MethodPut, "/api/v1/tools/mcp_helper_echo", testToken, `{"min_tier":"member","scopes":["group"],"enabled":false}`)
	if rec.Code != http.StatusOK || admin.extName != "mcp_helper_echo" || admin.extPatch.MinTier == nil || *admin.extPatch.MinTier != "member" ||
		admin.extPatch.Scopes == nil || len(*admin.extPatch.Scopes) != 1 || (*admin.extPatch.Scopes)[0] != "group" ||
		admin.extPatch.Enabled == nil || *admin.extPatch.Enabled {
		t.Fatalf("PUT tool = %d %s name=%q patch=%+v", rec.Code, rec.Body.String(), admin.extName, admin.extPatch)
	}
	rec = doJSON(t, h, http.MethodPut, "/api/v1/tools/mcp_helper_echo", testToken, `{}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "没有需要更新") {
		t.Fatalf("PUT empty tool patch = %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPut, "/api/v1/tools/mcp_helper_echo", testToken, `{"min_tier":"member","unknown":1}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT unknown tool field = %d", rec.Code)
	}
	admin.extErr = server.NewNotFound("扩展工具不存在或未启用")
	rec = doJSON(t, h, http.MethodPut, "/api/v1/tools/mcp_nope", testToken, `{"enabled":true}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("PUT unknown tool = %d", rec.Code)
	}
	admin.extErr = nil

	rec = doJSON(t, h, http.MethodDelete, "/api/v1/extensions/helper", testToken, nil)
	if rec.Code != http.StatusOK || admin.extName != "helper" || !strings.Contains(rec.Body.String(), `"ok":true`) || !strings.Contains(rec.Body.String(), `"name":"helper"`) {
		t.Fatalf("DELETE extension = %d %s", rec.Code, rec.Body.String())
	}
	admin.extErr = server.NewNotFound("扩展不存在")
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/extensions/helper", testToken, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE missing = %d", rec.Code)
	}
	admin.extErr = nil

	admin.tools = []server.ToolView{
		{Name: "builtin", Description: "b", MinTier: "member", Scopes: []string{"both"}},
		{Name: "mcp_helper_echo", Description: "e", MinTier: "owner", Scopes: []string{"both"}, Source: "extension", Extension: "helper"},
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/tools", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET tools = %d %s", rec.Code, rec.Body.String())
	}
	var toolsResp struct {
		Tools []server.ToolView `json:"tools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &toolsResp); err != nil {
		t.Fatalf("decode tools: %v", err)
	}
	if len(toolsResp.Tools) != 2 || toolsResp.Tools[0].Name != "builtin" || toolsResp.Tools[0].Source != "" ||
		toolsResp.Tools[1].Source != "extension" || toolsResp.Tools[1].Extension != "helper" {
		t.Fatalf("tools = %+v", toolsResp.Tools)
	}
	if strings.Contains(rec.Body.String(), `"source":""`) {
		t.Fatalf("builtin tool should omit empty source: %s", rec.Body.String())
	}
}
