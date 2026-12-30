package storage

import (
	"context"
	"fmt"

	"peanuts/internal/usage"
)

var _ usage.DailyStore = (*DB)(nil)

// UsageDaily aggregates usage_logs per local calendar day in [fromUnix, toUnix).
func (db *DB) UsageDaily(ctx context.Context, fromUnix, toUnix int64) ([]usage.DailyStat, error) {
	rows, err := db.sql.QueryContext(ctx,
		`SELECT date(created_at, 'unixepoch', 'localtime') AS day,
		        COUNT(*),
		        COALESCE(SUM(error), 0),
		        COALESCE(SUM(input_tokens), 0),
		        COALESCE(SUM(output_tokens), 0),
		        COALESCE(SUM(cached_tokens), 0),
		        COALESCE(SUM(duration_ms), 0)
		 FROM usage_logs
		 WHERE created_at >= ? AND created_at < ?
		 GROUP BY day
		 ORDER BY day ASC`, fromUnix, toUnix)
	if err != nil {
		return nil, fmt.Errorf("storage: usage daily: %w", err)
	}
	defer rows.Close()
	var out []usage.DailyStat
	for rows.Next() {
		var d usage.DailyStat
		if err := rows.Scan(&d.Day, &d.Turns, &d.Errors, &d.InputTokens, &d.OutputTokens, &d.CachedTokens, &d.DurationMS); err != nil {
			return nil, fmt.Errorf("storage: scan usage daily: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: iterate usage daily: %w", err)
	}
	return out, nil
}
