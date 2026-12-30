package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

func TestSnapshotRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "peanuts.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	if err := db.PutSetting(ctx, "rules.sticker_level", json.RawMessage(`"active"`)); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}
	sess, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("GetOrCreateSession: %v", err)
	}
	if _, err := db.AppendMessage(ctx, messageForTest(sess.ID, "before")); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	snapshot := filepath.Join(dir, "snap", "snapshot.db")
	if err := db.SnapshotTo(ctx, snapshot); err != nil {
		t.Fatalf("SnapshotTo: %v", err)
	}
	if err := ValidateDatabase(snapshot); err != nil {
		t.Fatalf("ValidateDatabase(snapshot): %v", err)
	}

	// Mutate the live database after the snapshot.
	if err := db.PutSetting(ctx, "rules.sticker_level", json.RawMessage(`"quiet"`)); err != nil {
		t.Fatalf("PutSetting mutate: %v", err)
	}
	if _, err := db.AppendMessage(ctx, messageForTest(sess.ID, "after")); err != nil {
		t.Fatalf("AppendMessage mutate: %v", err)
	}
	if err := db.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	if err := db.RestoreFrom(ctx, snapshot); err != nil {
		t.Fatalf("RestoreFrom: %v", err)
	}
	settings, err := db.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if string(settings["rules.sticker_level"]) != `"active"` {
		t.Fatalf("restored setting = %s", settings["rules.sticker_level"])
	}
	got, err := db.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession after restore: %v", err)
	}
	if got.ID != sess.ID {
		t.Fatalf("restored session = %+v", got)
	}
	msgs, err := db.ListMessages(ctx, sess.ID, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "before" {
		t.Fatalf("restored messages = %+v", msgs)
	}
	if !db.FTSEnabled() {
		t.Fatalf("FTS should remain enabled after restore")
	}
	// The restored database must accept new writes on the same connection.
	if err := db.PutSetting(ctx, "rules.sticker_level", json.RawMessage(`"normal"`)); err != nil {
		t.Fatalf("PutSetting after restore: %v", err)
	}
	if _, err := db.AppendMessage(ctx, messageForTest(sess.ID, "written-after-restore")); err != nil {
		t.Fatalf("AppendMessage after restore: %v", err)
	}
	if err := db.Ping(ctx); err != nil {
		t.Fatalf("Ping after restore: %v", err)
	}
}

func TestValidateDatabaseRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	garbage := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, []byte("this is not a sqlite database"), 0o600); err != nil {
		t.Fatalf("write garbage: %v", err)
	}
	if err := ValidateDatabase(garbage); !errors.Is(err, ErrInvalidDatabase) {
		t.Fatalf("garbage err = %v, want ErrInvalidDatabase", err)
	}

	empty := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatalf("write empty: %v", err)
	}
	if err := ValidateDatabase(empty); !errors.Is(err, ErrInvalidDatabase) {
		t.Fatalf("empty err = %v, want ErrInvalidDatabase", err)
	}
	if err := ValidateDatabase(filepath.Join(dir, "missing.db")); !errors.Is(err, ErrInvalidDatabase) {
		t.Fatalf("missing err = %v, want ErrInvalidDatabase", err)
	}

	// A valid SQLite file without peanuts' schema_migrations table is rejected.
	foreign := filepath.Join(dir, "foreign.db")
	sqldb, err := sql.Open("sqlite", "file:"+filepath.ToSlash(foreign))
	if err != nil {
		t.Fatalf("open foreign: %v", err)
	}
	if _, err := sqldb.ExecContext(ctx, `CREATE TABLE t (x INTEGER)`); err != nil {
		t.Fatalf("create foreign table: %v", err)
	}
	_ = sqldb.Close()
	if err := ValidateDatabase(foreign); !errors.Is(err, ErrInvalidDatabase) {
		t.Fatalf("foreign err = %v, want ErrInvalidDatabase", err)
	}

	db := openTestDB(t)
	snap := filepath.Join(t.TempDir(), "valid-snapshot.db")
	if err := db.SnapshotTo(ctx, snap); err != nil {
		t.Fatalf("SnapshotTo: %v", err)
	}
	if err := ValidateDatabase(snap); err != nil {
		t.Fatalf("valid snapshot err = %v", err)
	}
}

func TestRestoreFromInvalidSourceKeepsData(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := db.PutSetting(ctx, "rules.sticker_level", json.RawMessage(`"active"`)); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.db")
	if err := os.WriteFile(bad, []byte("not sqlite"), 0o600); err != nil {
		t.Fatalf("write bad: %v", err)
	}
	if err := db.RestoreFrom(ctx, bad); err == nil {
		t.Fatal("RestoreFrom(bad) succeeded, want error")
	}
	settings, err := db.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if string(settings["rules.sticker_level"]) != `"active"` {
		t.Fatalf("data changed after failed restore: %s", settings["rules.sticker_level"])
	}
	// Missing and directory sources fail cleanly.
	if err := db.RestoreFrom(ctx, filepath.Join(t.TempDir(), "nope.db")); err == nil {
		t.Fatal("RestoreFrom(missing) succeeded")
	}
	if err := db.RestoreFrom(ctx, t.TempDir()); err == nil {
		t.Fatal("RestoreFrom(dir) succeeded")
	}
	// Canceled context fails without touching data.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.RestoreFrom(cctx, bad); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled restore err = %v", err)
	}
	if err := db.SnapshotTo(cctx, filepath.Join(t.TempDir(), "x.db")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled snapshot err = %v", err)
	}
	if err := db.SnapshotTo(ctx, ""); err == nil {
		t.Fatal("SnapshotTo(empty) succeeded")
	}
}

func messageForTest(sessionID, content string) session.Message {
	return session.Message{ChannelID: "qq-main", SessionID: sessionID, Epoch: 0, Role: "user", Content: content}
}
