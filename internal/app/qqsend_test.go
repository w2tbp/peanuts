package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"peanuts/internal/agent"
	"peanuts/internal/channel"
	"peanuts/internal/session"
)

func TestAppQQSendGroupQuoteMentionAndCard(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		switch lastUserText(call.Messages) {
		case "引用测试":
			return fakeToolCall{Name: "qq_send", Args: `{"content":"收到","quote":true,"mentions":["sender"]}`}, true
		case "卡片测试":
			return fakeToolCall{Name: "qq_send", Args: `{"card":{"title":"今日推荐","description":"来看看","url":"https://example.com/a","pic_url":"https://example.com/p.png"}}`}, true
		}
		return fakeToolCall{}, false
	}
	env.llm.mu.Unlock()

	// Group message with a message_scene quote index: qq_send quotes it and
	// mentions the current sender; passive anchor is the inbound msg id.
	ev := groupEvent("q1", "g1", "member-1", "群友", "引用测试", true, "m-1")
	ev.MsgIdx = "REFIDX_abc"
	env.adapter.events <- ev
	out := waitOutbound(t, env.adapter)
	if out.Kind != channel.OutKindText || out.Text != "<@member-1> 收到" || out.QuoteID != "REFIDX_abc" ||
		out.Scope != channel.ScopeGroup || out.PeerID != "g1" {
		t.Fatalf("qq_send text outbound = %+v", out)
	}
	if out.ReplyTo == nil || out.ReplyTo.MsgID != "m-1" || out.ReplyTo.Seq != 1 {
		t.Fatalf("qq_send text anchor = %+v", out.ReplyTo)
	}
	if final := waitOutbound(t, env.adapter); final.Text != "回复:引用测试" {
		t.Fatalf("final reply = %+v", final)
	}

	// Tuwen card passes through as OutKindCard (no text degradation) and keeps
	// the cached passive anchor with the next seq.
	env.adapter.events <- groupEvent("q2", "g1", "member-1", "群友", "卡片测试", true, "m-2")
	out = waitOutbound(t, env.adapter)
	if out.Kind != channel.OutKindCard || out.Card == nil ||
		out.Card.Title != "今日推荐" || out.Card.Desc != "来看看" ||
		out.Card.URL != "https://example.com/a" || out.Card.CoverURL != "https://example.com/p.png" {
		t.Fatalf("qq_send card outbound = %+v card=%+v", out, out.Card)
	}
	if out.Text != "" || out.ReplyTo == nil || out.ReplyTo.MsgID != "m-2" || out.ReplyTo.Seq != 1 {
		t.Fatalf("qq_send card anchor = %+v", out)
	}
	if final := waitOutbound(t, env.adapter); final.Text != "回复:卡片测试" {
		t.Fatalf("final reply after card = %+v", final)
	}
}

func TestAppQQSendToolOnlyMode(t *testing.T) {
	env := newTestEnvFull(t, func(llmURL string) string {
		cfg := enableStreamingConfig(baseConfigYAML(llmURL))
		return strings.Replace(cfg, "rules:\n", "tools:\n  qq_send:\n    mode: tool\nrules:\n", 1)
	}, nil, streamingAdapterFactory)
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "qq_send", Args: `{"content":"工具模式回复"}`}, true
	}
	env.llm.mu.Unlock()
	env.llm.setStreamChunks([]string{"这段普通文本不应发送"})
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "必须用工具", "m1")
	out := waitOutbound(t, env.adapter)
	if out.Kind != channel.OutKindText || out.Text != "工具模式回复" || out.StreamKey != "" || out.StreamFinal {
		t.Fatalf("qq_send tool-only outbound = %+v", out)
	}
	expectNoOutbound(t, env.adapter, 120*time.Millisecond)

	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d, want 2", len(calls))
	}
	if sys := calls[0].Messages[0].text(); !strings.Contains(sys, "[发言方式]") || !strings.Contains(sys, "必须通过 qq_send") {
		t.Fatalf("system prompt missing tool-only block: %q", sys)
	}
	last := calls[1].Messages[len(calls[1].Messages)-1]
	if last.Role != "tool" || last.text() != "已发送" {
		t.Fatalf("tool result message = %+v", last)
	}

	ctx := context.Background()
	key := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"}
	waitFor(t, 2*time.Second, "tool-only assistant transcript", func() bool {
		sess, err := env.app.sessions.Get(ctx, key)
		if err != nil {
			return false
		}
		msgs, err := env.app.db.RecentMessages(ctx, sess.ID, sess.Epoch, 10)
		return err == nil && len(msgs) == 2
	})
	sess, _ := env.app.sessions.Get(ctx, key)
	msgs, _ := env.app.db.RecentMessages(ctx, sess.ID, sess.Epoch, 10)
	if msgs[0].Role != "user" || msgs[0].Content != "必须用工具" || msgs[1].Role != "assistant" || msgs[1].Content != "工具模式回复" {
		t.Fatalf("tool-only transcript = %+v", msgs)
	}
}

func TestAppToolModeToolLimitSendsFallbackNotice(t *testing.T) {
	env := newTestEnvFull(t, func(llmURL string) string {
		cfg := enableStreamingConfig(baseConfigYAML(llmURL))
		cfg = strings.Replace(cfg, "  max_queue: 4\n", "  max_queue: 4\n  max_tool_iterations: 1\n", 1)
		return strings.Replace(cfg, "rules:\n", "tools:\n  qq_send:\n    mode: tool\nrules:\n", 1)
	}, nil, streamingAdapterFactory)
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		return fakeToolCall{Name: "memory_search", Args: `{"query":"test"}`}, true
	}
	env.llm.mu.Unlock()
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "循环调用工具", "m1")
	out := waitOutbound(t, env.adapter)
	if out.Text != agent.ToolLimitNotice {
		t.Fatalf("fallback outbound = %+v, want %q", out, agent.ToolLimitNotice)
	}
	expectNoOutbound(t, env.adapter, 120*time.Millisecond)
}

func TestAppToolModeToolLimitNoDuplicateAfterDelivery(t *testing.T) {
	env := newTestEnvFull(t, func(llmURL string) string {
		cfg := enableStreamingConfig(baseConfigYAML(llmURL))
		cfg = strings.Replace(cfg, "  max_queue: 4\n", "  max_queue: 4\n  max_tool_iterations: 2\n", 1)
		return strings.Replace(cfg, "rules:\n", "tools:\n  qq_send:\n    mode: tool\nrules:\n", 1)
	}, nil, streamingAdapterFactory)
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" && m.Name == "qq_send" {
				return fakeToolCall{Name: "memory_search", Args: `{"query":"test"}`}, true
			}
		}
		return fakeToolCall{Name: "qq_send", Args: `{"content":"已发送"}`}, true
	}
	env.llm.mu.Unlock()
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "先发再触顶", "m1")
	out := waitOutbound(t, env.adapter)
	if out.Text != "已发送" {
		t.Fatalf("first outbound = %+v, want 已发送", out)
	}
	expectNoOutbound(t, env.adapter, 150*time.Millisecond)
}
