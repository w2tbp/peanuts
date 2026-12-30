package usage

import (
	"context"
	"time"
)

type Record struct {
	SessionID    string
	ChannelID    string
	Provider     string
	Model        string
	InputTokens  int
	OutputTokens int
	CachedTokens int
	DurationMS   int
	IsError      bool
	CreatedAt    time.Time
}

type Store interface {
	RecordUsage(ctx context.Context, r Record) error
}

// Totals aggregates a session's recorded token usage.
type Totals struct {
	InputTokens  int
	OutputTokens int
	CachedTokens int
	Turns        int
}

// StatsStore reads aggregated usage for one session.
type StatsStore interface {
	SessionTotals(ctx context.Context, sessionID string) (Totals, error)
}

// DailyStat is one local-calendar day of aggregated usage.
type DailyStat struct {
	Day          string
	Turns        int
	Errors       int
	InputTokens  int
	OutputTokens int
	CachedTokens int
	DurationMS   int64
}

// DailyStore reads per-day usage aggregates in [fromUnix, toUnix).
type DailyStore interface {
	UsageDaily(ctx context.Context, fromUnix, toUnix int64) ([]DailyStat, error)
}
