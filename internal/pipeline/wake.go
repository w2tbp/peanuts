package pipeline

import (
	"context"
	"strings"

	"peanuts/internal/channel"
)

// WakeOptions configures group wake rules. P0 only supports @ triggers; P1
// adds the two-level wake-word engine.
type WakeOptions struct {
	// Active reports whether (sessionKey, senderID) currently sits inside an
	// active quietwindow batch: such follow-up fragments pass even without @.
	Active func(sessionKey, senderID string) bool
}

// Wake decides whether a message triggers the agent. C2C always triggers;
// group messages require an @mention (or an active quietwindow batch).
// Untriggered messages are dropped here: no attachment download, no timer,
// no session queue entry — only the history entry recorded earlier remains.
type Wake struct {
	active func(sessionKey, senderID string) bool
}

func NewWake(opts WakeOptions) *Wake {
	return &Wake{active: opts.Active}
}

func (w *Wake) Name() string { return "wake" }

func (w *Wake) Handle(ctx context.Context, m *Message, next Next) error {
	if m.Ev.Kind != channel.KindMessage {
		m.Drop = true
		return nil
	}
	text := strings.TrimSpace(m.Ev.Text)
	switch m.Ev.Scope {
	case channel.ScopeC2C:
		m.TriggerText = text
		return next(ctx, m)
	case channel.ScopeGroup:
		if m.Ev.AtBot || (w.active != nil && w.active(m.SessionKey, m.Ev.SenderID)) {
			m.TriggerText = text
			return next(ctx, m)
		}
		m.Drop = true
		return nil
	default:
		m.Drop = true
		return nil
	}
}
