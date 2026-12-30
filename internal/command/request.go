// Package command implements slash commands handled before the wake stage.
package command

import (
	"context"
	"time"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
)

// Request carries the pipeline context a command needs to execute.
type Request struct {
	Text       string
	SessionKey string
	ChannelID  string
	Scope      channel.Scope
	PeerID     string
	SenderID   string
	SenderName string
	Tier       auth.Tier
	ReplyRef   *channel.ReplyRef
	ReceivedAt time.Time
}

// Executor is implemented by the command router and consumed by the pipeline
// command middleware. Unknown "/xxx" texts return handled=false so they fall
// through as ordinary messages.
type Executor interface {
	Execute(ctx context.Context, req Request) (handled bool, err error)
}
