package app

import (
	"strings"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

func TestCompactCommandEndToEnd(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return strings.Replace(baseConfigYAML(u), "  history_limit: 10", "  history_limit: 10\n  context:\n    keep_recent: 1", 1)
	})
	key := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "owner-1"}
	sess, err := env.app.sessions.GetOrCreate(t.Context(), key)
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	for _, content := range []string{"第一条", "第二条", "第三条"} {
		if _, err := env.app.db.AppendMessage(t.Context(), session.Message{
			ChannelID: "qq-main", SessionID: sess.ID, Epoch: sess.Epoch, Role: "user", SenderID: "owner-1", Content: content,
		}); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "owner-1", "owner-1", "主人", "/compact", "m1")
	out := waitOutbound(t, env.adapter)
	if out.Text != "已压缩 2 条历史记录，并开启新会话。" {
		t.Fatalf("compact reply = %q", out.Text)
	}
	refreshed, err := env.app.sessions.GetOrCreate(t.Context(), key)
	if err != nil {
		t.Fatalf("GetOrCreate after compact: %v", err)
	}
	if refreshed.ID != sess.ID || refreshed.Epoch != 1 {
		t.Fatalf("cached session after compact = %+v", refreshed)
	}
	old, err := env.app.db.EpochMessages(t.Context(), sess.ID, 0)
	if err != nil || len(old) != 0 {
		t.Fatalf("old epoch active = %+v, %v", old, err)
	}
	active, err := env.app.db.EpochMessages(t.Context(), sess.ID, refreshed.Epoch)
	if err != nil {
		t.Fatalf("EpochMessages: %v", err)
	}
	if len(active) != 2 || active[0].Content != "第三条" || active[1].Role != "summary" {
		t.Fatalf("active messages = %+v", active)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 1 || !strings.Contains(calls[0].Messages[0].text(), "摘要器") {
		t.Fatalf("summary call = %+v", calls)
	}
}

func TestStatusShowsUsageAndContext(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "owner-1", "owner-1", "主人", "你好", "m1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:你好" {
		t.Fatalf("turn reply = %q", out.Text)
	}
	env.adapter.events <- c2cEvent("e2", "owner-1", "owner-1", "主人", "/status", "m2")
	status := waitOutbound(t, env.adapter).Text
	for _, want := range []string{
		"预设：（无）（默认）",
		"用量：累计输入 10 / 输出 4 / 缓存 0 tokens（1 轮）",
		"上下文：约 ",
		"/ 64000 tokens",
	} {
		if !strings.Contains(status, want) {
			t.Errorf("status missing %q: %q", want, status)
		}
	}
}
