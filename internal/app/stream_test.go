package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/config"
	"peanuts/internal/server"
	"peanuts/internal/session"
)

type streamSendCall struct {
	text  string
	final bool
}

func waitStreamCall(t *testing.T, ch <-chan streamSendCall) streamSendCall {
	t.Helper()
	select {
	case c := <-ch:
		return c
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream send")
		return streamSendCall{}
	}
}

func TestStreamSinkCharThresholdThrottleAndFinal(t *testing.T) {
	ctx := context.Background()
	calls := make(chan streamSendCall, 8)
	var mu sync.Mutex
	var recorded []streamSendCall
	s := newStreamSink(ctx, 30*time.Millisecond, 10, false, func(_ context.Context, text string, final bool) error {
		c := streamSendCall{text: text, final: final}
		mu.Lock()
		recorded = append(recorded, c)
		mu.Unlock()
		calls <- c
		return nil
	}, slog.New(slog.DiscardHandler))

	s.Text("12345")
	select {
	case c := <-calls:
		t.Fatalf("flushed before threshold/throttle: %+v", c)
	case <-time.After(10 * time.Millisecond):
	}
	s.Text("67890")
	c := waitStreamCall(t, calls)
	if c.text != "1234567890" || c.final {
		t.Fatalf("threshold flush = %+v, want non-final 1234567890", c)
	}
	if !s.Streamed() {
		t.Fatal("Streamed() = false after incremental send")
	}
	s.Text("!")
	c = waitStreamCall(t, calls)
	if c.text != "1234567890!" || c.final {
		t.Fatalf("throttle flush = %+v", c)
	}
	if err := s.Close("权威最终文本"); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mu.Lock()
	got := append([]streamSendCall(nil), recorded...)
	mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("calls = %+v, want 3", got)
	}
	if got[2].text != "权威最终文本" || !got[2].final {
		t.Fatalf("final call = %+v, want authoritative final text", got[2])
	}
	s.Abort()
	if err := s.Close("ignored"); err != nil {
		t.Fatalf("Close after Close: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(recorded) != 3 {
		t.Fatalf("extra sends after Close/Abort: %+v", recorded)
	}
}

func TestStreamSinkAbortSemantics(t *testing.T) {
	ctx := context.Background()
	calls := make(chan streamSendCall, 8)

	// Nothing incremental was sent: Abort must not send a partial reply.
	unflushed := newStreamSink(ctx, time.Hour, 80, false, func(_ context.Context, text string, final bool) error {
		calls <- streamSendCall{text: text, final: final}
		return nil
	}, slog.New(slog.DiscardHandler))
	unflushed.Text("未达阈值")
	unflushed.Abort()
	if unflushed.Streamed() {
		t.Fatal("unflushed sink reported Streamed")
	}
	select {
	case c := <-calls:
		t.Fatalf("Abort sent unflushed content: %+v", c)
	case <-time.After(20 * time.Millisecond):
	}

	// Already streamed: Abort finalizes with the last flushed snapshot only.
	big := strings.Repeat("x", 80)
	streamed := newStreamSink(ctx, time.Hour, 80, false, func(_ context.Context, text string, final bool) error {
		calls <- streamSendCall{text: text, final: final}
		return nil
	}, slog.New(slog.DiscardHandler))
	streamed.Text(big)
	if c := waitStreamCall(t, calls); c.final || c.text != big {
		t.Fatalf("incremental = %+v", c)
	}
	streamed.Text(" trailing")
	streamed.Abort()
	c := waitStreamCall(t, calls)
	if !c.final || c.text != big {
		t.Fatalf("abort finalize = %+v, want final %q", c, big)
	}
	select {
	case extra := <-calls:
		t.Fatalf("unexpected send after Abort: %+v", extra)
	case <-time.After(20 * time.Millisecond):
	}
	if err := streamed.Close("ignored"); err != nil {
		t.Fatalf("Close after Abort: %v", err)
	}
}

func TestStreamSinkIncrementalFailureFallsBackToFinal(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var recorded []streamSendCall
	s := newStreamSink(ctx, time.Hour, 5, false, func(_ context.Context, text string, final bool) error {
		mu.Lock()
		recorded = append(recorded, streamSendCall{text: text, final: final})
		mu.Unlock()
		if !final {
			return errors.New("incremental boom")
		}
		return nil
	}, slog.New(slog.DiscardHandler))

	s.Text("12345")
	if err := s.Close("final text"); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if s.Streamed() {
		t.Fatal("failed incremental send must not mark sink as Streamed")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(recorded) != 2 || recorded[0].final || recorded[0].text != "12345" {
		t.Fatalf("recorded = %+v", recorded)
	}
	if !recorded[1].final || recorded[1].text != "final text" {
		t.Fatalf("final = %+v", recorded[1])
	}
}

func enableStreamingConfig(cfg string) string {
	cfg = strings.Replace(cfg, "  processing_timeout: 1m", "  processing_timeout: 5s\n  stream_throttle_ms: 5000", 1)
	return strings.Replace(cfg, `    app_secret: "secret"`, "    app_secret: \"secret\"\n    streaming: true", 1)
}

func streamingAdapterFactory(cc config.ChannelConfig) *fakeAdapter {
	a := newFakeAdapter(cc.ID)
	a.streaming = true
	return a
}

func TestAppC2CStreamingUsesIncrementalAndFinalMarkdown(t *testing.T) {
	env := newTestEnvFull(t, func(llmURL string) string {
		return enableStreamingConfig(baseConfigYAML(llmURL))
	}, nil, streamingAdapterFactory)
	part1 := strings.Repeat("甲", 90)
	finalText := part1 + "乙"
	env.llm.setStreamChunks([]string{part1, "乙"})
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "流式测试", "m1")
	first := waitOutbound(t, env.adapter)
	second := waitOutbound(t, env.adapter)
	if first.Kind != channel.OutKindMarkdown || first.StreamKey == "" || first.StreamFinal {
		t.Fatalf("incremental outbound = %+v", first)
	}
	if first.Text != part1 {
		t.Fatalf("incremental text len = %d, want %d", len(first.Text), len(part1))
	}
	if first.ReplyTo == nil || first.ReplyTo.MsgID != "m1" || first.ReplyTo.Seq != 1 {
		t.Fatalf("incremental ReplyTo = %+v", first.ReplyTo)
	}
	if second.Kind != channel.OutKindMarkdown || second.StreamKey != first.StreamKey || !second.StreamFinal {
		t.Fatalf("final stream outbound = %+v", second)
	}
	if second.Text != finalText {
		t.Fatalf("final text len = %d, want %q (len %d)", len(second.Text), "part1+乙", len(finalText))
	}
	if second.ReplyTo == nil || second.ReplyTo.MsgID != "m1" || second.ReplyTo.Seq != 1 {
		t.Fatalf("final ReplyTo = %+v", second.ReplyTo)
	}

	// Group chats never stream, even on a streaming-capable adapter.
	env.adapter.events <- groupEvent("e2", "g1", "u2", "member", "群消息", true, "m2")
	groupOut := waitOutbound(t, env.adapter)
	if groupOut.Scope != channel.ScopeGroup || groupOut.Kind != channel.OutKindMarkdown {
		t.Fatalf("group outbound = %+v", groupOut)
	}
	if groupOut.StreamKey != "" || groupOut.StreamFinal {
		t.Fatalf("group outbound must not stream: %+v", groupOut)
	}
	if groupOut.Text != finalText {
		t.Fatalf("group text len = %d, want %d", len(groupOut.Text), len(finalText))
	}
	if groupOut.ReplyTo == nil || groupOut.ReplyTo.MsgID != "m2" || groupOut.ReplyTo.Seq != 1 {
		t.Fatalf("group ReplyTo = %+v", groupOut.ReplyTo)
	}
	select {
	case extra := <-env.adapter.sent:
		t.Fatalf("unexpected extra outbound: %+v", extra)
	case <-time.After(80 * time.Millisecond):
	}
	if got := len(env.adapter.sendsCopy()); got != 3 {
		t.Fatalf("outbound count = %d, want 3 (two stream updates + one group reply)", got)
	}

	ctx := context.Background()
	c2cKey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"}
	sess, err := env.app.sessions.Get(ctx, c2cKey)
	if err != nil {
		t.Fatalf("c2c session: %v", err)
	}
	msgs, err := env.app.db.RecentMessages(ctx, sess.ID, sess.Epoch, 20)
	if err != nil {
		t.Fatalf("c2c messages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[0].Content != "流式测试" || msgs[1].Role != "assistant" || msgs[1].Content != finalText {
		t.Fatalf("c2c transcript = %+v", msgs)
	}
}

func TestAppStreamingDisabledFallsBackToSingleMarkdown(t *testing.T) {
	part1 := strings.Repeat("甲", 90)
	finalText := part1 + "乙"

	cases := []struct {
		name    string
		custom  func(llmURL string) string
		factory func(config.ChannelConfig) *fakeAdapter
	}{
		{
			name: "channel switch off",
			custom: func(llmURL string) string {
				cfg := strings.Replace(baseConfigYAML(llmURL), "  processing_timeout: 1m", "  processing_timeout: 5s\n  stream_throttle_ms: 5000", 1)
				return strings.Replace(cfg, `    app_secret: "secret"`, "    app_secret: \"secret\"\n    streaming: false", 1)
			},
			factory: streamingAdapterFactory,
		},
		{
			name: "adapter capability off",
			custom: func(llmURL string) string {
				return enableStreamingConfig(baseConfigYAML(llmURL))
			},
			factory: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnvFull(t, tc.custom, nil, tc.factory)
			env.llm.setStreamChunks([]string{part1, "乙"})
			cancel, errc := env.start()
			defer env.stop(cancel, errc)
			env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "你好", "m1")
			out := waitOutbound(t, env.adapter)
			if out.Kind != channel.OutKindMarkdown || out.Text != finalText {
				t.Fatalf("outbound = %+v", out)
			}
			if out.StreamKey != "" || out.StreamFinal {
				t.Fatalf("outbound unexpectedly streamed: %+v", out)
			}
			if out.ReplyTo == nil || out.ReplyTo.MsgID != "m1" || out.ReplyTo.Seq != 1 {
				t.Fatalf("ReplyTo = %+v", out.ReplyTo)
			}
			select {
			case extra := <-env.adapter.sent:
				t.Fatalf("unexpected extra outbound: %+v", extra)
			case <-time.After(80 * time.Millisecond):
			}
		})
	}
}

func TestStreamSinkReasoningFoldDisplay(t *testing.T) {
	ctx := context.Background()
	calls := make(chan streamSendCall, 8)
	s := newStreamSink(ctx, time.Hour, 4, true, func(_ context.Context, text string, final bool) error {
		calls <- streamSendCall{text: text, final: final}
		return nil
	}, slog.New(slog.DiscardHandler))

	// Reasoning alone is never flushed before visible text arrives.
	s.Reasoning("先想")
	select {
	case c := <-calls:
		t.Fatalf("reasoning-only flush: %+v", c)
	case <-time.After(20 * time.Millisecond):
	}
	s.Text("abcd")
	c := waitStreamCall(t, calls)
	want := "<details>\n<summary>思考过程</summary>\n\n先想\n\n</details>\n\nabcd"
	if c.final || c.text != want {
		t.Fatalf("incremental = %q (final=%v), want %q", c.text, c.final, want)
	}
	s.Reasoning("更细")
	if err := s.Close("最终回答"); err != nil {
		t.Fatalf("Close: %v", err)
	}
	c = waitStreamCall(t, calls)
	wantFinal := "<details>\n<summary>思考过程</summary>\n\n先想更细\n\n</details>\n\n最终回答"
	if !c.final || c.text != wantFinal {
		t.Fatalf("final = %q (final=%v), want %q", c.text, c.final, wantFinal)
	}

	// Disabled: reasoning is ignored and the reply is plain text.
	hidden := newStreamSink(ctx, time.Hour, 4, false, func(_ context.Context, text string, final bool) error {
		calls <- streamSendCall{text: text, final: final}
		return nil
	}, slog.New(slog.DiscardHandler))
	hidden.Reasoning("不想展示")
	hidden.Text("abcd")
	c = waitStreamCall(t, calls)
	if c.text != "abcd" || c.final {
		t.Fatalf("hidden incremental = %+v", c)
	}
	hidden.Reasoning("仍然隐藏")
	if err := hidden.Close("最终回答"); err != nil {
		t.Fatalf("Close hidden: %v", err)
	}
	c = waitStreamCall(t, calls)
	if c.text != "最终回答" || !c.final {
		t.Fatalf("hidden final = %+v", c)
	}
}

func TestAppShowReasoningFoldedDisplayAndHotToggle(t *testing.T) {
	env := newTestEnvFull(t, func(llmURL string) string {
		return enableStreamingConfig(baseConfigYAML(llmURL))
	}, nil, streamingAdapterFactory)
	part1 := strings.Repeat("甲", 90)
	finalText := part1 + "乙"
	env.llm.setStreamChunks([]string{part1, "乙"})
	env.llm.setReasoningChunks([]string{"先分析", "再作答"})
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := context.Background()
	if _, err := env.app.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"agent.show_reasoning": json.RawMessage("true"),
	}}); err != nil {
		t.Fatalf("UpdateSettings show_reasoning on: %v", err)
	}

	prefix := "<details>\n<summary>思考过程</summary>\n\n先分析再作答\n\n</details>\n\n"
	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "流式思考", "m1")
	first := waitOutbound(t, env.adapter)
	second := waitOutbound(t, env.adapter)
	if first.StreamFinal || first.Text != prefix+part1 {
		t.Fatalf("incremental reasoning outbound = %+v", first)
	}
	if !second.StreamFinal || second.Text != prefix+finalText {
		t.Fatalf("final reasoning outbound = %+v", second)
	}

	// Group chats are not streamed but still show folded reasoning.
	env.adapter.events <- groupEvent("e2", "g1", "u2", "member", "群聊思考", true, "m2")
	groupOut := waitOutbound(t, env.adapter)
	if groupOut.StreamKey != "" || groupOut.Text != prefix+finalText {
		t.Fatalf("group reasoning outbound = %+v", groupOut)
	}

	// Reasoning is never persisted into the transcript.
	c2cKey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"}
	sess, err := env.app.sessions.Get(ctx, c2cKey)
	if err != nil {
		t.Fatalf("c2c session: %v", err)
	}
	msgs, _ := env.app.db.RecentMessages(ctx, sess.ID, sess.Epoch, 20)
	if len(msgs) != 2 || msgs[1].Content != finalText {
		t.Fatalf("transcript leaked reasoning: %+v", msgs)
	}

	// Hot toggle off: subsequent replies omit the folded block.
	if _, err := env.app.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"agent.show_reasoning": json.RawMessage("false"),
	}}); err != nil {
		t.Fatalf("UpdateSettings show_reasoning: %v", err)
	}
	env.llm.setStreamChunks([]string{"短回复"})
	env.adapter.events <- c2cEvent("e3", "u1", "u1", "小明", "关闭思考展示", "m3")
	out := waitOutbound(t, env.adapter)
	if out.Text != "短回复" || strings.Contains(out.Text, "<details>") {
		t.Fatalf("hidden reasoning outbound = %+v", out)
	}
}
