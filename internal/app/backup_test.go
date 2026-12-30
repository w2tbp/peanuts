package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

func writeBackupTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readBackupTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func assertBackupTestFile(t *testing.T, path, want string) {
	t.Helper()
	if got := readBackupTestFile(t, path); got != want {
		t.Errorf("%s = %q, want %q", path, got, want)
	}
}

func assertBackupTestMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s should not exist, stat err = %v", path, err)
	}
}

func readZipEntries(t *testing.T, rc io.Reader) (map[string]string, []string) {
	t.Helper()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read zip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	entries := make(map[string]string, len(zr.File))
	names := make([]string, 0, len(zr.File))
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.FileInfo().IsDir() {
			continue
		}
		r, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		body, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		entries[f.Name] = string(body)
	}
	sort.Strings(names)
	return entries, names
}

func requireNoZipEntries(t *testing.T, names []string, forbidden ...string) {
	t.Helper()
	for _, name := range names {
		for _, prefix := range forbidden {
			if name == prefix || strings.HasPrefix(name, prefix+"/") {
				t.Errorf("backup unexpectedly contains %q", name)
			}
		}
	}
}

func TestAppBackupAndRestoreRoundTrip(t *testing.T) {
	env := newTestEnv(t, nil)
	defer func() {
		if err := env.app.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}()
	a := env.app
	ctx := context.Background()

	// Seed live state: DB rows, persona, stickers, plus files that must stay out
	// of backups (media, logs, old backup, admin token).
	sess, err := a.db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("GetOrCreateSession: %v", err)
	}
	if _, err := a.db.AppendMessage(ctx, session.Message{
		ChannelID: "qq-main", SessionID: sess.ID, Epoch: sess.Epoch,
		Role: "user", SenderID: "u1", SenderName: "U1", Content: "before-backup", MsgID: "m1",
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if err := a.db.PutSetting(ctx, "test.before", json.RawMessage(`true`)); err != nil {
		t.Fatalf("PutSetting before: %v", err)
	}

	configPath := filepath.Join(env.dir, "config.yaml")
	originalConfig := readBackupTestFile(t, configPath)
	personaDirect := filepath.Join(env.dir, "persona", "direct.md")
	personaLesson := filepath.Join(env.dir, "persona", "lessons", "one.md")
	stickerCat := filepath.Join(env.dir, "stickers", "cats", "cat.png")
	writeBackupTestFile(t, personaDirect, "原始人格")
	writeBackupTestFile(t, personaLesson, "教训一")
	writeBackupTestFile(t, stickerCat, "cat-bytes")
	writeBackupTestFile(t, filepath.Join(env.dir, "media", "keep.bin"), "media")
	writeBackupTestFile(t, filepath.Join(env.dir, "logs", "app.log"), "log")
	writeBackupTestFile(t, filepath.Join(env.dir, "backups", "future.zip.tmp"), "not-a-zip")
	writeBackupTestFile(t, filepath.Join(env.dir, "admin.token"), "secret-token")

	// Create a backup and verify its content and metadata.
	created, err := a.CreateBackup(ctx)
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if !strings.HasPrefix(created.Name, "backup-") || !strings.HasSuffix(created.Name, ".zip") {
		t.Errorf("backup name = %q", created.Name)
	}
	if created.Size <= 0 || created.DatabaseBytes <= 0 || created.Files <= 0 || created.CreatedAt.IsZero() {
		t.Errorf("backup info = %+v", created)
	}
	rc, opened, err := a.OpenBackup(ctx, created.Name)
	if err != nil {
		t.Fatalf("OpenBackup: %v", err)
	}
	if opened.Name != created.Name || opened.Size != created.Size || opened.DatabaseBytes != created.DatabaseBytes || opened.Files != created.Files {
		t.Errorf("opened = %+v, created = %+v", opened, created)
	}
	entries, names := readZipEntries(t, rc)
	_ = rc.Close()
	for _, want := range []string{"manifest.json", "peanuts.db", "config.yaml", "persona/direct.md", "persona/lessons/one.md", "stickers/cats/cat.png"} {
		if _, ok := entries[want]; !ok {
			t.Errorf("backup missing %q; entries = %v", want, names)
		}
	}
	if entries["config.yaml"] != originalConfig || entries["persona/direct.md"] != "原始人格" || entries["stickers/cats/cat.png"] != "cat-bytes" {
		t.Errorf("backup file content mismatch")
	}
	requireNoZipEntries(t, names, "admin.token", "media", "logs", "backups")

	list, err := a.ListBackups(ctx)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(list) != 1 || list[0].Name != created.Name || list[0].Size != created.Size {
		t.Fatalf("ListBackups = %+v", list)
	}

	// Mutate everything: settings, session, config, persona and stickers.
	if err := a.db.PutSetting(ctx, "test.after", json.RawMessage(`{"x":1}`)); err != nil {
		t.Fatalf("PutSetting after: %v", err)
	}
	if err := a.db.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	writeBackupTestFile(t, configPath, "mutated: true\n")
	writeBackupTestFile(t, personaDirect, "被修改的人格")
	writeBackupTestFile(t, filepath.Join(env.dir, "persona", "extra.md"), "多余文件")
	writeBackupTestFile(t, filepath.Join(env.dir, "persona", "lessons", "two.md"), "多余教训")
	if err := os.Remove(personaLesson); err != nil {
		t.Fatalf("remove lesson: %v", err)
	}
	writeBackupTestFile(t, filepath.Join(env.dir, "stickers", "dogs", "dog.png"), "dog-bytes")
	if err := os.Remove(stickerCat); err != nil {
		t.Fatalf("remove sticker: %v", err)
	}

	// Restore from the original backup.
	res, err := a.RestoreBackup(ctx, created.Name)
	if err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	if res.Source != created.Name || !res.RestartRequired || res.Message == "" || res.RestoredAt.IsZero() {
		t.Errorf("restore result = %+v", res)
	}
	if res.PreRestoreBackup == "" || res.PreRestoreBackup == created.Name {
		t.Errorf("pre restore backup = %q", res.PreRestoreBackup)
	}
	if res.DatabaseBytes <= 0 || res.Files <= 0 {
		t.Errorf("restore result sizes = %+v", res)
	}

	// The pre-restore backup captures the mutated state.
	prePath := filepath.Join(env.dir, "backups", res.PreRestoreBackup)
	if _, err := os.Stat(prePath); err != nil {
		t.Fatalf("pre-restore backup missing: %v", err)
	}
	preRC, _, err := a.OpenBackup(ctx, res.PreRestoreBackup)
	if err != nil {
		t.Fatalf("OpenBackup pre-restore: %v", err)
	}
	preEntries, preNames := readZipEntries(t, preRC)
	_ = preRC.Close()
	if preEntries["config.yaml"] != "mutated: true\n" || preEntries["persona/direct.md"] != "被修改的人格" ||
		preEntries["persona/extra.md"] != "多余文件" || preEntries["stickers/dogs/dog.png"] != "dog-bytes" {
		t.Errorf("pre-restore backup does not contain mutated files; entries = %v", preNames)
	}
	if _, ok := preEntries["persona/lessons/one.md"]; ok {
		t.Errorf("pre-restore backup should not contain deleted lesson")
	}
	requireNoZipEntries(t, preNames, "admin.token", "media", "logs", "backups")

	list, err = a.ListBackups(ctx)
	if err != nil {
		t.Fatalf("ListBackups after restore: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListBackups after restore = %+v", list)
	}

	// Files are restored, extra files removed.
	assertBackupTestFile(t, configPath, originalConfig)
	assertBackupTestFile(t, personaDirect, "原始人格")
	assertBackupTestFile(t, personaLesson, "教训一")
	assertBackupTestMissing(t, filepath.Join(env.dir, "persona", "extra.md"))
	assertBackupTestMissing(t, filepath.Join(env.dir, "persona", "lessons", "two.md"))
	assertBackupTestFile(t, stickerCat, "cat-bytes")
	assertBackupTestMissing(t, filepath.Join(env.dir, "stickers", "dogs", "dog.png"))
	// Non-backup directories are untouched.
	assertBackupTestFile(t, filepath.Join(env.dir, "media", "keep.bin"), "media")
	assertBackupTestFile(t, filepath.Join(env.dir, "logs", "app.log"), "log")
	assertBackupTestFile(t, filepath.Join(env.dir, "admin.token"), "secret-token")

	// Live DB is restored and writable.
	settings, err := a.db.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if string(settings["test.before"]) != "true" {
		t.Errorf("test.before = %s", settings["test.before"])
	}
	if _, ok := settings["test.after"]; ok {
		t.Errorf("test.after should be gone after restore")
	}
	restoredSess, err := a.db.FindSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("FindSession after restore: %v", err)
	}
	msgs, err := a.db.RecentMessages(ctx, restoredSess.ID, restoredSess.Epoch, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "before-backup" {
		t.Fatalf("messages after restore = %+v, %v", msgs, err)
	}
	if err := a.db.PutSetting(ctx, "test.writable", json.RawMessage(`42`)); err != nil {
		t.Fatalf("PutSetting after restore: %v", err)
	}
	if _, err := a.db.AppendMessage(ctx, session.Message{
		ChannelID: "qq-main", SessionID: restoredSess.ID, Epoch: restoredSess.Epoch,
		Role: "user", SenderID: "u1", Content: "after-restore", MsgID: "m2",
	}); err != nil {
		t.Fatalf("AppendMessage after restore: %v", err)
	}
	msgs, err = a.db.RecentMessages(ctx, restoredSess.ID, restoredSess.Epoch, 10)
	if err != nil || len(msgs) != 2 || msgs[1].Content != "after-restore" {
		t.Fatalf("messages after restore write = %+v, %v", msgs, err)
	}

	// Second round: create a backup, mutate, then restore via upload stream.
	writeBackupTestFile(t, personaDirect, "第二轮")
	stickerSecond := filepath.Join(env.dir, "stickers", "birds", "bird.png")
	writeBackupTestFile(t, stickerSecond, "bird-bytes")
	second, err := a.CreateBackup(ctx)
	if err != nil {
		t.Fatalf("CreateBackup second: %v", err)
	}
	if second.Name == created.Name {
		t.Fatalf("second backup reused name %q", second.Name)
	}
	writeBackupTestFile(t, personaDirect, "第二轮后被修改")
	writeBackupTestFile(t, filepath.Join(env.dir, "stickers", "third.png"), "third")
	if err := os.Remove(stickerSecond); err != nil {
		t.Fatalf("remove second sticker: %v", err)
	}
	if err := a.db.PutSetting(ctx, "test.after-second", json.RawMessage(`true`)); err != nil {
		t.Fatalf("PutSetting after second: %v", err)
	}

	uploadRC, _, err := a.OpenBackup(ctx, second.Name)
	if err != nil {
		t.Fatalf("OpenBackup second: %v", err)
	}
	uploadRes, err := a.RestoreBackupUpload(ctx, uploadRC)
	_ = uploadRC.Close()
	if err != nil {
		t.Fatalf("RestoreBackupUpload: %v", err)
	}
	if uploadRes.Source != "upload" || !uploadRes.RestartRequired || uploadRes.PreRestoreBackup == "" {
		t.Errorf("upload restore result = %+v", uploadRes)
	}
	assertBackupTestFile(t, personaDirect, "第二轮")
	assertBackupTestFile(t, stickerSecond, "bird-bytes")
	assertBackupTestMissing(t, filepath.Join(env.dir, "stickers", "third.png"))
	settings, err = a.db.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings after upload restore: %v", err)
	}
	if _, ok := settings["test.after-second"]; ok {
		t.Errorf("test.after-second should be gone after upload restore")
	}
	if string(settings["test.writable"]) != "42" {
		t.Errorf("test.writable = %s", settings["test.writable"])
	}

	// Invalid uploads map to 400 without touching current state.
	_, err = a.RestoreBackupUpload(ctx, strings.NewReader("not a zip"))
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.RestoreBackupUpload(ctx, bytes.NewReader(nil))
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	assertBackupTestFile(t, personaDirect, "第二轮")
}

func TestAppBackupErrorMappingAndDelete(t *testing.T) {
	env := newTestEnv(t, nil)
	defer func() {
		if err := env.app.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}()
	a := env.app
	ctx := context.Background()

	if list, err := a.ListBackups(ctx); err != nil || len(list) != 0 {
		t.Fatalf("initial ListBackups = %+v, %v", list, err)
	}

	_, err := a.RestoreBackup(ctx, "missing.zip")
	requireAdminError(t, err, http.StatusNotFound, "", "")
	_, err = a.RestoreBackup(ctx, "../evil.zip")
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, _, err = a.OpenBackup(ctx, "missing.zip")
	requireAdminError(t, err, http.StatusNotFound, "", "")
	_, _, err = a.OpenBackup(ctx, "..\\evil.zip")
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	err = a.DeleteBackup(ctx, "missing.zip")
	requireAdminError(t, err, http.StatusNotFound, "", "")
	err = a.DeleteBackup(ctx, "bad/name.zip")
	requireAdminError(t, err, http.StatusBadRequest, "", "")
	_, err = a.RestoreBackupUpload(ctx, strings.NewReader("garbage"))
	requireAdminError(t, err, http.StatusBadRequest, "", "")

	created, err := a.CreateBackup(ctx)
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if err := a.DeleteBackup(ctx, created.Name); err != nil {
		t.Fatalf("DeleteBackup: %v", err)
	}
	list, err := a.ListBackups(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("ListBackups after delete = %+v, %v", list, err)
	}
	_, _, err = a.OpenBackup(ctx, created.Name)
	requireAdminError(t, err, http.StatusNotFound, "", "")
}
