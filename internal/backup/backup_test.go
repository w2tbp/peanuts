package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/session"
	"peanuts/internal/storage"
)

const (
	originalConfig    = "server:\n  listen: 127.0.0.1:8787\n# original config\n"
	mutatedConfig     = "changed: true\n"
	originalDirect    = "original-direct"
	originalLesson    = "lesson-one"
	originalNested    = "nested-note"
	originalSticker   = "root-webp"
	originalCat       = "cat-png"
	originalMessage   = "before-backup"
	seedStickerActive = `"active"`
	seedStickerQuiet  = `"quiet"`
)

type testEnv struct {
	root        string
	dataDir     string
	backupDir   string
	configPath  string
	personaDir  string
	stickersDir string
	dbPath      string
	sessionID   string
	db          *storage.DB
	clock       time.Time
	log         *slog.Logger
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	for _, dir := range []string{
		dataDir,
		filepath.Join(dataDir, "persona", "lessons"),
		filepath.Join(dataDir, "persona", "nested"),
		filepath.Join(dataDir, "stickers", "cats"),
		filepath.Join(dataDir, "media"),
		filepath.Join(dataDir, "logs"),
		filepath.Join(dataDir, "backups"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	env := &testEnv{
		root:        root,
		dataDir:     dataDir,
		backupDir:   filepath.Join(dataDir, "backups"),
		configPath:  filepath.Join(dataDir, "config.yaml"),
		personaDir:  filepath.Join(dataDir, "persona"),
		stickersDir: filepath.Join(dataDir, "stickers"),
		dbPath:      filepath.Join(dataDir, "peanuts.db"),
		clock:       time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC),
		log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	writeTestFile(t, env.configPath, originalConfig)
	writeTestFile(t, filepath.Join(env.personaDir, "direct.md"), originalDirect)
	writeTestFile(t, filepath.Join(env.personaDir, "lessons", "one.md"), originalLesson)
	writeTestFile(t, filepath.Join(env.personaDir, "nested", "note.txt"), originalNested)
	writeTestFile(t, filepath.Join(env.stickersDir, "cats", "cat.png"), originalCat)
	writeTestFile(t, filepath.Join(env.stickersDir, "root.webp"), originalSticker)
	// Files outside the backup scope must never be captured.
	writeTestFile(t, filepath.Join(dataDir, "admin.token"), "secret-admin-token")
	writeTestFile(t, filepath.Join(dataDir, "media", "fetched.bin"), "media-bytes")
	writeTestFile(t, filepath.Join(dataDir, "logs", "app.log"), "log-line")

	db, err := storage.Open(env.dbPath)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	env.db = db
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	if err := db.PutSetting(ctx, "rules.sticker_level", json.RawMessage(seedStickerActive)); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}
	sess, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("GetOrCreateSession: %v", err)
	}
	env.sessionID = sess.ID
	if _, err := db.AppendMessage(ctx, env.message(originalMessage)); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	return env
}

func (e *testEnv) message(content string) session.Message {
	return session.Message{ChannelID: "qq-main", SessionID: e.sessionID, Epoch: 0, Role: "user", Content: content}
}

func (e *testEnv) manager(t *testing.T, opts ...func(*Options)) *Manager {
	t.Helper()
	o := Options{
		DataDir:     e.dataDir,
		BackupDir:   e.backupDir,
		ConfigPath:  e.configPath,
		PersonaDir:  e.personaDir,
		StickersDir: e.stickersDir,
		Store:       e.db,
		ValidateDB:  storage.ValidateDatabase,
		Version:     "test-ver",
		Now:         func() time.Time { return e.clock },
		Logger:      e.log,
	}
	for _, fn := range opts {
		fn(&o)
	}
	m, err := New(o)
	if err != nil {
		t.Fatalf("backup.New: %v", err)
	}
	return m
}

func (e *testEnv) snapshotDBBytes(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if err := e.db.SnapshotTo(context.Background(), path); err != nil {
		t.Fatalf("SnapshotTo: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	return data
}

func (e *testEnv) mutateAfterBackup(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := e.db.PutSetting(ctx, "rules.sticker_level", json.RawMessage(seedStickerQuiet)); err != nil {
		t.Fatalf("PutSetting quiet: %v", err)
	}
	if err := e.db.PutSetting(ctx, "test.extra", json.RawMessage(`true`)); err != nil {
		t.Fatalf("PutSetting extra: %v", err)
	}
	if err := e.db.DeleteSession(ctx, e.sessionID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	writeTestFile(t, e.configPath, mutatedConfig)
	writeTestFile(t, filepath.Join(e.personaDir, "direct.md"), "changed-direct")
	if err := os.Remove(filepath.Join(e.personaDir, "lessons", "one.md")); err != nil {
		t.Fatalf("remove lesson: %v", err)
	}
	writeTestFile(t, filepath.Join(e.personaDir, "extra.md"), "extra-persona")
	if err := os.Remove(filepath.Join(e.stickersDir, "cats", "cat.png")); err != nil {
		t.Fatalf("remove cat: %v", err)
	}
	writeTestFile(t, filepath.Join(e.stickersDir, "extra.png"), "extra-sticker")
	writeTestFile(t, filepath.Join(e.stickersDir, "root.webp"), "changed-root")
}

func (e *testEnv) assertOriginalDB(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	settings, err := e.db.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if string(settings["rules.sticker_level"]) != seedStickerActive {
		t.Fatalf("sticker_level setting = %s, want %s", settings["rules.sticker_level"], seedStickerActive)
	}
	if _, ok := settings["test.extra"]; ok {
		t.Fatalf("unexpected test.extra setting after restore")
	}
	if _, err := e.db.GetSession(ctx, e.sessionID); err != nil {
		t.Fatalf("GetSession after restore: %v", err)
	}
	msgs, err := e.db.ListMessages(ctx, e.sessionID, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != originalMessage {
		t.Fatalf("restored messages = %+v", msgs)
	}
	if !e.db.FTSEnabled() {
		t.Fatal("FTS should stay enabled after restore")
	}
}

func (e *testEnv) assertMutatedDB(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	settings, err := e.db.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if string(settings["rules.sticker_level"]) != seedStickerQuiet {
		t.Fatalf("sticker_level setting = %s, want %s", settings["rules.sticker_level"], seedStickerQuiet)
	}
	if string(settings["test.extra"]) != "true" {
		t.Fatalf("test.extra setting = %s, want true", settings["test.extra"])
	}
	if _, err := e.db.GetSession(ctx, e.sessionID); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("GetSession err = %v, want session.ErrNotFound", err)
	}
}

func (e *testEnv) assertOriginalFiles(t *testing.T) {
	t.Helper()
	assertTestFile(t, e.configPath, originalConfig)
	assertTestFile(t, filepath.Join(e.personaDir, "direct.md"), originalDirect)
	assertTestFile(t, filepath.Join(e.personaDir, "lessons", "one.md"), originalLesson)
	assertTestFile(t, filepath.Join(e.personaDir, "nested", "note.txt"), originalNested)
	assertTestFile(t, filepath.Join(e.personaDir, "..", "admin.token"), "secret-admin-token")
	assertTestFile(t, filepath.Join(e.stickersDir, "cats", "cat.png"), originalCat)
	assertTestFile(t, filepath.Join(e.stickersDir, "root.webp"), originalSticker)
	assertTestPathMissing(t, filepath.Join(e.personaDir, "extra.md"))
	assertTestPathMissing(t, filepath.Join(e.stickersDir, "extra.png"))
}

func (e *testEnv) assertMutatedFiles(t *testing.T) {
	t.Helper()
	assertTestFile(t, e.configPath, mutatedConfig)
	assertTestFile(t, filepath.Join(e.personaDir, "direct.md"), "changed-direct")
	assertTestPathMissing(t, filepath.Join(e.personaDir, "lessons", "one.md"))
	assertTestFile(t, filepath.Join(e.personaDir, "extra.md"), "extra-persona")
	assertTestPathMissing(t, filepath.Join(e.stickersDir, "cats", "cat.png"))
	assertTestFile(t, filepath.Join(e.stickersDir, "extra.png"), "extra-sticker")
	assertTestFile(t, filepath.Join(e.stickersDir, "root.webp"), "changed-root")
}

func (e *testEnv) assertOriginalData(t *testing.T) {
	t.Helper()
	e.assertOriginalDB(t)
	e.assertOriginalFiles(t)
}

func (e *testEnv) assertMutatedData(t *testing.T) {
	t.Helper()
	e.assertMutatedDB(t)
	e.assertMutatedFiles(t)
}

func (e *testEnv) assertCleanTemp(t *testing.T) {
	t.Helper()
	assertNoTempEntries(t, e.dataDir, ".restore-", ".backup-", ".creating-", ".upload-")
	assertNoTempEntries(t, e.backupDir, ".restore-", ".backup-", ".creating-", ".upload-")
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func assertTestFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(data) != want {
		t.Fatalf("%s = %q, want %q", path, data, want)
	}
}

func assertTestPathMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s should be missing, stat err = %v", path, err)
	}
}

func assertNoTempEntries(t *testing.T, dir string, prefixes ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		t.Fatalf("read dir %s: %v", dir, err)
	}
	for _, de := range entries {
		for _, p := range prefixes {
			if strings.HasPrefix(de.Name(), p) {
				t.Fatalf("leftover temp entry %q in %s", de.Name(), dir)
			}
		}
	}
}

func readZipEntries(t *testing.T, path string) (map[string][]byte, []string) {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("zip.OpenReader(%s): %v", path, err)
	}
	defer zr.Close()
	files := make(map[string][]byte)
	names := make([]string, 0, len(zr.File))
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read entry %s: %v", f.Name, err)
		}
		files[f.Name] = data
	}
	return files, names
}

func TestCreateListOpenDeleteBackup(t *testing.T) {
	env := newTestEnv(t)
	mgr := env.manager(t)
	ctx := context.Background()

	info, err := mgr.Create(ctx)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if info.Name != "backup-20261231-120000.zip" {
		t.Fatalf("backup name = %q", info.Name)
	}
	if info.AppVersion != "test-ver" || info.Files != 7 || info.DatabaseBytes <= 0 || info.Size <= 0 {
		t.Fatalf("backup info = %+v", info)
	}
	if !info.CreatedAt.Equal(env.clock) {
		t.Fatalf("backup CreatedAt = %v, want %v", info.CreatedAt, env.clock)
	}

	backupPath := filepath.Join(env.backupDir, info.Name)
	stat, err := os.Stat(backupPath)
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if info.Size != stat.Size() {
		t.Fatalf("info.Size = %d, stat = %d", info.Size, stat.Size())
	}

	files, names := readZipEntries(t, backupPath)
	wantNames := []string{
		"manifest.json",
		"peanuts.db",
		"config.yaml",
		"persona/",
		"persona/direct.md",
		"persona/lessons/",
		"persona/lessons/one.md",
		"persona/nested/",
		"persona/nested/note.txt",
		"stickers/",
		"stickers/cats/",
		"stickers/cats/cat.png",
		"stickers/root.webp",
	}
	sort.Strings(names)
	sortedWant := append([]string(nil), wantNames...)
	sort.Strings(sortedWant)
	if !reflect.DeepEqual(names, sortedWant) {
		t.Fatalf("zip entries = %v, want %v", names, sortedWant)
	}
	if string(files["config.yaml"]) != originalConfig {
		t.Fatalf("backup config = %q", files["config.yaml"])
	}
	if string(files["persona/direct.md"]) != originalDirect || string(files["persona/lessons/one.md"]) != originalLesson || string(files["persona/nested/note.txt"]) != originalNested {
		t.Fatal("backup persona files mismatch")
	}
	if string(files["stickers/cats/cat.png"]) != originalCat || string(files["stickers/root.webp"]) != originalSticker {
		t.Fatal("backup sticker files mismatch")
	}

	var man Manifest
	if err := json.Unmarshal(files["manifest.json"], &man); err != nil {
		t.Fatalf("manifest json: %v", err)
	}
	if man.Format != FormatName || man.Version != FormatVersion || man.AppVersion != "test-ver" {
		t.Fatalf("manifest = %+v", man)
	}
	if !man.CreatedAt.Equal(env.clock) {
		t.Fatalf("manifest CreatedAt = %v", man.CreatedAt)
	}
	if man.Files != 7 || int64(len(files["peanuts.db"])) != man.DatabaseBytes || man.DatabaseBytes != info.DatabaseBytes {
		t.Fatalf("manifest counts = %+v db=%d info=%+v", man, len(files["peanuts.db"]), info)
	}
	var sum int64
	for name, body := range files {
		if name == manifestName {
			continue
		}
		sum += int64(len(body))
	}
	if man.Bytes != sum {
		t.Fatalf("manifest bytes = %d, want %d", man.Bytes, sum)
	}

	// Manifest metadata wins over the filesystem modification time.
	altMod := env.clock.Add(24 * time.Hour)
	if err := os.Chtimes(backupPath, altMod, altMod); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	writeTestFile(t, filepath.Join(env.backupDir, "notes.txt"), "ignore")
	writeTestFile(t, filepath.Join(env.backupDir, ".hidden.zip"), "ignore")
	writeTestFile(t, filepath.Join(env.backupDir, "broken.zip"), "not a zip")

	list, err := mgr.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byName := map[string]Info{}
	for _, it := range list {
		byName[it.Name] = it
	}
	if _, ok := byName["notes.txt"]; ok {
		t.Fatal("List included non-zip file")
	}
	if _, ok := byName[".hidden.zip"]; ok {
		t.Fatal("List included hidden zip file")
	}
	got, ok := byName[info.Name]
	if !ok {
		t.Fatalf("List missing backup, got %+v", list)
	}
	if !got.CreatedAt.Equal(env.clock) || got.AppVersion != "test-ver" || got.Files != 7 || got.DatabaseBytes != info.DatabaseBytes {
		t.Fatalf("List info = %+v", got)
	}
	broken, ok := byName["broken.zip"]
	if !ok || broken.Files != 0 || broken.AppVersion != "" {
		t.Fatalf("broken.zip list info = %+v ok=%v", broken, ok)
	}

	rc, opened, err := mgr.Open(info.Name)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	downloaded, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read opened backup: %v", err)
	}
	raw, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read backup file: %v", err)
	}
	if !bytes.Equal(downloaded, raw) {
		t.Fatal("Opened backup bytes differ from file")
	}
	if opened.Name != info.Name || !opened.CreatedAt.Equal(env.clock) || opened.Files != 7 {
		t.Fatalf("Open info = %+v", opened)
	}

	if err := mgr.Delete(info.Name); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(backupPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup still exists after delete, err = %v", err)
	}
	if err := mgr.Delete(info.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete again err = %v, want ErrNotFound", err)
	}
	if _, _, err := mgr.Open(info.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Open deleted err = %v, want ErrNotFound", err)
	}
	if _, err := mgr.Restore(ctx, info.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Restore deleted err = %v, want ErrNotFound", err)
	}
	if _, _, err := mgr.Open("missing.ZIP"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Open uppercase missing err = %v, want ErrNotFound", err)
	}
	env.assertOriginalData(t)
	env.assertCleanTemp(t)
}

func TestCreateUniqueNamesAndListOrder(t *testing.T) {
	env := newTestEnv(t)
	mgr := env.manager(t)
	ctx := context.Background()

	first, err := mgr.Create(ctx)
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	second, err := mgr.Create(ctx)
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	if first.Name != "backup-20261231-120000.zip" || second.Name != "backup-20261231-120000-2.zip" {
		t.Fatalf("same-second names = %q, %q", first.Name, second.Name)
	}
	env.clock = env.clock.Add(time.Second)
	third, err := mgr.Create(ctx)
	if err != nil {
		t.Fatalf("Create third: %v", err)
	}
	if third.Name != "backup-20261231-120001.zip" {
		t.Fatalf("third name = %q", third.Name)
	}
	list, err := mgr.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 3 || list[0].Name != third.Name {
		t.Fatalf("List order = %+v", list)
	}
	seen := map[string]bool{}
	for _, it := range list[1:] {
		seen[it.Name] = true
	}
	if !seen[first.Name] || !seen[second.Name] {
		t.Fatalf("List missing same-second backups: %+v", list)
	}
	env.assertCleanTemp(t)
}

func TestListMissingDirAndNewValidation(t *testing.T) {
	env := newTestEnv(t)
	if _, err := New(Options{}); err == nil {
		t.Fatal("New without store succeeded")
	}
	if _, err := New(Options{Store: env.db}); err == nil {
		t.Fatal("New without validator succeeded")
	}
	dataDir := filepath.Join(t.TempDir(), "fresh")
	mgr, err := New(Options{DataDir: dataDir, Store: env.db, ValidateDB: storage.ValidateDatabase})
	if err != nil {
		t.Fatalf("New defaults: %v", err)
	}
	if mgr.opts.BackupDir != filepath.Join(dataDir, "backups") ||
		mgr.opts.ConfigPath != filepath.Join(dataDir, "config.yaml") ||
		mgr.opts.PersonaDir != filepath.Join(dataDir, "persona") ||
		mgr.opts.StickersDir != filepath.Join(dataDir, "stickers") ||
		mgr.opts.Version != "dev" ||
		mgr.opts.MaxUploadBytes != defaultMaxUploadBytes ||
		mgr.opts.MaxExtractBytes != defaultMaxExtractBytes ||
		mgr.opts.MaxExtractFiles != defaultMaxExtractFiles {
		t.Fatalf("defaults = %+v", mgr.opts)
	}
	list, err := mgr.List()
	if err != nil {
		t.Fatalf("List missing dir: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("List missing dir = %+v", list)
	}
	if _, _, err := mgr.Open("missing.zip"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Open missing err = %v", err)
	}
	if err := mgr.Delete("missing.zip"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete missing err = %v", err)
	}
}

func TestInvalidNamesRejected(t *testing.T) {
	env := newTestEnv(t)
	mgr := env.manager(t)
	ctx := context.Background()
	badNames := []string{
		"", ".", "..", "../evil.zip", "sub/evil.zip", `sub\evil.zip`,
		".hidden.zip", "notes.txt", "a:b.zip", "bad\x01.zip", "missing.ZIP.txt",
	}
	for _, name := range badNames {
		if _, _, err := mgr.Open(name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Open(%q) err = %v, want ErrInvalidName", name, err)
		}
		if err := mgr.Delete(name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Delete(%q) err = %v, want ErrInvalidName", name, err)
		}
		if _, err := mgr.Restore(ctx, name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Restore(%q) err = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestCleanArchiveName(t *testing.T) {
	type tc struct {
		raw   string
		name  string
		isDir bool
		ok    bool
	}
	valid := []tc{
		{"manifest.json", "manifest.json", false, true},
		{"peanuts.db", "peanuts.db", false, true},
		{"persona/", "persona", true, true},
		{"persona/lessons/note.md", "persona/lessons/note.md", false, true},
		{"persona/lessons/", "persona/lessons", true, true},
		{"stickers/猫.png", "stickers/猫.png", false, true},
		{"persona/.keep", "persona/.keep", false, true},
	}
	for _, c := range valid {
		name, isDir, ok := cleanArchiveName(c.raw)
		if !ok || name != c.name || isDir != c.isDir {
			t.Errorf("cleanArchiveName(%q) = (%q, %v, %v), want (%q, %v, true)", c.raw, name, isDir, ok, c.name, c.isDir)
		}
	}
	invalid := []string{
		"", "/abs.txt", "../evil.txt", "a/../b.txt", "./a.txt", "a//b.txt",
		`persona\evil.md`, "persona/C:evil.md", "persona/\x00evil.md",
		"persona/CON", "persona/con.txt", "persona/COM1.png", "persona/LPT9",
		"persona/bad.", "persona/bad ", "persona/./x", "persona//", "persona/..",
		"\xff\xfe",
	}
	for _, raw := range invalid {
		if name, isDir, ok := cleanArchiveName(raw); ok {
			t.Errorf("cleanArchiveName(%q) = (%q, %v, true), want rejected", raw, name, isDir)
		}
	}
}
