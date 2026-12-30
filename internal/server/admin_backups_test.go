package server_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"peanuts/internal/server"
)

func doRawRequest(t *testing.T, h http.Handler, method, path, token, contentType string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAdminBackupsCRUDAndDownload(t *testing.T) {
	created := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	zipBytes := []byte("PK-backup-bytes")
	admin := &fakeAdmin{
		backupList: []server.BackupInfo{{
			Name: "b1.zip", Size: int64(len(zipBytes)), CreatedAt: created,
			AppVersion: "v1", DatabaseBytes: 5, Files: 2,
		}},
		backupCreate: server.BackupInfo{
			Name: "new.zip", Size: 22, CreatedAt: created.Add(time.Minute),
			AppVersion: "v1", DatabaseBytes: 7, Files: 3,
		},
		backupZip: zipBytes,
	}
	h := adminServer(t, admin)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/backups", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET backups = %d %s", rec.Code, rec.Body.String())
	}
	var view server.BackupsView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode backups: %v", err)
	}
	if len(view.Backups) != 1 || view.Backups[0].Name != "b1.zip" || view.Backups[0].Files != 2 || !view.Backups[0].CreatedAt.Equal(created) {
		t.Fatalf("backups view = %+v", view)
	}
	if !strings.Contains(rec.Body.String(), `"database_bytes":5`) {
		t.Fatalf("backups body = %s", rec.Body.String())
	}

	admin.backupList = nil
	rec = doJSON(t, h, http.MethodGet, "/api/v1/backups", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"backups":[]`) {
		t.Fatalf("empty backups = %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/backups", testToken, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST backups = %d %s", rec.Code, rec.Body.String())
	}
	var info server.BackupInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode created info: %v", err)
	}
	if info.Name != "new.zip" || info.Files != 3 || info.DatabaseBytes != 7 || info.AppVersion != "v1" {
		t.Fatalf("created info = %+v", info)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/backups/b1.zip/download", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("download = %d %s", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), zipBytes) {
		t.Fatalf("download body = %q", rec.Body.Bytes())
	}
	if admin.backupName != "b1.zip" {
		t.Fatalf("download name = %q", admin.backupName)
	}
	if rec.Header().Get("Content-Type") != "application/zip" ||
		rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("Content-Length") != strconv.Itoa(len(zipBytes)) {
		t.Fatalf("download headers = %v", rec.Header())
	}
	mediaType, params, err := mime.ParseMediaType(rec.Header().Get("Content-Disposition"))
	if err != nil || mediaType != "attachment" || params["filename"] != "b1.zip" {
		t.Fatalf("Content-Disposition = %q (err=%v)", rec.Header().Get("Content-Disposition"), err)
	}

	unicodeName := "备份 2026.zip"
	rec = doJSON(t, h, http.MethodGet, "/api/v1/backups/"+url.PathEscape(unicodeName)+"/download", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("unicode download = %d %s", rec.Code, rec.Body.String())
	}
	if admin.backupName != unicodeName {
		t.Fatalf("unicode download name = %q", admin.backupName)
	}
	_, params, err = mime.ParseMediaType(rec.Header().Get("Content-Disposition"))
	if err != nil || params["filename"] != unicodeName {
		t.Fatalf("unicode Content-Disposition = %q params=%v err=%v", rec.Header().Get("Content-Disposition"), params, err)
	}

	rec = doJSON(t, h, http.MethodDelete, "/api/v1/backups/b1.zip", testToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) || admin.backupName != "b1.zip" {
		t.Fatalf("DELETE backup = %d %s name=%q", rec.Code, rec.Body.String(), admin.backupName)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/backups/b1.zip/restore", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore by name = %d %s", rec.Code, rec.Body.String())
	}
	var res server.BackupRestoreResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode restore result: %v", err)
	}
	if res.Source != "b1.zip" || res.PreRestoreBackup != "pre-restore.zip" || !res.RestartRequired || res.Message != "ok" {
		t.Fatalf("restore result = %+v", res)
	}
	if admin.backupName != "b1.zip" {
		t.Fatalf("restore name = %q", admin.backupName)
	}

	uploadBody := []byte("PK-upload-content")
	rec = doRawRequest(t, h, http.MethodPost, "/api/v1/backups/restore", testToken, "application/zip", uploadBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore upload = %d %s", rec.Code, rec.Body.String())
	}
	res = server.BackupRestoreResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode upload restore result: %v", err)
	}
	if res.Source != "upload" || res.PreRestoreBackup != "pre-restore.zip" || !res.RestartRequired {
		t.Fatalf("upload restore result = %+v", res)
	}
	if !bytes.Equal(admin.backupUpload, uploadBody) {
		t.Fatalf("upload body = %q", admin.backupUpload)
	}
}

func TestAdminBackupsErrorMapping(t *testing.T) {
	admin := &fakeAdmin{}
	h := adminServer(t, admin)

	admin.backupErr = server.NewNotFound("备份不存在")
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/backups/b1.zip/download"},
		{http.MethodDelete, "/api/v1/backups/b1.zip"},
		{http.MethodPost, "/api/v1/backups/b1.zip/restore"},
		{http.MethodPost, "/api/v1/backups/restore"},
	} {
		rec := doJSON(t, h, rt.method, rt.path, testToken, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d %s, want 404", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}

	admin.backupErr = server.NewBadRequest("备份文件无效")
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/backups"},
		{http.MethodPost, "/api/v1/backups"},
		{http.MethodPost, "/api/v1/backups/restore"},
	} {
		rec := doJSON(t, h, rt.method, rt.path, testToken, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s = %d %s, want 400", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}

	admin.backupErr = &http.MaxBytesError{Limit: 10}
	rec := doRawRequest(t, h, http.MethodPost, "/api/v1/backups/restore", testToken, "application/zip", []byte("tiny"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("max bytes upload = %d %s", rec.Code, rec.Body.String())
	}

	admin.backupErr = errors.New("secret internal details")
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/backups"},
		{http.MethodPost, "/api/v1/backups"},
		{http.MethodGet, "/api/v1/backups/b1.zip/download"},
		{http.MethodDelete, "/api/v1/backups/b1.zip"},
		{http.MethodPost, "/api/v1/backups/b1.zip/restore"},
		{http.MethodPost, "/api/v1/backups/restore"},
	} {
		rec := doJSON(t, h, rt.method, rt.path, testToken, nil)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret internal") {
			t.Errorf("%s %s = %d %s, want opaque 500", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
}
