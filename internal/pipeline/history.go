package pipeline

import (
	"context"
	"log/slog"
	"sync"

	"peanuts/internal/channel"
)

// HistorySink persists untriggered group messages (role=context) so they are
// not lost across restarts.
type HistorySink interface {
	RecordGroupMessage(ctx context.Context, m *Message) error
}

type HistoryOptions struct {
	Limit int // per-peer ring size; <= 0 disables history entirely
	Sink  HistorySink
	Log   *slog.Logger
}

// History keeps a per-peer ring buffer of group messages passed through the
// chain. It runs before wake so untriggered group chat remains available as
// context without triggering a reply. Commands never reach this stage.
// Triggered messages are persisted by the agent runtime as role=user (merged
// text for quietwindow batches); only messages wake drops are persisted here
// as role=context via RecordUntriggered, so a triggered message never shows up
// twice or collides on its msg_id.
type History struct {
	limit int
	sink  HistorySink
	log   *slog.Logger

	mu      sync.Mutex
	buffers map[string][]HistoryItem
}

func NewHistory(opts HistoryOptions) *History {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &History{
		limit:   opts.Limit,
		sink:    opts.Sink,
		log:     opts.Log,
		buffers: make(map[string][]HistoryItem),
	}
}

func (h *History) Name() string { return "history" }

func (h *History) Handle(ctx context.Context, m *Message, next Next) error {
	if h.limit <= 0 || m.Ev.Kind != channel.KindMessage {
		return next(ctx, m)
	}
	// Only group chats need a pipeline-level context buffer; c2c context comes
	// from the session transcript.
	if m.Ev.Scope != channel.ScopeGroup {
		return next(ctx, m)
	}

	prior := h.Snapshot(m.SessionKey)
	m.History = prior

	ref := m.ReplyRef
	if ref == nil {
		ref = m.Ev.ReplyRef
	}
	msgID := ""
	if ref != nil {
		msgID = ref.MsgID
	}
	h.append(m.SessionKey, HistoryItem{
		SenderID:   m.Ev.SenderID,
		SenderName: m.Ev.SenderName,
		Text:       m.Ev.Text,
		MsgID:      msgID,
		At:         m.ReceivedAt,
	})
	return next(ctx, m)
}

// RecordUntriggered persists a group message that wake dropped (role=context).
// It is a no-op when history is disabled, for non-group events, or without a
// sink; sink errors are logged and never break the chain.
func (h *History) RecordUntriggered(ctx context.Context, m *Message) {
	if h == nil || h.limit <= 0 || h.sink == nil {
		return
	}
	if m == nil || m.Ev.Kind != channel.KindMessage || m.Ev.Scope != channel.ScopeGroup {
		return
	}
	if err := h.sink.RecordGroupMessage(ctx, m); err != nil {
		h.log.Warn("group history persist failed", "session", m.SessionKey, "err", err)
	}
}

func (h *History) append(sessionKey string, item HistoryItem) {
	h.mu.Lock()
	defer h.mu.Unlock()
	buf := append(h.buffers[sessionKey], item)
	if len(buf) > h.limit {
		buf = append([]HistoryItem(nil), buf[len(buf)-h.limit:]...)
	}
	h.buffers[sessionKey] = buf
}

// Snapshot returns a copy of the buffered history for sessionKey, oldest first.
func (h *History) Snapshot(sessionKey string) []HistoryItem {
	h.mu.Lock()
	defer h.mu.Unlock()
	buf := h.buffers[sessionKey]
	if len(buf) == 0 {
		return nil
	}
	return append([]HistoryItem(nil), buf...)
}
