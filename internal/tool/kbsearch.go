package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"peanuts/internal/auth"
	"peanuts/internal/kb"
)

const maxKBSearchQueryRunes = 300

// KBSearcher is implemented by kb.Service.
type KBSearcher interface {
	Enabled() bool
	Search(ctx context.Context, q kb.Query) (kb.SearchResult, error)
}

// KBSearch queries the external novel/document knowledge base on demand.
type KBSearch struct {
	Searcher     KBSearcher
	DefaultKBFor func(channelID string) string
}

func (KBSearch) Name() string { return "kb_search" }

func (KBSearch) Description() string {
	return "按需检索知识库（小说、设定集、文档等）中的相关片段，返回带 [书名 · 第X章 标题] 来源的原文片段。查询情节或人物关系时请用自然语言短句，查询人名、设定或原话时请保留专有名词；可传入 max_chapter 限制最大章节号以防剧透。若无命中请如实告知用户，不要编造。"
}

func (KBSearch) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"检索查询：查情节/关系用自然语言短句，查人名/设定/原话保留专有名词（最多 300 字）"},"kb_id":{"type":"string","description":"知识库 ID（可选，默认使用当前机器人绑定的知识库）"},"max_chapter":{"type":"integer","description":"防剧透章节上限（可选，仅检索 <= 该章节号的内容，0 表示不限）","minimum":0},"top_k":{"type":"integer","description":"最多返回的片段数（1-30，默认 6）","minimum":1,"maximum":30}},"required":["query"]}`)
}

func (KBSearch) MinTier() auth.Tier { return auth.TierMember }
func (KBSearch) Scopes() []string   { return []string{"both"} }

func (k KBSearch) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Query      string `json:"query"`
		KBID       string `json:"kb_id"`
		MaxChapter int    `json:"max_chapter"`
		TopK       int    `json:"top_k"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("kb_search: invalid args: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return Result{Text: "query 不能为空，请提供检索内容。", IsError: true}, nil
	}
	if utf8.RuneCountInString(query) > maxKBSearchQueryRunes {
		return Result{Text: fmt.Sprintf("query 过长，请控制在 %d 字以内。", maxKBSearchQueryRunes), IsError: true}, nil
	}
	if args.MaxChapter < 0 {
		return Result{Text: "max_chapter 不能为负数。", IsError: true}, nil
	}
	if args.TopK < 0 || args.TopK > kb.MaxTopK {
		return Result{Text: fmt.Sprintf("top_k 必须在 1-%d 之间。", kb.MaxTopK), IsError: true}, nil
	}
	if k.Searcher == nil {
		return Result{Text: "知识库功能不可用。", IsError: true}, nil
	}
	if !k.Searcher.Enabled() {
		return Result{Text: "知识库功能未开启。", IsError: true}, nil
	}

	kbID := strings.TrimSpace(args.KBID)
	if kbID == "" && k.DefaultKBFor != nil {
		kbID = strings.TrimSpace(k.DefaultKBFor(call.ChannelID))
	}
	if kbID == "" {
		kbID = kb.DefaultKBID
	}

	res, err := k.Searcher.Search(ctx, kb.Query{
		KBID:       kbID,
		Text:       query,
		TopK:       args.TopK,
		MaxChapter: args.MaxChapter,
	})
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{Text: "知识库检索失败，请稍后再试。", IsError: true}, nil
	}
	return Result{Text: kb.FormatResult(res), IsError: res.Disabled}, nil
}
