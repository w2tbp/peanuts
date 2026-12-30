package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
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
	// LimitFn, when set, returns the live ring size so admin changes to
	// agent.history_limit apply without rebuilding the pipeline.
	LimitFn func() int
	Sink    HistorySink
	Log     *slog.Logger
}

// History keeps a per-peer ring buffer of group messages passed through the
// chain. It runs before wake so untriggered group chat remains available as
// context without triggering a reply. Commands never reach this stage.
// Triggered messages are persisted by the agent runtime as role=user (merged
// text for quietwindow batches); only messages wake drops are persisted here
// as role=context via RecordUntriggered, so a triggered message never shows up
// twice or collides on its msg_id.
type History struct {
	limit   int
	limitFn func() int
	sink    HistorySink
	log     *slog.Logger

	mu      sync.Mutex
	buffers map[string][]HistoryItem
}

func NewHistory(opts HistoryOptions) *History {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &History{
		limit:   opts.Limit,
		limitFn: opts.LimitFn,
		sink:    opts.Sink,
		log:     opts.Log,
		buffers: make(map[string][]HistoryItem),
	}
}

func (h *History) currentLimit() int {
	if h.limitFn != nil {
		return h.limitFn()
	}
	return h.limit
}

func (h *History) Name() string { return "history" }

func (h *History) Handle(ctx context.Context, m *Message, next Next) error {
	if h.currentLimit() <= 0 || m.Ev.Kind != channel.KindMessage {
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
	text := sanitizeHistoryContent(m.Ev.Text)
	atts := copyAttachments(m.Ev.Attachments)
	if text != "" || len(atts) > 0 {
		h.append(m.SessionKey, HistoryItem{
			SenderID:    m.Ev.SenderID,
			SenderName:  m.Ev.SenderName,
			Text:        text,
			Attachments: atts,
			MsgID:       msgID,
			At:          m.ReceivedAt,
		})
	}
	return next(ctx, m)
}

// RecordUntriggered persists a group message that wake dropped (role=context).
// The persisted text is the sanitized plain-text copy with attachment labels
// (image/video/file/voice) appended, matching what the history buffer shows.
// It is a no-op when history is disabled, for non-group events, for messages
// with no displayable content, or without a sink; sink errors are logged and
// never break the chain.
func (h *History) RecordUntriggered(ctx context.Context, m *Message) {
	if h == nil || h.currentLimit() <= 0 || h.sink == nil {
		return
	}
	if m == nil || m.Ev.Kind != channel.KindMessage || m.Ev.Scope != channel.ScopeGroup {
		return
	}
	text := historyContextText(m.Ev.Text, m.Ev.Attachments)
	if text == "" {
		return
	}
	out := *m
	out.Ev.Text = text
	if err := h.sink.RecordGroupMessage(ctx, &out); err != nil {
		h.log.Warn("group history persist failed", "session", m.SessionKey, "err", err)
	}
}

// Reset clears the buffered history for sessionKey (used by /new).
func (h *History) Reset(sessionKey string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	delete(h.buffers, sessionKey)
	h.mu.Unlock()
}

func (h *History) append(sessionKey string, item HistoryItem) {
	h.mu.Lock()
	defer h.mu.Unlock()
	buf := h.buffers[sessionKey]
	if item.MsgID != "" {
		for _, it := range buf {
			if it.MsgID == item.MsgID {
				return
			}
		}
	}
	buf = append(buf, item)
	limit := h.currentLimit()
	if limit <= 0 {
		return
	}
	if len(buf) > limit {
		buf = append([]HistoryItem(nil), buf[len(buf)-limit:]...)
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

// historyContextText renders the copy of a message kept for group context:
// face markup is sanitized and each attachment contributes one descriptive
// line, so untriggered chatter about an image/file is not reduced to an empty
// line in later prompts.
func historyContextText(content string, atts []channel.Attachment) string {
	lines := make([]string, 0, len(atts)+1)
	if text := sanitizeHistoryContent(content); text != "" {
		lines = append(lines, text)
	}
	for _, att := range atts {
		if line := historyAttachmentLabel(att); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func historyAttachmentLabel(att channel.Attachment) string {
	switch att.Kind {
	case "image":
		return "[图片]"
	case "video":
		return "[视频]"
	case "voice", "audio":
		if asr := strings.TrimSpace(att.ASRText); asr != "" {
			return "[语音: " + asr + "]"
		}
		return "[语音]"
	default:
		name := strings.TrimSpace(att.Filename)
		if name == "" {
			name = "file"
		}
		if att.Size > 0 {
			return fmt.Sprintf("[文件: %s (%s)]", name, formatBytes(att.Size))
		}
		return "[文件: " + name + "]"
	}
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func copyAttachments(atts []channel.Attachment) []channel.Attachment {
	if len(atts) == 0 {
		return nil
	}
	return append([]channel.Attachment(nil), atts...)
}
