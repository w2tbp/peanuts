package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"peanuts/internal/kb"
)

type stubKBSearcher struct {
	enabled bool
	lastQ   kb.Query
	res     kb.SearchResult
	err     error
}

func (s *stubKBSearcher) Enabled() bool { return s.enabled }
func (s *stubKBSearcher) Search(_ context.Context, q kb.Query) (kb.SearchResult, error) {
	s.lastQ = q
	return s.res, s.err
}

func TestKBSearchTool(t *testing.T) {
	stub := &stubKBSearcher{
		enabled: true,
		res: kb.SearchResult{
			Hits: []kb.Hit{{
				Chunk: kb.Chunk{
					DocTitle:     "三体",
					ChapterNum:   5,
					ChapterTitle: "第五章 射手和农场主",
					Text:         "农场主假说讲述了火鸡科学家的故事。",
				},
			}},
		},
	}
	tl := KBSearch{
		Searcher: stub,
		DefaultKBFor: func(channelID string) string {
			if channelID == "bot-sci" {
				return "scifi"
			}
			return ""
		},
	}

	res, err := tl.Execute(context.Background(), Call{
		ChannelID: "bot-sci",
		Args:      json.RawMessage(`{"query":"农场主假说","max_chapter":10,"top_k":3}`),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error result: %s", res.Text)
	}
	if stub.lastQ.KBID != "scifi" || stub.lastQ.MaxChapter != 10 || stub.lastQ.TopK != 3 {
		t.Errorf("unexpected query passed to searcher: %+v", stub.lastQ)
	}
	if !strings.Contains(res.Text, "[三体 · 第五章 射手和农场主]") {
		t.Errorf("missing formatted header in result: %s", res.Text)
	}

	// Disabled state
	stub.enabled = false
	res, err = tl.Execute(context.Background(), Call{
		Args: json.RawMessage(`{"query":"农场主"}`),
	})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "未开启") {
		t.Errorf("expected disabled error, got res=%+v err=%v", res, err)
	}
}
