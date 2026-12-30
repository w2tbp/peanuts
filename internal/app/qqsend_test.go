package app

import (
	"testing"

	"peanuts/internal/channel"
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
