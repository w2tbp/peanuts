package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"peanuts/internal/auth"
	"peanuts/internal/memory"
)

const maxRecallQueryRunes = 200

// Recaller is implemented by memory.Service; the tool depends on this narrow
// interface so the tool package stays independent of storage details.
type Recaller interface {
	Recall(ctx context.Context, q memory.Query) (memory.Result, error)
}

// Recall retrieves memory snippets from the current conversation's past.
// Attribution always comes from the tool call, never from model arguments.
type Recall struct {
	Recaller Recaller
}

func (Recall) Name() string { return "recall" }

func (Recall) Description() string {
	return "检索当前会话（同一私聊对象或同一群）过往对话的记忆片段，返回带时间和来源的原文引用。只返回当前会话的记录，不会跨会话泄露。query 请使用简短的关键词或短语（2-6 个词，例如「喜欢的食物」「周末计划」），不要输入整段长句；没有查到就如实说明不记得，不要编造。"
}

func (Recall) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"检索关键词或短语，尽量简短（最多 200 字）"},"top_k":{"type":"integer","description":"最多返回的片段数（1-50，默认 6）","minimum":1,"maximum":50}},"required":["query"]}`)
}

func (Recall) MinTier() auth.Tier { return auth.TierMember }
func (Recall) Scopes() []string   { return []string{"both"} }

func (r Recall) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("recall: invalid args: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return Result{Text: "query 不能为空，请提供检索关键词。", IsError: true}, nil
	}
	if utf8.RuneCountInString(query) > maxRecallQueryRunes {
		return Result{Text: fmt.Sprintf("query 过长，请控制在 %d 字以内并使用简短关键词。", maxRecallQueryRunes), IsError: true}, nil
	}
	if args.TopK < 0 || args.TopK > memory.MaxTopK {
		return Result{Text: fmt.Sprintf("top_k 必须在 1-%d 之间。", memory.MaxTopK), IsError: true}, nil
	}
	if r.Recaller == nil {
		return Result{Text: "记忆功能不可用。", IsError: true}, nil
	}
	res, err := r.Recaller.Recall(ctx, memory.Query{
		ChannelID: call.ChannelID,
		Scope:     call.Scope,
		PeerID:    call.PeerID,
		Text:      query,
		TopK:      args.TopK,
	})
	if err != nil {
		return Result{Text: "记忆召回失败，请稍后再试。", IsError: true}, nil
	}
	return Result{Text: memory.FormatResult(res), IsError: res.Disabled || res.NoPeer}, nil
}
