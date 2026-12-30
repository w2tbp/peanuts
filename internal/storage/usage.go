package storage

import (
	"context"
	"fmt"
	"time"

	"peanuts/internal/usage"
)

var (
	_ usage.Store      = (*DB)(nil)
	_ usage.StatsStore = (*DB)(nil)
)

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

// SessionTotals returns aggregated token usage for one session.
func (db *DB) SessionTotals(ctx context.Context, sessionID string) (usage.Totals, error) {
	var t usage.Totals
	err := db.sql.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0), COALESCE(SUM(cached_tokens), 0), COUNT(*)
		 FROM usage_logs WHERE session_id = ?`, sessionID).
		Scan(&t.InputTokens, &t.OutputTokens, &t.CachedTokens, &t.Turns)
	if err != nil {
		return usage.Totals{}, fmt.Errorf("storage: session totals: %w", err)
	}
	return t, nil
}
