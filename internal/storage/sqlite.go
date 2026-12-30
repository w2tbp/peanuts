package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// DB is the single owner of the SQLite connection in the process.
type DB struct {
	sql  *sql.DB
	path string
	fts  bool
}

// Open opens (creating if needed) the SQLite database at path, applies
// pragmas and runs pending migrations.
func Open(path string) (*DB, error) {
	dsn := path
	if path != ":memory:" {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("storage: create data dir: %w", err)
			}
		}
		pragmas := "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
		dsn = "file:" + filepath.ToSlash(path) + "?" + pragmas
	}

	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("storage: open: %w", err)
	}
	// One connection keeps :memory: databases consistent and serializes writes.
	sqldb.SetMaxOpenConns(1)
	sqldb.SetConnMaxLifetime(0)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sqldb.PingContext(ctx); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("storage: ping: %w", err)
	}
	db := &DB{sql: sqldb, path: path}
	if err := db.migrate(ctx); err != nil {
		sqldb.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) Close() error { return db.sql.Close() }

func (db *DB) Path() string { return db.path }

// FTSEnabled reports whether the FTS5 trigram migration was applied.
func (db *DB) FTSEnabled() bool { return db.fts }

func (db *DB) Ping(ctx context.Context) error { return db.sql.PingContext(ctx) }

type migration struct {
	version  int
	name     string
	sql      string
	optional bool // e.g. FTS5 may be unavailable on some builds
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("storage: read migrations: %w", err)
	}
	out := make([]migration, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		base := strings.TrimSuffix(e.Name(), ".sql")
		idx := strings.IndexByte(base, '_')
		if idx <= 0 {
			return nil, fmt.Errorf("storage: migration %s must start with numeric version", e.Name())
		}
		v, err := strconv.Atoi(base[:idx])
		if err != nil {
			return nil, fmt.Errorf("storage: migration %s: bad version: %w", e.Name(), err)
		}
		raw, err := migrationsFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, fmt.Errorf("storage: read migration %s: %w", e.Name(), err)
		}
		out = append(out, migration{
			version:  v,
			name:     e.Name(),
			sql:      string(raw),
			optional: strings.Contains(base, "_fts"),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

func (db *DB) migrate(ctx context.Context) error {
	if _, err := db.sql.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("storage: create schema_migrations: %w", err)
	}
	migs, err := loadMigrations()
	if err != nil {
		return err
	}
	for _, m := range migs {
		var n int
		if err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, m.version).Scan(&n); err != nil {
			return fmt.Errorf("storage: check migration %s: %w", m.name, err)
		}
		if n > 0 {
			continue
		}
		if err := db.applyMigration(ctx, m); err != nil {
			if m.optional {
				// Record as skipped so we do not retry every startup.
				if _, e := db.sql.ExecContext(ctx,
					`INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)`,
					m.version, m.name+" (skipped)", time.Now().Unix()); e != nil {
					return fmt.Errorf("storage: record skipped migration %s: %w", m.name, e)
				}
				continue
			}
			return err
		}
	}
	var applied, skipped int
	if err := db.sql.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE name LIKE '%\_fts.sql' ESCAPE '\'`).Scan(&applied); err != nil {
		return fmt.Errorf("storage: check fts migration: %w", err)
	}
	if err := db.sql.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE name LIKE '%\_fts.sql (skipped)' ESCAPE '\'`).Scan(&skipped); err != nil {
		return fmt.Errorf("storage: check fts migration: %w", err)
	}
	db.fts = applied > 0 && skipped == 0
	return nil
}

func (db *DB) applyMigration(ctx context.Context, m migration) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("storage: begin migration %s: %w", m.name, err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return fmt.Errorf("storage: migration %s: %w", m.name, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)`,
		m.version, m.name, time.Now().Unix()); err != nil {
		return fmt.Errorf("storage: record migration %s: %w", m.name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("storage: commit migration %s: %w", m.name, err)
	}
	return nil
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is unrecoverable for unique IDs.
		panic(fmt.Sprintf("storage: crypto/rand: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func unixTime(sec int64) time.Time {
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}
