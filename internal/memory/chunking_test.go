package memory

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestChunkTranscriptTurnAndContextBoundaries(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	msgs := []TranscriptMessage{
		{ID: 1, Role: "context", SenderID: "x", SenderName: "阿强", Content: "群友聊天背景", CreatedAt: base},
		{ID: 2, Role: "context", SenderID: "y", SenderName: "小美", Content: "继续背景", CreatedAt: base.Add(time.Second)},
		{ID: 3, Role: "user", SenderID: "u1", SenderName: "小明", Content: "今天天气如何", CreatedAt: base.Add(2 * time.Second)},
		{ID: 4, Role: "assistant", Content: "晴天", CreatedAt: base.Add(3 * time.Second)},
		{ID: 5, Role: "tool", Content: "ignored tool output", CreatedAt: base.Add(4 * time.Second)},
		{ID: 6, Role: "summary", Content: "ignored summary", CreatedAt: base.Add(5 * time.Second)},
		{ID: 7, Role: "user", SenderID: "u1", SenderName: "小明", Content: "那明天呢", CreatedAt: base.Add(6 * time.Second)},
		{ID: 8, Role: "assistant", Content: "多云", CreatedAt: base.Add(7 * time.Second)},
	}
	got := ChunkTranscript(msgs, ChunkOptions{})
	if len(got) != 3 {
		t.Fatalf("got %d chunks, want 3: %+v", len(got), got)
	}
	// context runs merge together until a non-context message arrives
	if got[0].SeqStart != 1 || got[0].SeqEnd != 2 || !strings.Contains(got[0].Text, "群友(阿强)：群友聊天背景") || !strings.Contains(got[0].Text, "群友(小美)：继续背景") {
		t.Errorf("chunk 0 = %+v", got[0])
	}
	if got[1].SeqStart != 3 || got[1].SeqEnd != 4 || got[1].Text != "小明：今天天气如何\n助手：晴天" {
		t.Errorf("chunk 1 = %+v", got[1])
	}
	if !got[1].At.Equal(base.Add(2 * time.Second)) {
		t.Errorf("chunk 1 at = %v", got[1].At)
	}
	if got[2].SeqStart != 7 || got[2].SeqEnd != 8 || got[2].Text != "小明：那明天呢\n助手：多云" {
		t.Errorf("chunk 2 = %+v", got[2])
	}
}

func TestChunkTranscriptGapSplits(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	msgs := []TranscriptMessage{
		{ID: 1, Role: "assistant", Content: "a", CreatedAt: base},
		{ID: 2, Role: "assistant", Content: "b", CreatedAt: base.Add(10 * time.Minute)},
		{ID: 3, Role: "assistant", Content: "c", CreatedAt: base.Add(41 * time.Minute)},
	}
	got := ChunkTranscript(msgs, ChunkOptions{})
	if len(got) != 2 {
		t.Fatalf("got %d chunks, want 2: %+v", len(got), got)
	}
	if got[0].SeqStart != 1 || got[0].SeqEnd != 2 || got[1].SeqStart != 3 || got[1].SeqEnd != 3 {
		t.Errorf("unexpected split: %+v", got)
	}
	// custom gap 5m splits at 10m
	got = ChunkTranscript(msgs, ChunkOptions{Gap: 5 * time.Minute})
	if len(got) != 3 {
		t.Fatalf("custom gap: got %d chunks, want 3", len(got))
	}
}

func TestChunkTranscriptContextAfterTurnStartsNewChunk(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	msgs := []TranscriptMessage{
		{ID: 1, Role: "user", SenderID: "u1", Content: "在吗", CreatedAt: base},
		{ID: 2, Role: "context", SenderID: "g1", Content: "群里有人说话", CreatedAt: base.Add(time.Second)},
		{ID: 3, Role: "context", SenderID: "g2", Content: "又一句", CreatedAt: base.Add(2 * time.Second)},
	}
	got := ChunkTranscript(msgs, ChunkOptions{})
	if len(got) != 2 {
		t.Fatalf("got %d chunks, want 2: %+v", len(got), got)
	}
	if !strings.HasPrefix(got[1].Text, "群友(g1)：群里有人说话") || !strings.Contains(got[1].Text, "群友(g2)：又一句") {
		t.Errorf("context chunk = %+v", got[1])
	}
}

func TestChunkTranscriptSizeCap(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	long := strings.Repeat("雨", 900)
	msgs := []TranscriptMessage{
		{ID: 1, Role: "assistant", Content: long, CreatedAt: base},
		{ID: 2, Role: "assistant", Content: long, CreatedAt: base.Add(time.Second)},
		{ID: 3, Role: "assistant", Content: long, CreatedAt: base.Add(2 * time.Second)},
	}
	got := ChunkTranscript(msgs, ChunkOptions{})
	if len(got) != 3 {
		t.Fatalf("got %d chunks, want 3", len(got))
	}
	for i, d := range got {
		if n := utf8.RuneCountInString(d.Text); n > maxChunkRunes+10 {
			t.Errorf("chunk %d has %d runes, want ~<=%d", i, n, maxChunkRunes)
		}
	}
}

func TestChunkTranscriptLongLineClipAndLabels(t *testing.T) {
	long := strings.Repeat("a", 1500)
	got := ChunkTranscript([]TranscriptMessage{
		{ID: 5, Role: "user", SenderID: "raw-id", Content: long},
	}, ChunkOptions{})
	if len(got) != 1 {
		t.Fatalf("got %d chunks", len(got))
	}
	if !strings.HasPrefix(got[0].Text, "raw-id：") {
		t.Errorf("expected id label fallback, got prefix %q", got[0].Text[:20])
	}
	if n := utf8.RuneCountInString(got[0].Text); n > maxChunkRunes+10 {
		t.Errorf("clipped line too long: %d", n)
	}
	if !strings.HasSuffix(got[0].Text, "…") {
		t.Errorf("clipped line should end with ellipsis")
	}
	// role user with no name or id keeps generic label
	got = ChunkTranscript([]TranscriptMessage{{ID: 1, Role: "user", Content: "hi"}}, ChunkOptions{})
	if len(got) != 1 || got[0].Text != "对方：hi" {
		t.Errorf("generic label = %+v", got)
	}
}

func TestChunkTranscriptSkipsEmptyAndUnsupported(t *testing.T) {
	got := ChunkTranscript([]TranscriptMessage{
		{ID: 1, Role: "system", Content: "sys"},
		{ID: 2, Role: "user", Content: "   "},
		{ID: 3, Role: "assistant", Content: ""},
	}, ChunkOptions{})
	if len(got) != 0 {
		t.Fatalf("expected no chunks, got %+v", got)
	}
}
