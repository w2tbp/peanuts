package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// LoadSettings returns all dynamic settings stored in SQLite.
func (db *DB) LoadSettings(ctx context.Context) (map[string]json.RawMessage, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT key, value_json FROM settings`)
	if err != nil {
		return nil, fmt.Errorf("storage: load settings: %w", err)
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("storage: scan setting: %w", err)
		}
		if !json.Valid([]byte(v)) {
			continue
		}
		out[k] = json.RawMessage(v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: load settings: %w", err)
	}
	return out, nil
}

func (db *DB) PutSetting(ctx context.Context, key string, value json.RawMessage) error {
	if !json.Valid(value) {
		return fmt.Errorf("storage: setting %q: invalid json", key)
	}
	_, err := db.sql.ExecContext(ctx,
		`INSERT INTO settings(key, value_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		key, string(value), time.Now().Unix())
	if err != nil {
		return fmt.Errorf("storage: put setting %q: %w", key, err)
	}
	return nil
}

func (db *DB) DeleteSetting(ctx context.Context, key string) error {
	if _, err := db.sql.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key); err != nil {
		return fmt.Errorf("storage: delete setting %q: %w", key, err)
	}
	return nil
}

func (db *DB) GetMeta(ctx context.Context, key string) (string, error) {
	var v string
	err := db.sql.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err != nil {
		return "", fmt.Errorf("storage: get meta %q: %w", key, err)
	}
	return v, nil
}

func (db *DB) SetMeta(ctx context.Context, key, value string) error {
	_, err := db.sql.ExecContext(ctx,
		`INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value)
	if err != nil {
		return fmt.Errorf("storage: set meta %q: %w", key, err)
	}
	return nil
}

// UpdateSettings atomically persists a batch of setting upserts and deletes.
func (db *DB) UpdateSettings(ctx context.Context, set map[string]json.RawMessage, unset []string) error {
	if len(set) == 0 && len(unset) == 0 {
		return nil
	}
	keys := make([]string, 0, len(set))
	for k, v := range set {
		if !json.Valid(v) {
			return fmt.Errorf("storage: setting %q: invalid json", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("storage: update settings: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, k := range keys {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings(key, value_json, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			k, string(set[k]), now); err != nil {
			return fmt.Errorf("storage: update setting %q: %w", k, err)
		}
	}
	for _, k := range unset {
		if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, k); err != nil {
			return fmt.Errorf("storage: delete setting %q: %w", k, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("storage: update settings commit: %w", err)
	}
	return nil
}
