package pipeline

import (
	"context"
	"strings"
)

// triggerStage finalizes the message before Chain.Run emits the Trigger: it
// copies the inbound reply anchor and guarantees a non-empty TriggerText.
type triggerStage struct{}

// NewTrigger returns the final "trigger" middleware.
func NewTrigger() Middleware { return triggerStage{} }

func (triggerStage) Name() string { return "trigger" }

func (triggerStage) Handle(ctx context.Context, m *Message, next Next) error {
	if m.ReplyRef == nil && m.Ev.ReplyRef != nil {
		m.ReplyRef = m.Ev.ReplyRef.Clone()
	}
	if m.TriggerText == "" {
		m.TriggerText = strings.TrimSpace(m.Ev.Text)
	}
	return next(ctx, m)
}
