package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"peanuts/internal/session"
	"peanuts/internal/storage"
)

type zipEntry struct {
	name string
	body []byte
	mode os.FileMode
}

func writeTestZip(t *testing.T, entries []zipEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.zip")
	writeTestZipAt(t, path, entries)
	return path
}

func writeTestZipAt(t *testing.T, path string, entries []zipEntry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create zip %s: %v", path, err)
	}
	zw := zip.NewWriter(f)
	mod := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: mod}
		switch {
		case e.mode != 0:
			hdr.SetMode(e.mode)
		case strings.HasSuffix(e.name, "/"):
			hdr.SetMode(os.ModeDir | 0o755)
		default:
			hdr.SetMode(0o644)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", e.name, err)
		}
		if _, err := w.Write(e.body); err != nil {
			t.Fatalf("write zip entry %q: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
}

func mustTestJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return data
}

func baseArchiveEntries(t *testing.T, dbBytes []byte) []zipEntry {
	t.Helper()
	persona := []byte("restored persona")
	sticker := []byte("new-sticker")
	config := []byte("restored: true\n")
	man := Manifest{
		Format:        FormatName,
		Version:       FormatVersion,
		CreatedAt:     time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC),
		AppVersion:    "test-ver",
		DatabaseBytes: int64(len(dbBytes)),
		Files:         4,
		Bytes:         int64(len(dbBytes) + len(persona) + len(sticker) + len(config)),
	}
	return []zipEntry{
		{name: manifestName, body: mustTestJSON(t, man)},
		{name: "persona/"},
		{name: "persona/direct.md", body: persona},
		{name: "stickers/"},
		{name: "stickers/new.png", body: sticker},
		{name: configName, body: config},
		{name: databaseName, body: dbBytes},
	}
}

func cloneZipEntries(in []zipEntry) []zipEntry {
	out := make([]zipEntry, len(in))
	copy(out, in)
	return out
}

func withoutZipEntry(in []zipEntry, name string) []zipEntry {
	out := make([]zipEntry, 0, len(in))
	for _, e := range in {
		if e.name != name {
			out = append(out, e)
		}
	}
	return out
}

func replaceZipEntry(t *testing.T, in []zipEntry, name string, body []byte) []zipEntry {
	t.Helper()
	out := cloneZipEntries(in)
	for i := range out {
		if out[i].name == name {
			out[i].body = body
			return out
		}
	}
	t.Fatalf("zip entry %q not found", name)
	return nil
}

func appendZipEntry(in []zipEntry, e zipEntry) []zipEntry {
	out := make([]zipEntry, 0, len(in)+1)
	out = append(out, in...)
	out = append(out, e)
	return out
}

func mutateManifest(t *testing.T, in []zipEntry, fn func(*Manifest)) []zipEntry {
	t.Helper()
	out := cloneZipEntries(in)
	for i := range out {
		if out[i].name != manifestName {
			continue
		}
		var man Manifest
		if err := json.Unmarshal(out[i].body, &man); err != nil {
			t.Fatalf("unmarshal manifest: %v", err)
		}
		fn(&man)
		out[i].body = mustTestJSON(t, man)
		return out
	}
	t.Fatalf("manifest entry missing")
	return nil
}

func restoreUploadPath(t *testing.T, ctx context.Context, mgr *Manager, path string) (RestoreResult, error) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open archive %s: %v", path, err)
	}
	defer f.Close()
	return mgr.RestoreUpload(ctx, f)
}

func assertPreRestoreBackup(t *testing.T, env *testEnv, name string) {
	t.Helper()
	path := filepath.Join(env.backupDir, name)
	files, _ := readZipEntries(t, path)
	if string(files[configName]) != mutatedConfig {
		t.Fatalf("pre-restore config = %q", files[configName])
	}
	if string(files["persona/direct.md"]) != "changed-direct" {
		t.Fatalf("pre-restore persona direct = %q", files["persona/direct.md"])
	}
	if string(files["persona/extra.md"]) != "extra-persona" {
		t.Fatalf("pre-restore persona extra = %q", files["persona/extra.md"])
	}
	if _, ok := files["persona/lessons/one.md"]; ok {
		t.Fatal("pre-restore backup unexpectedly contains removed lesson")
	}
	if string(files["stickers/extra.png"]) != "extra-sticker" || string(files["stickers/root.webp"]) != "changed-root" {
		t.Fatal("pre-restore sticker contents mismatch")
	}
	if _, ok := files["stickers/cats/cat.png"]; ok {
		t.Fatal("pre-restore backup unexpectedly contains removed cat sticker")
	}
	if _, ok := files["admin.token"]; ok {
		t.Fatal("pre-restore backup unexpectedly contains admin.token")
	}
	dbBytes, ok := files[databaseName]
	if !ok {
		t.Fatal("pre-restore backup missing database")
	}
	snapPath := filepath.Join(t.TempDir(), "pre-restore.db")
	if err := os.WriteFile(snapPath, dbBytes, 0o600); err != nil {
		t.Fatalf("write pre-restore db: %v", err)
	}
	if err := storage.ValidateDatabase(snapPath); err != nil {
		t.Fatalf("ValidateDatabase(pre-restore): %v", err)
	}
	snapDB, err := storage.Open(snapPath)
	if err != nil {
		t.Fatalf("open pre-restore db: %v", err)
	}
	defer snapDB.Close()
	ctx := context.Background()
	settings, err := snapDB.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("pre-restore LoadSettings: %v", err)
	}
	if string(settings["rules.sticker_level"]) != seedStickerQuiet || string(settings["test.extra"]) != "true" {
		t.Fatalf("pre-restore settings = %v", settings)
	}
	if _, err := snapDB.GetSession(ctx, env.sessionID); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("pre-restore GetSession err = %v, want session.ErrNotFound", err)
	}
}

func TestRestoreReplacesDataAndFiles(t *testing.T) {
	env := newTestEnv(t)
	mgr := env.manager(t)
	ctx := context.Background()

	info, err := mgr.Create(ctx)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	env.mutateAfterBackup(t)
	env.assertMutatedData(t)

	env.clock = env.clock.Add(2 * time.Minute)
	res, err := mgr.Restore(ctx, info.Name)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if res.Source != info.Name || res.PreRestoreBackup == "" || res.PreRestoreBackup == info.Name {
		t.Fatalf("restore result = %+v", res)
	}
	if !strings.HasPrefix(res.PreRestoreBackup, "pre-restore-") {
		t.Fatalf("pre-restore backup name = %q", res.PreRestoreBackup)
	}
	if !res.RestartRequired || res.Files != info.Files || res.DatabaseBytes != info.DatabaseBytes {
		t.Fatalf("restore result = %+v, info = %+v", res, info)
	}
	if !res.RestoredAt.Equal(env.clock) || strings.TrimSpace(res.Message) == "" {
		t.Fatalf("restore result = %+v", res)
	}

	env.assertOriginalData(t)
	env.assertCleanTemp(t)

	list, err := mgr.List()
	if err != nil {
		t.Fatalf("List after restore: %v", err)
	}
	names := map[string]bool{}
	for _, it := range list {
		names[it.Name] = true
	}
	if !names[info.Name] || !names[res.PreRestoreBackup] {
		t.Fatalf("backups after restore = %+v", list)
	}
	assertPreRestoreBackup(t, env, res.PreRestoreBackup)

	// The restored database must accept new writes on the live connection.
	if _, err := env.db.AppendMessage(ctx, env.message("written-after-restore")); err != nil {
		t.Fatalf("AppendMessage after restore: %v", err)
	}
	msgs, err := env.db.ListMessages(ctx, env.sessionID, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 2 || msgs[1].Content != "written-after-restore" {
		t.Fatalf("messages after restore = %+v", msgs)
	}
	if err := env.db.Ping(ctx); err != nil {
		t.Fatalf("Ping after restore: %v", err)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestRestoreUpload(t *testing.T) {
	env := newTestEnv(t)
	mgr := env.manager(t)
	ctx := context.Background()

	info, err := mgr.Create(ctx)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(env.backupDir, info.Name))
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	env.mutateAfterBackup(t)
	env.clock = env.clock.Add(time.Minute)

	res, err := mgr.RestoreUpload(ctx, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("RestoreUpload: %v", err)
	}
	if res.Source != "upload" || res.PreRestoreBackup == "" || !res.RestartRequired || res.Files != info.Files {
		t.Fatalf("upload result = %+v", res)
	}
	env.assertOriginalData(t)
	env.assertCleanTemp(t)
	assertPreRestoreBackup(t, env, res.PreRestoreBackup)

	beforeList, err := mgr.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if _, err := mgr.RestoreUpload(ctx, nil); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("nil upload err = %v, want ErrInvalidArchive", err)
	}
	if _, err := mgr.RestoreUpload(ctx, bytes.NewReader(nil)); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("empty upload err = %v, want ErrInvalidArchive", err)
	}
	if _, err := mgr.RestoreUpload(ctx, bytes.NewReader([]byte("not a zip"))); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("garbage upload err = %v, want ErrInvalidArchive", err)
	}

	small := env.manager(t, func(o *Options) { o.MaxUploadBytes = 16 })
	if _, err := small.RestoreUpload(ctx, bytes.NewReader(make([]byte, 17))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize upload err = %v, want ErrTooLarge", err)
	}
	// Exactly at the limit is accepted by the upload copy and then rejected as
	// an invalid archive, proving the boundary is not off by one.
	if _, err := small.RestoreUpload(ctx, bytes.NewReader(make([]byte, 16))); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("limit boundary upload err = %v, want ErrInvalidArchive", err)
	}

	readBoom := errors.New("read boom")
	if _, err := mgr.RestoreUpload(ctx, errReader{err: readBoom}); !errors.Is(err, readBoom) {
		t.Fatalf("read error = %v, want read boom", err)
	}

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := mgr.RestoreUpload(cctx, bytes.NewReader(data)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled upload err = %v", err)
	}
	if _, err := mgr.Restore(cctx, info.Name); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled restore err = %v", err)
	}
	if _, err := mgr.Create(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled create err = %v", err)
	}

	env.assertOriginalData(t)
	env.assertCleanTemp(t)
	afterList, err := mgr.List()
	if err != nil {
		t.Fatalf("List after failures: %v", err)
	}
	if len(afterList) != len(beforeList) {
		t.Fatalf("failed uploads changed backup list: before=%d after=%d", len(beforeList), len(afterList))
	}
}

func TestRestoreValidationRejectsInvalidArchives(t *testing.T) {
	env := newTestEnv(t)
	mgr := env.manager(t)
	ctx := context.Background()
	dbBytes := env.snapshotDBBytes(t)
	base := baseArchiveEntries(t, dbBytes)

	cases := []struct {
		name string
		make func(t *testing.T, base []zipEntry) []zipEntry
		want error
	}{
		{
			name: "empty zip",
			make: func(t *testing.T, base []zipEntry) []zipEntry { return nil },
			want: ErrInvalidArchive,
		},
		{
			name: "zip slip",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "../evil.txt", body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "nested traversal",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "persona/../../evil.md", body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "absolute path",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "/persona/evil.md", body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "backslash path",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: `persona\evil.md`, body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "colon in path",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "persona/C:evil.md", body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "dot segment",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "./persona/direct.md", body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "double slash",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "persona//direct.md", body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "unknown file",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "evil.txt", body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "unknown directory",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "other/"})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "windows reserved name",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "persona/CON.txt", body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "trailing dot",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "persona/bad.", body: []byte("x")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "symlink entry",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "persona/link.md", body: []byte("target"), mode: os.ModeSymlink | 0o777})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "missing manifest",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return withoutZipEntry(base, manifestName)
			},
			want: ErrInvalidArchive,
		},
		{
			name: "invalid manifest json",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return replaceZipEntry(t, base, manifestName, []byte("{"))
			},
			want: ErrInvalidArchive,
		},
		{
			name: "wrong manifest format",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return mutateManifest(t, base, func(m *Manifest) { m.Format = "other-tool" })
			},
			want: ErrInvalidArchive,
		},
		{
			name: "unsupported manifest version",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return mutateManifest(t, base, func(m *Manifest) { m.Version = FormatVersion + 1 })
			},
			want: ErrInvalidArchive,
		},
		{
			name: "negative manifest count",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return mutateManifest(t, base, func(m *Manifest) { m.Bytes = -1 })
			},
			want: ErrInvalidArchive,
		},
		{
			name: "oversize manifest",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return replaceZipEntry(t, base, manifestName, bytes.Repeat([]byte(" "), defaultMaxManifestBytes+1))
			},
			want: ErrInvalidArchive,
		},
		{
			name: "missing database",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return withoutZipEntry(base, databaseName)
			},
			want: ErrInvalidArchive,
		},
		{
			name: "corrupt database",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return replaceZipEntry(t, base, databaseName, []byte("not a sqlite database"))
			},
			want: ErrInvalidArchive,
		},
		{
			name: "duplicate entry",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "persona/direct.md", body: []byte("dup")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "duplicate entry case insensitive",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "persona/DIRECT.md", body: []byte("dup")})
			},
			want: ErrInvalidArchive,
		},
		{
			name: "file and directory name collision",
			make: func(t *testing.T, base []zipEntry) []zipEntry {
				return appendZipEntry(base, zipEntry{name: "persona/direct.md/"})
			},
			want: ErrInvalidArchive,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTestZip(t, tc.make(t, cloneZipEntries(base)))
			_, err := restoreUploadPath(t, ctx, mgr, path)
			if !errors.Is(err, tc.want) {
				t.Fatalf("RestoreUpload err = %v, want %v", err, tc.want)
			}
			env.assertOriginalData(t)
			env.assertCleanTemp(t)
			list, err := mgr.List()
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(list) != 0 {
				t.Fatalf("failed restore created backups: %+v", list)
			}
		})
	}

	t.Run("entry count limit", func(t *testing.T) {
		small := env.manager(t, func(o *Options) { o.MaxExtractFiles = 5 })
		path := writeTestZip(t, cloneZipEntries(base))
		_, err := restoreUploadPath(t, ctx, small, path)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v, want ErrTooLarge", err)
		}
		env.assertOriginalData(t)
		env.assertCleanTemp(t)
	})

	t.Run("extract byte limit", func(t *testing.T) {
		small := env.manager(t, func(o *Options) { o.MaxExtractBytes = 10 })
		path := writeTestZip(t, cloneZipEntries(base))
		_, err := restoreUploadPath(t, ctx, small, path)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v, want ErrTooLarge", err)
		}
		env.assertOriginalData(t)
		env.assertCleanTemp(t)
	})

	t.Run("compressed entry exceeds extract limit", func(t *testing.T) {
		limit := int64(len(dbBytes)) + 1024
		small := env.manager(t, func(o *Options) { o.MaxExtractBytes = limit })
		entries := appendZipEntry(cloneZipEntries(base), zipEntry{
			name: "persona/big.txt",
			body: bytes.Repeat([]byte("A"), 4096),
		})
		path := writeTestZip(t, entries)
		_, err := restoreUploadPath(t, ctx, small, path)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v, want ErrTooLarge", err)
		}
		env.assertOriginalData(t)
		env.assertCleanTemp(t)
	})

	// A crafted archive that follows the documented layout restores cleanly.
	t.Run("valid crafted archive", func(t *testing.T) {
		path := writeTestZip(t, cloneZipEntries(base))
		res, err := restoreUploadPath(t, ctx, mgr, path)
		if err != nil {
			t.Fatalf("RestoreUpload(valid crafted): %v", err)
		}
		if res.Source != "upload" || res.Files != 4 || res.PreRestoreBackup == "" || !res.RestartRequired {
			t.Fatalf("result = %+v", res)
		}
		env.assertOriginalDB(t)
		assertTestFile(t, env.configPath, "restored: true\n")
		assertTestFile(t, filepath.Join(env.personaDir, "direct.md"), "restored persona")
		assertTestPathMissing(t, filepath.Join(env.personaDir, "lessons", "one.md"))
		assertTestPathMissing(t, filepath.Join(env.personaDir, "nested", "note.txt"))
		assertTestFile(t, filepath.Join(env.stickersDir, "new.png"), "new-sticker")
		assertTestPathMissing(t, filepath.Join(env.stickersDir, "cats", "cat.png"))
		assertTestPathMissing(t, filepath.Join(env.stickersDir, "root.webp"))
		env.assertCleanTemp(t)
		list, err := mgr.List()
		if err != nil || len(list) != 1 {
			t.Fatalf("List after crafted restore = %+v, err=%v", list, err)
		}
	})

}

func TestRestoreKeepsFilesMissingFromArchive(t *testing.T) {
	env := newTestEnv(t)
	mgr := env.manager(t)
	ctx := context.Background()

	origDB := env.snapshotDBBytes(t)
	env.mutateAfterBackup(t)
	env.assertMutatedData(t)

	man := Manifest{
		Format:        FormatName,
		Version:       FormatVersion,
		CreatedAt:     env.clock,
		AppVersion:    "test-ver",
		DatabaseBytes: int64(len(origDB)),
		Files:         1,
		Bytes:         int64(len(origDB)),
	}
	entries := []zipEntry{
		{name: manifestName, body: mustTestJSON(t, man)},
		{name: databaseName, body: origDB},
	}
	path := writeTestZip(t, entries)
	res, err := restoreUploadPath(t, ctx, mgr, path)
	if err != nil {
		t.Fatalf("RestoreUpload minimal: %v", err)
	}
	if res.Files != 1 || res.PreRestoreBackup == "" || !res.RestartRequired {
		t.Fatalf("result = %+v", res)
	}
	env.assertOriginalDB(t)
	env.assertMutatedFiles(t)
	env.assertCleanTemp(t)
	assertPreRestoreBackup(t, env, res.PreRestoreBackup)
}

var errFlakyStore = errors.New("flaky store failure")

type flakyStore struct {
	Store
	snapshotCalls  int
	failSnapshotAt int
	restoreCalls   int
	failRestoreAt  int
	restoreSources []string
}

func (s *flakyStore) SnapshotTo(ctx context.Context, dest string) error {
	s.snapshotCalls++
	if s.failSnapshotAt > 0 && s.snapshotCalls == s.failSnapshotAt {
		return errFlakyStore
	}
	return s.Store.SnapshotTo(ctx, dest)
}

func (s *flakyStore) RestoreFrom(ctx context.Context, src string) error {
	s.restoreCalls++
	s.restoreSources = append(s.restoreSources, src)
	if s.failRestoreAt > 0 && s.restoreCalls == s.failRestoreAt {
		return errFlakyStore
	}
	return s.Store.RestoreFrom(ctx, src)
}

func TestRestoreRollsBackWhenDatabaseRestoreFails(t *testing.T) {
	env := newTestEnv(t)
	store := &flakyStore{Store: env.db}
	mgr := env.manager(t, func(o *Options) { o.Store = store })
	ctx := context.Background()

	info, err := mgr.Create(ctx)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	env.mutateAfterBackup(t)
	env.assertMutatedData(t)

	store.failRestoreAt = store.restoreCalls + 1
	_, err = mgr.Restore(ctx, info.Name)
	if !errors.Is(err, errFlakyStore) {
		t.Fatalf("Restore err = %v, want flaky store failure", err)
	}
	if !strings.Contains(err.Error(), "恢复数据库失败") {
		t.Fatalf("Restore err = %v, want database restore context", err)
	}
	if store.restoreCalls != 2 {
		t.Fatalf("restore calls = %d, want 2", store.restoreCalls)
	}
	if filepath.Base(store.restoreSources[0]) != databaseName || filepath.Base(store.restoreSources[1]) != "rollback.db" {
		t.Fatalf("restore sources = %v", store.restoreSources)
	}

	env.assertMutatedData(t)
	env.assertCleanTemp(t)
	list, err := mgr.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("backups after failed restore = %+v, want original + pre-restore", list)
	}

	// A later restore succeeds and leaves the database usable.
	res, err := mgr.Restore(ctx, info.Name)
	if err != nil {
		t.Fatalf("Restore retry: %v", err)
	}
	if res.PreRestoreBackup == "" || !res.RestartRequired {
		t.Fatalf("retry result = %+v", res)
	}
	env.assertOriginalData(t)
	env.assertCleanTemp(t)
	if err := env.db.Ping(ctx); err != nil {
		t.Fatalf("Ping after retry restore: %v", err)
	}
}

func TestRestoreRollsBackFilesWhenRollbackSnapshotFails(t *testing.T) {
	env := newTestEnv(t)
	store := &flakyStore{Store: env.db}
	mgr := env.manager(t, func(o *Options) { o.Store = store })
	ctx := context.Background()

	info, err := mgr.Create(ctx)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	env.mutateAfterBackup(t)
	env.assertMutatedData(t)

	// Snapshot call +1 is the pre-restore backup; call +2 is the rollback
	// snapshot taken after the files have been swapped in.
	store.failSnapshotAt = store.snapshotCalls + 2
	_, err = mgr.Restore(ctx, info.Name)
	if !errors.Is(err, errFlakyStore) {
		t.Fatalf("Restore err = %v, want flaky store failure", err)
	}
	if !strings.Contains(err.Error(), "保存当前数据库回滚快照失败") {
		t.Fatalf("Restore err = %v, want rollback snapshot context", err)
	}
	if store.restoreCalls != 0 {
		t.Fatalf("restore calls = %d, want 0", store.restoreCalls)
	}
	env.assertMutatedData(t)
	env.assertCleanTemp(t)
	list, err := mgr.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("backups after failed restore = %+v, want original + pre-restore", list)
	}
}

func TestRestoreAbortsWhenPreRestoreBackupFails(t *testing.T) {
	env := newTestEnv(t)
	store := &flakyStore{Store: env.db}
	mgr := env.manager(t, func(o *Options) { o.Store = store })
	ctx := context.Background()

	info, err := mgr.Create(ctx)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	env.mutateAfterBackup(t)
	env.assertMutatedData(t)

	store.failSnapshotAt = store.snapshotCalls + 1
	_, err = mgr.Restore(ctx, info.Name)
	if !errors.Is(err, errFlakyStore) {
		t.Fatalf("Restore err = %v, want flaky store failure", err)
	}
	if !strings.Contains(err.Error(), "创建恢复前自动备份失败") {
		t.Fatalf("Restore err = %v, want pre-restore backup context", err)
	}
	if store.restoreCalls != 0 {
		t.Fatalf("restore calls = %d, want 0", store.restoreCalls)
	}
	env.assertMutatedData(t)
	env.assertCleanTemp(t)
	list, err := mgr.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("backups after aborted restore = %+v, want original only", list)
	}
}
