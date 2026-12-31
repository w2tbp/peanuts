package kb

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSplitDocumentChapters(t *testing.T) {
	doc := strings.Join([]string{
		"序言：这是一个关于星辰的故事。",
		"",
		"第一章 初遇",
		"林明走进学院大门，风吹过他的衣角。",
		"“你就是新生吗？”苏雪问道。",
		"",
		"第12章 暗潮涌动",
		"夜色降临，古老的钟楼响起十二声钟鸣。",
		"",
		"第一百零三回 终局",
		"一切尘埃落定。",
	}, "\n")

	chunks, chapters := SplitDocument(doc, 500, 100)
	if chapters != 3 {
		t.Fatalf("totalChapters = %d, want 3", chapters)
	}
	if len(chunks) != 4 {
		t.Fatalf("len(chunks) = %d, want 4 (preface + 3 chapters)", len(chunks))
	}
	if chunks[0].ChapterNum != 0 || !strings.Contains(chunks[0].Text, "序言") {
		t.Errorf("chunk 0 = %+v, want chapter 0 preface", chunks[0])
	}
	if chunks[1].ChapterNum != 1 || chunks[1].ChapterTitle != "第一章 初遇" {
		t.Errorf("chunk 1 = %+v, want chapter 1", chunks[1])
	}
	if chunks[2].ChapterNum != 12 || chunks[2].ChapterTitle != "第12章 暗潮涌动" {
		t.Errorf("chunk 2 = %+v, want chapter 12", chunks[2])
	}
	if chunks[3].ChapterNum != 103 || chunks[3].ChapterTitle != "第一百零三回 终局" {
		t.Errorf("chunk 3 = %+v, want chapter 103", chunks[3])
	}
	for i, c := range chunks {
		if c.ChunkIndex != i {
			t.Errorf("chunk[%d].ChunkIndex = %d, want %d", i, c.ChunkIndex, i)
		}
	}
}

func TestSplitDocumentNoChaptersFallback(t *testing.T) {
	doc := "第一段没有章节标题的纯文本内容。\n\n第二段依然没有章节标题。"
	chunks, chapters := SplitDocument(doc, 500, 100)
	if chapters != 0 {
		t.Fatalf("totalChapters = %d, want 0", chapters)
	}
	if len(chunks) != 1 {
		t.Fatalf("len(chunks) = %d, want 1", len(chunks))
	}
	if chunks[0].ChapterNum != 0 || chunks[0].ChapterTitle != "" {
		t.Errorf("chunk 0 = %+v, want chapter 0 with empty title", chunks[0])
	}
}

func TestSplitDocumentOverlapAndWhitespace(t *testing.T) {
	var b strings.Builder
	b.WriteString("第1章 长章节\n\n")
	for i := 0; i < 8; i++ {
		b.WriteString("这是测试段落内容，用来验证相邻切片之间的重叠边界以及自然段切分效果。")
		b.WriteString("“不要截断我们的对话！”她轻声说道。\n\n")
	}
	chunks, chapters := SplitDocument(b.String(), 120, 30)
	if chapters != 1 {
		t.Fatalf("totalChapters = %d, want 1", chapters)
	}
	if len(chunks) < 3 {
		t.Fatalf("expected >= 3 chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if strings.TrimSpace(c.Text) == "" {
			t.Errorf("chunk %d is blank", i)
		}
		if i > 0 {
			// Verify some overlap from previous chunk's tail appears in current chunk.
			prevRunes := []rune(chunks[i-1].Text)
			tail := string(prevRunes[len(prevRunes)-min(15, len(prevRunes)):])
			if !strings.Contains(c.Text, tail) {
				t.Errorf("chunk %d missing overlap tail %q from chunk %d", i, tail, i-1)
			}
		}
		if utf8.RuneCountInString(c.Text) > 200 {
			t.Errorf("chunk %d unexpectedly large: %d runes", i, utf8.RuneCountInString(c.Text))
		}
	}

	emptyChunks, emptyCh := SplitDocument("   \n\t\n  ", 500, 100)
	if len(emptyChunks) != 0 || emptyCh != 0 {
		t.Errorf("blank doc produced chunks=%d chapters=%d, want 0/0", len(emptyChunks), emptyCh)
	}
}

func TestParseChapterNumber(t *testing.T) {
	cases := map[string]int{
		"1":    1,
		"42":   42,
		"一":    1,
		"十":    10,
		"十二":   12,
		"二十三":  23,
		"一百零五": 105,
		"一千两百": 1200,
	}
	for in, want := range cases {
		if got := parseChapterNumber(in); got != want {
			t.Errorf("parseChapterNumber(%q) = %d, want %d", in, got, want)
		}
	}
}
