package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"peanuts/internal/auth"
	"peanuts/internal/memory"
)

const maxMemorySearchQueryRunes = 200

// FactSearcher is implemented by memory.Service; the tool depends on this
// narrow interface so attribution stays in the memory layer.
type FactSearcher interface {
	Enabled() bool
	SearchFacts(ctx context.Context, q memory.Query) ([]memory.Fact, error)
}

// MemorySearch queries facts/notes stored for the current conversation peer.
type MemorySearch struct {
	Searcher FactSearcher
}

func (MemorySearch) Name() string { return "memory_search" }

func (MemorySearch) Description() string {
	return "检索之前用 memory_note 记在当前聊天对象（同一私聊对象或同一群）名下的笔记与事实，按重要度排序返回。只返回当前会话的记录，不会跨会话泄露；query 用简短关键词（最多 200 字）。没有查到就如实说明，不要编造。"
}

func (MemorySearch) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"检索关键词或短语，尽量简短（最多 200 字）"},"top_k":{"type":"integer","description":"最多返回的笔记数（1-50，默认 6）","minimum":1,"maximum":50}},"required":["query"]}`)
}

func (MemorySearch) MinTier() auth.Tier { return auth.TierOwner }
func (MemorySearch) Scopes() []string   { return []string{"both"} }

func (r MemorySearch) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("memory_search: invalid args: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return Result{Text: "query 不能为空，请提供检索关键词。", IsError: true}, nil
	}
	if utf8.RuneCountInString(query) > maxMemorySearchQueryRunes {
		return Result{Text: fmt.Sprintf("query 过长，请控制在 %d 字以内并使用简短关键词。", maxMemorySearchQueryRunes), IsError: true}, nil
	}
	if args.TopK < 0 || args.TopK > memory.MaxTopK {
		return Result{Text: fmt.Sprintf("top_k 必须在 1-%d 之间。", memory.MaxTopK), IsError: true}, nil
	}
	if r.Searcher == nil {
		return Result{Text: "记忆功能不可用。", IsError: true}, nil
	}
	if !r.Searcher.Enabled() {
		return Result{Text: "记忆功能未开启。", IsError: true}, nil
	}
	if strings.TrimSpace(call.ChannelID) == "" || strings.TrimSpace(string(call.Scope)) == "" || strings.TrimSpace(call.PeerID) == "" {
		return Result{Text: "无法确定当前会话归属，不能查询记忆。", IsError: true}, nil
	}
	facts, err := r.Searcher.SearchFacts(ctx, memory.Query{
		ChannelID: call.ChannelID,
		Scope:     call.Scope,
		PeerID:    call.PeerID,
		Text:      query,
		TopK:      args.TopK,
	})
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		if errors.Is(err, memory.ErrDisabled) {
			return Result{Text: "记忆功能未开启。", IsError: true}, nil
		}
		return Result{Text: "记忆查询失败，请稍后再试。", IsError: true}, nil
	}
	return Result{Text: memory.FormatFacts(facts)}, nil
}
