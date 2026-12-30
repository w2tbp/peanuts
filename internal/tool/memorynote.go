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

// FactNoter is implemented by memory.Service; the tool depends on this narrow
// interface so attribution and validation stay in the memory layer.
type FactNoter interface {
	Enabled() bool
	AddFact(ctx context.Context, f memory.Fact) (int64, error)
}

// MemoryNote stores a durable fact/note for the current conversation peer.
type MemoryNote struct {
	Noter FactNoter
}

func (MemoryNote) Name() string { return "memory_note" }

func (MemoryNote) Description() string {
	return "把当前聊天对象（同一私聊对象或同一群）值得长期记住的事实或笔记写入记忆库，例如偏好、约定、重要信息。只记录用户明确告知或确认的内容，不要编造，也不要记录密码等敏感信息；content 用一句简洁完整的陈述（最多 500 字）。写入后会在后续对话的召回中作为笔记出现，也可用 memory_search 查询。"
}

func (MemoryNote) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"content":{"type":"string","description":"要记住的完整陈述（最多 500 字）"},"subject":{"type":"string","description":"主体（可选，最多 120 字）"},"predicate":{"type":"string","description":"谓词或关系（可选，最多 120 字）"},"object":{"type":"string","description":"客体或值（可选，最多 120 字）"},"importance":{"type":"number","description":"重要度，0-1，默认 0.5","minimum":0,"maximum":1}},"required":["content"]}`)
}

func (MemoryNote) MinTier() auth.Tier { return auth.TierOwner }
func (MemoryNote) Scopes() []string   { return []string{"both"} }

func (r MemoryNote) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Content    string  `json:"content"`
		Subject    string  `json:"subject"`
		Predicate  string  `json:"predicate"`
		Object     string  `json:"object"`
		Importance float64 `json:"importance"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("memory_note: invalid args: %w", err)
	}
	content := strings.TrimSpace(args.Content)
	if content == "" {
		return Result{Text: "content 不能为空，请提供要记住的内容。", IsError: true}, nil
	}
	if utf8.RuneCountInString(content) > memory.MaxFactStatementRunes {
		return Result{Text: fmt.Sprintf("content 过长，请控制在 %d 字以内。", memory.MaxFactStatementRunes), IsError: true}, nil
	}
	fields := []struct {
		name string
		val  string
	}{
		{"subject", strings.TrimSpace(args.Subject)},
		{"predicate", strings.TrimSpace(args.Predicate)},
		{"object", strings.TrimSpace(args.Object)},
	}
	for _, f := range fields {
		if utf8.RuneCountInString(f.val) > memory.MaxFactFieldRunes {
			return Result{Text: fmt.Sprintf("%s 过长，请控制在 %d 字以内。", f.name, memory.MaxFactFieldRunes), IsError: true}, nil
		}
	}
	if args.Importance < 0 || args.Importance > 1 {
		return Result{Text: "importance 必须在 0-1 之间。", IsError: true}, nil
	}
	if r.Noter == nil {
		return Result{Text: "记忆功能不可用。", IsError: true}, nil
	}
	if !r.Noter.Enabled() {
		return Result{Text: "记忆功能未开启。", IsError: true}, nil
	}
	if strings.TrimSpace(call.ChannelID) == "" || strings.TrimSpace(string(call.Scope)) == "" || strings.TrimSpace(call.PeerID) == "" {
		return Result{Text: "无法确定当前会话归属，不能记录记忆。", IsError: true}, nil
	}
	importance := args.Importance
	if importance == 0 {
		importance = memory.DefaultFactImportance
	}
	id, err := r.Noter.AddFact(ctx, memory.Fact{
		ChannelID:  call.ChannelID,
		Scope:      call.Scope,
		PeerID:     call.PeerID,
		Subject:    fields[0].val,
		Predicate:  fields[1].val,
		Object:     fields[2].val,
		Statement:  content,
		Confidence: memory.DefaultFactConfidence,
		Importance: importance,
		Status:     memory.StatusActive,
	})
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		if errors.Is(err, memory.ErrDisabled) {
			return Result{Text: "记忆功能未开启。", IsError: true}, nil
		}
		return Result{Text: "记录记忆失败，请稍后再试。", IsError: true}, nil
	}
	return Result{Text: fmt.Sprintf("已记住（#%d）：%s", id, content)}, nil
}
