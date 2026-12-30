package storage

import (
	"context"
	"fmt"
	"time"

	"peanuts/internal/usage"
)

var _ usage.Store = (*DB)(nil)

func (db *DB) RecordUsage(ctx context.Context, r usage.Record) error {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	errFlag := 0
	if r.IsError {
		errFlag = 1
	}
	_, err := db.sql.ExecContext(ctx,
		`INSERT INTO usage_logs (session_id, channel_id, provider, model, input_tokens, output_tokens, cached_tokens, duration_ms, error, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.SessionID, r.ChannelID, r.Provider, r.Model, r.InputTokens, r.OutputTokens, r.CachedTokens, r.DurationMS, errFlag, r.CreatedAt.Unix())
	if err != nil {
		return fmt.Errorf("storage: record usage: %w", err)
	}
	return nil
}
