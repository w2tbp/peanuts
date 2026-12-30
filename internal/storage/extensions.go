package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"peanuts/internal/extension"
)

var _ extension.Store = (*DB)(nil)

const extensionCols = `name, spec_json, created_at, updated_at`

func scanExtension(sc rowScanner) (extension.Record, error) {
	var rec extension.Record
	var specJSON string
	var created, updated int64
	if err := sc.Scan(&rec.Name, &specJSON, &created, &updated); err != nil {
		return extension.Record{}, err
	}
	if err := json.Unmarshal([]byte(specJSON), &rec.Spec); err != nil {
		return extension.Record{}, fmt.Errorf("storage: decode extension spec: %w", err)
	}
	if rec.Spec.Name == "" {
		rec.Spec.Name = rec.Name
	}
	rec.CreatedAt = unixTime(created)
	rec.UpdatedAt = unixTime(updated)
	return rec, nil
}

func (db *DB) ListExtensions(ctx context.Context) ([]extension.Record, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT `+extensionCols+` FROM extensions ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("storage: list extensions: %w", err)
	}
	defer rows.Close()
	var out []extension.Record
	for rows.Next() {
		rec, err := scanExtension(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan extension: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: list extensions: %w", err)
	}
	return out, nil
}

func (db *DB) GetExtension(ctx context.Context, name string) (extension.Record, error) {
	rec, err := scanExtension(db.sql.QueryRowContext(ctx, `SELECT `+extensionCols+` FROM extensions WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return extension.Record{}, extension.ErrNotFound
	}
	if err != nil {
		return extension.Record{}, fmt.Errorf("storage: get extension: %w", err)
	}
	return rec, nil
}

func (db *DB) SaveExtension(ctx context.Context, rec extension.Record) error {
	name := rec.Name
	if name == "" {
		name = rec.Spec.Name
	}
	if name == "" {
		return errors.New("storage: extension name is required")
	}
	spec := rec.Spec
	spec.Name = name
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return fmt.Errorf("storage: encode extension spec: %w", err)
	}
	created := rec.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	updated := rec.UpdatedAt
	if updated.IsZero() {
		updated = created
	}
	_, err = db.sql.ExecContext(ctx, `
		INSERT INTO extensions (name, spec_json, created_at, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET spec_json = excluded.spec_json, updated_at = excluded.updated_at`,
		name, string(specJSON), created.Unix(), updated.Unix())
	if err != nil {
		return fmt.Errorf("storage: save extension: %w", err)
	}
	return nil
}

func (db *DB) DeleteExtension(ctx context.Context, name string) error {
	res, err := db.sql.ExecContext(ctx, `DELETE FROM extensions WHERE name = ?`, name)
	if err != nil {
		return fmt.Errorf("storage: delete extension: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("storage: delete extension: %w", err)
	}
	if n == 0 {
		return extension.ErrNotFound
	}
	return nil
}
