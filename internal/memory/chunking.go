package memory

import (
	"strings"
	"time"
	"unicode/utf8"
)

const maxChunkRunes = 1200

// TranscriptMessage is the minimal transcript row needed for chunking.
type TranscriptMessage struct {
	ID         int64
	Role       string
	SenderID   string
	SenderName string
	Content    string
	CreatedAt  time.Time
}

// ChunkDraft is one chunk produced from a transcript run.
type ChunkDraft struct {
	SeqStart int64
	SeqEnd   int64
	Text     string
	At       time.Time
}

// ChunkOptions tunes ChunkTranscript. Gap <= 0 uses DefaultChunkGap.
type ChunkOptions struct {
	Gap time.Duration
}

// ChunkTranscript groups transcript messages into recallable chunks on turn
// boundaries: a user message always starts a new chunk, a context (group
// background) run forms its own chunk, and assistant replies stay with the
// turn they answer. Long gaps and size limits also split chunks.
func ChunkTranscript(msgs []TranscriptMessage, opts ChunkOptions) []ChunkDraft {
	gap := opts.Gap
	if gap <= 0 {
		gap = DefaultChunkGap
	}

	var (
		out              []ChunkDraft
		curText          strings.Builder
		curLen           int
		curStart, curEnd int64
		curAt            time.Time
		curHasNonContext bool
		lastAt           time.Time
	)
	flush := func() {
		if curText.Len() == 0 {
			return
		}
		out = append(out, ChunkDraft{SeqStart: curStart, SeqEnd: curEnd, Text: curText.String(), At: curAt})
		curText.Reset()
		curLen = 0
		curStart, curEnd = 0, 0
		curAt = time.Time{}
		curHasNonContext = false
	}
	for _, m := range msgs {
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		if !chunkableRole(m.Role) {
			continue
		}
		label := speakerLabel(m)
		line := label + "：" + clipRunes(content, maxChunkRunes)
		lineRunes := utf8.RuneCountInString(line)

		split := curText.Len() == 0 ||
			m.Role == "user" ||
			(m.Role == "context" && curHasNonContext) ||
			(!lastAt.IsZero() && !m.CreatedAt.IsZero() && m.CreatedAt.Sub(lastAt) > gap) ||
			(curLen+1+lineRunes > maxChunkRunes)
		if split {
			flush()
			curStart = m.ID
			curAt = m.CreatedAt
		}
		if curText.Len() > 0 {
			curText.WriteByte('\n')
			curLen++
		}
		curText.WriteString(line)
		curLen += lineRunes
		if curEnd == 0 || m.ID > curEnd {
			curEnd = m.ID
		}
		if m.Role != "context" {
			curHasNonContext = true
		}
		if !m.CreatedAt.IsZero() {
			lastAt = m.CreatedAt
		}
	}
	flush()
	return out
}

func chunkableRole(role string) bool {
	switch role {
	case "user", "assistant", "context":
		return true
	default:
		return false
	}
}

func speakerLabel(m TranscriptMessage) string {
	switch m.Role {
	case "assistant":
		return "助手"
	case "context":
		if n := strings.TrimSpace(m.SenderName); n != "" {
			return "群友(" + n + ")"
		}
		if id := strings.TrimSpace(m.SenderID); id != "" {
			return "群友(" + id + ")"
		}
		return "群友"
	default:
		if n := strings.TrimSpace(m.SenderName); n != "" {
			return n
		}
		if id := strings.TrimSpace(m.SenderID); id != "" {
			return id
		}
		return "对方"
	}
}

func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}
