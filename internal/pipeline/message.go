// Package pipeline implements the fixed-order inbound message middleware chain.
package pipeline

import (
	"context"
	"errors"
	"time"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/session"
)

// Message is the mutable context carried through the middleware chain.
type Message struct {
	Ev          channel.Event
	SessionKey  string
	SenderTier  auth.Tier
	Allowed     bool
	AccessMode  string // open | allowlist, set by access middleware
	Drop        bool   // stop the chain and produce no trigger
	SilentDrop  bool   // blacklisted/unauthorized: no output, no persistence
	TriggerText string
	History     []HistoryItem  // recent prior group history, excluding the current message
	Fragments   []FragmentView // per-fragment views when a quietwindow batch was merged
	ReplyRef    *channel.ReplyRef
	ReceivedAt  time.Time
}

// HistoryItem is one line of the per-peer group history ring buffer.
type HistoryItem struct {
	SenderID    string
	SenderName  string
	Text        string
	Attachments []channel.Attachment
	MsgID       string
	At          time.Time
}

// Trigger is emitted when a message passed every stage and should be handed to
// the session manager / agent runtime.
type Trigger struct {
	SessionKey string
	Message    *Message
}

// Middleware handles one stage. It either calls next to continue or sets
// Drop/SilentDrop and returns without calling next.
type Middleware interface {
	Name() string
	Handle(ctx context.Context, m *Message, next Next) error
}

// Next invokes the remainder of the chain.
type Next func(ctx context.Context, m *Message) error

// Chain is an immutable, ordered list of middlewares.
type Chain struct {
	mws []Middleware
}

func NewChain(mws ...Middleware) *Chain {
	list := make([]Middleware, 0, len(mws))
	for _, mw := range mws {
		if mw != nil {
			list = append(list, mw)
		}
	}
	return &Chain{mws: list}
}

// Middlewares returns the configured middleware names in order (for status/diagnostics).
func (c *Chain) Middlewares() []string {
	out := make([]string, len(c.mws))
	for i, mw := range c.mws {
		out[i] = mw.Name()
	}
	return out
}

// Run executes the chain. It returns (nil, nil) when the message was dropped or
// silently dropped at any stage.
func (c *Chain) Run(ctx context.Context, init *Message) (*Trigger, error) {
	if init == nil {
		return nil, errors.New("pipeline: nil message")
	}
	if init.SessionKey == "" {
		init.SessionKey = session.Key{
			ChannelID: init.Ev.ChannelID,
			Scope:     init.Ev.Scope,
			PeerID:    init.Ev.PeerID,
		}.String()
	}
	if init.ReceivedAt.IsZero() {
		init.ReceivedAt = init.Ev.ReceivedAt
	}
	if init.ReceivedAt.IsZero() {
		init.ReceivedAt = time.Now()
	}

	var last *Message
	var invoke func(i int, msg *Message) error
	invoke = func(i int, msg *Message) error {
		last = msg
		if msg.Drop || msg.SilentDrop || i >= len(c.mws) {
			return nil
		}
		return c.mws[i].Handle(ctx, msg, func(ctx context.Context, nextMsg *Message) error {
			if nextMsg == nil {
				nextMsg = msg
			}
			return invoke(i+1, nextMsg)
		})
	}
	if err := invoke(0, init); err != nil {
		return nil, err
	}
	if last == nil || last.Drop || last.SilentDrop {
		return nil, nil
	}
	return &Trigger{SessionKey: last.SessionKey, Message: last}, nil
}
