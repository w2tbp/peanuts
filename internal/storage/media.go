package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"peanuts/internal/media"
)

var _ media.Store = (*DB)(nil)

func (db *DB) FindMedia(ctx context.Context, channelID, urlHash string) (media.Entry, bool, error) {
	var (
		entry   media.Entry
		created int64
		expires sql.NullInt64
	)
	err := db.sql.QueryRowContext(ctx,
		`SELECT id, channel_id, url_hash, path, size, mime, created_at, expires_at
		 FROM media_ledger WHERE channel_id = ? AND url_hash = ?`,
		channelID, urlHash).
		Scan(&entry.ID, &entry.ChannelID, &entry.URLHash, &entry.Path, &entry.Size, &entry.MIME, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return media.Entry{}, false, nil
	}
	if err != nil {
		return media.Entry{}, false, fmt.Errorf("storage: find media: %w", err)
	}
	entry.CreatedAt = unixTime(created)
	if expires.Valid && expires.Int64 > 0 {
		entry.ExpiresAt = unixTime(expires.Int64)
	}
	return entry, true, nil
}

func (db *DB) PutMedia(ctx context.Context, entry media.Entry) error {
	createdAt := entry.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	var expires any
	if !entry.ExpiresAt.IsZero() {
		expires = entry.ExpiresAt.Unix()
	}
	_, err := db.sql.ExecContext(ctx,
		`INSERT INTO media_ledger (channel_id, url_hash, path, size, mime, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(channel_id, url_hash) DO UPDATE SET
		   path = excluded.path,
		   size = excluded.size,
		   mime = excluded.mime,
		   created_at = excluded.created_at,
		   expires_at = excluded.expires_at`,
		entry.ChannelID, entry.URLHash, entry.Path, entry.Size, entry.MIME, createdAt.Unix(), expires)
	if err != nil {
		return fmt.Errorf("storage: put media: %w", err)
	}
	return nil
}

func (db *DB) DeleteMedia(ctx context.Context, id int64) error {
	if _, err := db.sql.ExecContext(ctx, `DELETE FROM media_ledger WHERE id = ?`, id); err != nil {
		return fmt.Errorf("storage: delete media: %w", err)
	}
	return nil
}

func (db *DB) ExpiredMedia(ctx context.Context, now time.Time) ([]media.Entry, error) {
	rows, err := db.sql.QueryContext(ctx,
		`SELECT id, channel_id, url_hash, path, size, mime, created_at, expires_at
		 FROM media_ledger
		 WHERE expires_at IS NOT NULL AND expires_at > 0 AND expires_at <= ?
		 ORDER BY expires_at ASC, id ASC`, now.Unix())
	if err != nil {
		return nil, fmt.Errorf("storage: expired media: %w", err)
	}
	defer rows.Close()
	var out []media.Entry
	for rows.Next() {
		var (
			entry   media.Entry
			created int64
			expires sql.NullInt64
		)
		if err := rows.Scan(&entry.ID, &entry.ChannelID, &entry.URLHash, &entry.Path, &entry.Size, &entry.MIME, &created, &expires); err != nil {
			return nil, fmt.Errorf("storage: scan expired media: %w", err)
		}
		entry.CreatedAt = unixTime(created)
		if expires.Valid && expires.Int64 > 0 {
			entry.ExpiresAt = unixTime(expires.Int64)
		}
		out = append(out, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: expired media rows: %w", err)
	}
	return out, nil
}
