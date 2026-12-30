package app

import (
	"strings"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

func TestPresetCommandAndRuntimeApplication(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return baseConfigYAML(u) + `
presets:
  default:
    description: 日常
    prompt: "默认预设片段"
  code:
    description: 写代码
    prompt: "写代码预设片段"
    tools: [qq_send]
`
	})
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	// Empty session preset follows the configured default preset.
	env.adapter.events <- c2cEvent("e0", "owner-1", "owner-1", "主人", "你好", "m0")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:你好" {
		t.Fatalf("default turn reply = %q", out.Text)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 1 || !strings.Contains(calls[0].Messages[0].text(), "默认预设片段") {
		t.Fatalf("default preset prompt missing: %+v", calls)
	}

	// Owner switches preset via slash command.
	env.adapter.events <- c2cEvent("e1", "owner-1", "owner-1", "主人", "/preset code", "m1")
	out := waitOutbound(t, env.adapter)
	if !strings.Contains(out.Text, "已切换当前会话预设为 code") {
		t.Fatalf("preset switch reply = %q", out.Text)
	}
	key := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "owner-1"}
	sess, err := env.app.sessions.Get(t.Context(), key)
	if err != nil || sess.Preset != "code" {
		t.Fatalf("session preset = %+v, %v", sess, err)
	}

	// Next turn uses the switched preset prompt without restart.
	env.adapter.events <- c2cEvent("e2", "owner-1", "owner-1", "主人", "继续", "m2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:继续" {
		t.Fatalf("switched turn reply = %q", out.Text)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d, want 2", len(calls))
	}
	sys := calls[1].Messages[0].text()
	if !strings.Contains(sys, "写代码预设片段") || strings.Contains(sys, "默认预设片段") {
		t.Fatalf("switched preset prompt not applied: %q", sys)
	}
}
