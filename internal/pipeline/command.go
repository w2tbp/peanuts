package pipeline

import (
	"context"
	"strings"

	"peanuts/internal/command"
)

// Command short-circuits slash commands before history, wake and quietwindow.
// Unknown "/..." texts return handled=false and continue as ordinary messages.
type Command struct {
	exec command.Executor
}

func NewCommand(exec command.Executor) *Command {
	return &Command{exec: exec}
}

func (c *Command) Name() string { return "command" }

func (c *Command) Handle(ctx context.Context, m *Message, next Next) error {
	if c.exec == nil || !strings.HasPrefix(strings.TrimSpace(m.Ev.Text), "/") {
		return next(ctx, m)
	}
	ref := m.ReplyRef
	if ref == nil {
		ref = m.Ev.ReplyRef
	}
	handled, err := c.exec.Execute(ctx, command.Request{
		Text:       m.Ev.Text,
		SessionKey: m.SessionKey,
		ChannelID:  m.Ev.ChannelID,
		Scope:      m.Ev.Scope,
		PeerID:     m.Ev.PeerID,
		SenderID:   m.Ev.SenderID,
		SenderName: m.Ev.SenderName,
		Tier:       m.SenderTier,
		ReplyRef:   ref.Clone(),
		ReceivedAt: m.ReceivedAt,
	})
	if err != nil {
		return err
	}
	if handled {
		m.Drop = true
		return nil
	}
	return next(ctx, m)
}
