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
