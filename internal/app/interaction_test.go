package app

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"peanuts/internal/channel"
)

func appInteractionEvent(id, scope, peer, sender, buttonData string) channel.Event {
	return channel.Event{
		ID: id, Kind: channel.KindInteraction, ChannelID: "qq-main",
		Scope: channel.Scope(scope), PeerID: peer, SenderID: sender,
		ReceivedAt: time.Now(), ReplyRef: &channel.ReplyRef{EventID: id},
		Interaction: &channel.Interaction{ID: id, ButtonData: buttonData},
	}
}

func withInteractionToolsConfig(base string) string {
	return base + `tools:
  ask_question:
    timeout: 3s
  approval:
    ttl: 3s
`
}

func toolMessages(call llmCall) []string {
	var out []string
	for _, m := range call.Messages {
		if m.Role == "tool" {
			out = append(out, m.text())
		}
	}
	return out
}

func TestAskQuestionToolEndToEnd(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return withInteractionToolsConfig(baseConfigYAML(u))
	})
	args, err := json.Marshal(map[string]any{
		"questions": []any{map[string]any{
			"header": "颜色", "question": "喜欢哪个颜色？",
			"options": []any{
				map[string]any{"label": "红色"},
				map[string]any{"label": "蓝色"},
			},
		}},
	})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "ask_question", Args: string(args)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "帮我选个颜色", "m1")
	qOut := waitOutbound(t, env.adapter)
	if qOut.Kind != channel.OutKindMarkdown || qOut.Keyboard == nil {
		t.Fatalf("question outbound = %+v", qOut)
	}
	if qOut.Scope != channel.ScopeC2C || qOut.PeerID != "u1" || !strings.Contains(qOut.Text, "喜欢哪个颜色") {
		t.Fatalf("question outbound = %+v", qOut)
	}
	rows := qOut.Keyboard.Content.Rows
	if len(rows) != 1 || len(rows[0].Buttons) != 2 {
		t.Fatalf("question keyboard = %+v", qOut.Keyboard)
	}
	clickData := rows[0].Buttons[1].Action.Data
	if !strings.Contains(clickData, `"q":"q1"`) || !strings.Contains(clickData, `"i":1`) {
		t.Fatalf("click data = %q", clickData)
	}

	calls := env.llm.callsCopy()
	if len(calls) != 1 {
		t.Fatalf("llm calls before click = %d, want 1", len(calls))
	}
	if !strings.Contains(string(calls[0].Tools), `"ask_question"`) {
		t.Fatalf("ask_question missing from member tools: %s", calls[0].Tools)
	}
	if strings.Contains(string(calls[0].Tools), `"approval"`) {
		t.Fatalf("approval must not be exposed to member tier: %s", calls[0].Tools)
	}

	env.adapter.events <- appInteractionEvent("int1", "c2c", "u1", "u1", clickData)
	reply := waitOutbound(t, env.adapter)
	if reply.Text != "回复:帮我选个颜色" || reply.Scope != channel.ScopeC2C || reply.PeerID != "u1" {
		t.Fatalf("final reply = %+v", reply)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls after click = %d, want 2 (interaction must not start a turn)", len(calls))
	}
	tmsgs := toolMessages(calls[1])
	if len(tmsgs) != 1 || !strings.Contains(tmsgs[0], `"selected":["蓝色"]`) || !strings.Contains(tmsgs[0], "喜欢哪个颜色") {
		t.Fatalf("tool messages = %v", tmsgs)
	}
	if len(env.adapter.sendsCopy()) != 2 {
		t.Fatalf("adapter sends = %+v", env.adapter.sendsCopy())
	}
}

func TestAskQuestionMultiSelectTextAnswerIntercepted(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return withInteractionToolsConfig(baseConfigYAML(u))
	})
	args, err := json.Marshal(map[string]any{
		"questions": []any{map[string]any{
			"question":     "喜欢哪些？",
			"multi_select": true,
			"options": []any{
				map[string]any{"label": "A"},
				map[string]any{"label": "B"},
				map[string]any{"label": "C"},
			},
		}},
	})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "ask_question", Args: string(args)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "问我多选", "m1")
	qOut := waitOutbound(t, env.adapter)
	if qOut.Keyboard != nil || !strings.Contains(qOut.Text, "可多选") {
		t.Fatalf("multi-select question outbound = %+v", qOut)
	}

	// Plain text reply answers the pending question without enqueueing a new agent turn.
	env.adapter.events <- c2cEvent("e2", "u1", "u1", "小明", "1,3", "m2")
	reply := waitOutbound(t, env.adapter)
	if reply.Text != "回复:问我多选" {
		t.Fatalf("final reply = %+v", reply)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d, want 2 (answer text must not create a turn)", len(calls))
	}
	tmsgs := toolMessages(calls[1])
	if len(tmsgs) != 1 || !strings.Contains(tmsgs[0], `"selected":["A","C"]`) {
		t.Fatalf("tool messages = %v", tmsgs)
	}
	if len(env.adapter.sendsCopy()) != 2 {
		t.Fatalf("unexpected extra outbounds: %+v", env.adapter.sendsCopy())
	}
}

func TestApprovalToolEndToEndOwnerOnly(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return withInteractionToolsConfig(baseConfigYAML(u))
	})
	args, err := json.Marshal(map[string]any{
		"tool": "shell", "command": "rm -rf /tmp/x", "reason": "清理临时目录",
	})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "approval", Args: string(args)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- groupEvent("e1", "g1", "owner-1", "主人", "执行危险操作", true, "m1")
	card := waitOutbound(t, env.adapter)
	if card.Kind != channel.OutKindMarkdown || card.Keyboard == nil {
		t.Fatalf("approval card = %+v", card)
	}
	if card.Scope != channel.ScopeGroup || card.PeerID != "g1" || !strings.Contains(card.Text, "执行审批") || !strings.Contains(card.Text, "rm -rf /tmp/x") {
		t.Fatalf("approval card = %+v", card)
	}
	btns := card.Keyboard.Content.Rows[0].Buttons
	if len(btns) != 2 {
		t.Fatalf("approval buttons = %+v", btns)
	}
	allowData := btns[0].Action.Data
	denyData := btns[1].Action.Data
	if !strings.Contains(allowData, `"t":"approval"`) || !strings.Contains(allowData, `"d":"allow"`) || strings.Contains(allowData, `"d":"deny"`) {
		t.Fatalf("allow data = %q", allowData)
	}
	if !strings.Contains(denyData, `"d":"deny"`) || strings.Contains(denyData, `"d":"allow"`) {
		t.Fatalf("deny data = %q", denyData)
	}

	calls := env.llm.callsCopy()
	if len(calls) != 1 || !strings.Contains(string(calls[0].Tools), `"approval"`) {
		t.Fatalf("owner tools missing approval: calls=%d tools=%s", len(calls), calls[0].Tools)
	}

	// A non-owner member clicking the allow button is ignored.
	env.adapter.events <- appInteractionEvent("int-non-owner", "group", "g1", "member-2", allowData)
	expectNoOutbound(t, env.adapter, 150*time.Millisecond)
	if calls := env.llm.callsCopy(); len(calls) != 1 {
		t.Fatalf("non-owner click triggered work: calls=%d", len(calls))
	}

	// Wrong nonce from the owner is ignored as well.
	wrongNonce := strings.Replace(allowData, `"n":"`, `"n":"dead`, 1)
	env.adapter.events <- appInteractionEvent("int-wrong-nonce", "group", "g1", "owner-1", wrongNonce)
	expectNoOutbound(t, env.adapter, 150*time.Millisecond)
	if calls := env.llm.callsCopy(); len(calls) != 1 {
		t.Fatalf("wrong-nonce click triggered work: calls=%d", len(calls))
	}

	// Owner allow resolves the prompt once.
	env.adapter.events <- appInteractionEvent("int-owner-allow", "group", "g1", "owner-1", allowData)
	reply := waitOutbound(t, env.adapter)
	if reply.Scope != channel.ScopeGroup || reply.PeerID != "g1" || reply.Text != "回复:执行危险操作" {
		t.Fatalf("final reply = %+v", reply)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d, want 2", len(calls))
	}
	tmsgs := toolMessages(calls[1])
	if len(tmsgs) != 1 || !strings.Contains(tmsgs[0], "允许") {
		t.Fatalf("tool messages = %v", tmsgs)
	}

	// Replaying the same button after resolution is ignored.
	env.adapter.events <- appInteractionEvent("int-replay", "group", "g1", "owner-1", allowData)
	expectNoOutbound(t, env.adapter, 150*time.Millisecond)
	if calls := env.llm.callsCopy(); len(calls) != 2 {
		t.Fatalf("replayed click triggered work: calls=%d", len(calls))
	}
}

func TestStopCommandCancelsPendingQuestion(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return withInteractionToolsConfig(baseConfigYAML(u))
	})
	args, err := json.Marshal(map[string]any{
		"questions": []any{map[string]any{"question": "等着你回答"}},
	})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	var hookActive atomic.Bool
	hookActive.Store(true)
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		if !hookActive.Load() {
			return fakeToolCall{}, false
		}
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "ask_question", Args: string(args)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "开始提问", "m1")
	qOut := waitOutbound(t, env.adapter)
	if !strings.Contains(qOut.Text, "等着你回答") {
		t.Fatalf("question outbound = %+v", qOut)
	}

	// Slash commands bypass pending-answer interception so /stop can cancel the blocked turn.
	env.adapter.events <- c2cEvent("e2", "u1", "u1", "小明", "/stop", "m2")
	stopOut := waitOutbound(t, env.adapter)
	if stopOut.Text != "已停止当前生成。" {
		t.Fatalf("stop reply = %q", stopOut.Text)
	}
	expectNoOutbound(t, env.adapter, 150*time.Millisecond)

	// Pending question is cleared: answering now is treated as a normal chat turn.
	hookActive.Store(false)
	env.adapter.events <- c2cEvent("e3", "u1", "u1", "小明", "还在吗", "m3")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:还在吗" {
		t.Fatalf("post-stop reply = %+v", out)
	}
}

func TestAskQuestionDuplicateAnswerEventIgnored(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return withInteractionToolsConfig(baseConfigYAML(u))
	})
	args, err := json.Marshal(map[string]any{
		"questions": []any{map[string]any{"question": "选一个", "options": []any{
			map[string]any{"label": "A"}, map[string]any{"label": "B"},
		}}},
	})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "ask_question", Args: string(args)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "问我", "m1")
	qOut := waitOutbound(t, env.adapter)
	if qOut.Keyboard == nil {
		t.Fatalf("question outbound = %+v", qOut)
	}
	answer := c2cEvent("e-answer", "u1", "u1", "小明", "1", "m2")
	env.adapter.events <- answer
	env.adapter.events <- answer // duplicate event id (same text/msg) must not start a new turn
	if out := waitOutbound(t, env.adapter); out.Text != "回复:问我" {
		t.Fatalf("final reply = %+v", out)
	}
	expectNoOutbound(t, env.adapter, 150*time.Millisecond)
	if calls := env.llm.callsCopy(); len(calls) != 2 {
		t.Fatalf("llm calls = %d, want 2 (duplicate answer must not enqueue a turn)", len(calls))
	}
}
