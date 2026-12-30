package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	sqlite "modernc.org/sqlite"
)

// ErrInvalidDatabase is returned when a file cannot be used as a peanuts
// SQLite database.
var ErrInvalidDatabase = errors.New("storage: invalid sqlite database")

type backupConn interface {
	NewBackup(dstUri string) (*sqlite.Backup, error)
	NewRestore(srcUri string) (*sqlite.Backup, error)
}

// SnapshotTo writes a consistent online copy of the database to dest. The
// destination must not be an existing database; stale files are removed first.
func (db *DB) SnapshotTo(ctx context.Context, dest string) error {
	if db == nil || db.sql == nil {
		return errors.New("storage: database is closed")
	}
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return errors.New("storage: snapshot destination is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("storage: snapshot dir: %w", err)
		}
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return fmt.Errorf("storage: snapshot path: %w", err)
	}
	dest = abs
	for _, p := range []string{dest, dest + "-wal", dest + "-shm", dest + "-journal"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("storage: remove stale snapshot file: %w", err)
		}
	}

	conn, err := db.sql.Conn(ctx)
	if err != nil {
		return fmt.Errorf("storage: snapshot conn: %w", err)
	}
	rawErr := conn.Raw(func(dc any) error {
		bc, ok := dc.(backupConn)
		if !ok {
			return errors.New("storage: sqlite driver does not support online backup")
		}
		b, err := bc.NewBackup(dest)
		if err != nil {
			return fmt.Errorf("storage: snapshot init: %w", err)
		}
		if err := runBackup(b); err != nil {
			return fmt.Errorf("storage: snapshot: %w", err)
		}
		return nil
	})
	closeErr := conn.Close()
	if rawErr != nil {
		return rawErr
	}
	if closeErr != nil {
		return fmt.Errorf("storage: snapshot close: %w", closeErr)
	}
	if err := os.Chmod(dest, 0o600); err != nil {
		return fmt.Errorf("storage: snapshot chmod: %w", err)
	}
	return nil
}

// RestoreFrom replaces the live database contents with the SQLite file at src
// using SQLite's online backup API, then applies any pending migrations.
func (db *DB) RestoreFrom(ctx context.Context, src string) error {
	if db == nil || db.sql == nil {
		return errors.New("storage: database is closed")
	}
	src = strings.TrimSpace(src)
	if src == "" {
		return errors.New("storage: restore source is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("storage: restore source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("storage: restore source must be a regular file")
	}
	abs, err := filepath.Abs(src)
	if err != nil {
		return fmt.Errorf("storage: restore path: %w", err)
	}
	src = abs

	conn, err := db.sql.Conn(ctx)
	if err != nil {
		return fmt.Errorf("storage: restore conn: %w", err)
	}
	rawErr := conn.Raw(func(dc any) error {
		bc, ok := dc.(backupConn)
		if !ok {
			return errors.New("storage: sqlite driver does not support online restore")
		}
		b, err := bc.NewRestore(src)
		if err != nil {
			return fmt.Errorf("storage: restore init: %w", err)
		}
		if err := runBackup(b); err != nil {
			return fmt.Errorf("storage: restore: %w", err)
		}
		return nil
	})
	closeErr := conn.Close()
	if rawErr != nil {
		return rawErr
	}
	if closeErr != nil {
		return fmt.Errorf("storage: restore close: %w", closeErr)
	}
	if err := db.migrate(ctx); err != nil {
		return fmt.Errorf("storage: restore migrate: %w", err)
	}
	return nil
}

func runBackup(b *sqlite.Backup) error {
	for {
		more, err := b.Step(-1)
		if err != nil {
			_ = b.Finish()
			return err
		}
		if !more {
			return b.Finish()
		}
	}
}

// ValidateDatabase checks that path is a healthy standalone SQLite database
// created by peanuts (it has a schema_migrations table).
func ValidateDatabase(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("%w: empty path", ErrInvalidDatabase)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidDatabase, err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("%w: not a non-empty regular file", ErrInvalidDatabase)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidDatabase, err)
	}
	dsn := "file:" + filepath.ToSlash(abs) + "?mode=ro&immutable=1&_pragma=query_only(1)"
	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidDatabase, err)
	}
	defer sqldb.Close()
	sqldb.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := sqldb.PingContext(ctx); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidDatabase, err)
	}
	rows, err := sqldb.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidDatabase, err)
	}
	var results []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			_ = rows.Close()
			return fmt.Errorf("%w: %v", ErrInvalidDatabase, err)
		}
		results = append(results, s)
		if len(results) > 5 {
			break
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("%w: %v", ErrInvalidDatabase, err)
	}
	_ = rows.Close()
	if len(results) != 1 || results[0] != "ok" {
		return fmt.Errorf("%w: integrity check failed", ErrInvalidDatabase)
	}
	var n int
	if err := sqldb.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&n); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidDatabase, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: missing schema_migrations table", ErrInvalidDatabase)
	}
	return nil
}
