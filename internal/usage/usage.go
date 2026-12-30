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
