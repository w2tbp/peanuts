package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersonaHotReloadAndStickerLevel(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		base := baseConfigYAML(u)
		off := "rules:\n  quiet_window:\n    idle_ms: 0"
		on := "rules:\n  quiet_window:\n    idle_ms: 0\n  sticker_level: active"
		return strings.Replace(base, off, on, 1)
	})
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	groupPath := filepath.Join(env.dir, "persona", "group.md")
	writeGroup := func(content string) {
		t.Helper()
		if err := os.WriteFile(groupPath, []byte(content), 0o644); err != nil {
			t.Fatalf("write group persona: %v", err)
		}
	}
	writeGroup("群人格v1\n- 手里有梗图库（peanuts-sticker）\n尾注")

	env.adapter.events <- groupEvent("e1", "g1", "u1", "member-u1", "在吗", true, "gm1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:在吗" {
		t.Fatalf("first reply = %q", out.Text)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 1 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	sys := calls[0].Messages[0].text()
	if !strings.Contains(sys, "群人格v1") {
		t.Fatalf("system prompt missing group persona: %q", sys)
	}
	// Seeded sticker-levels.md active block replaced the anchor line.
	if !strings.Contains(sys, "吐槽、认怂、看戏、无语") || strings.Contains(sys, "- 手里有梗图库（peanuts-sticker）\n尾注") {
		t.Fatalf("sticker active rewrite missing: %q", sys)
	}

	// Editing persona/group.md takes effect on the next turn without restart.
	writeGroup("群人格v2（已热更新）\n- 手里有梗图库（peanuts-sticker）\n尾注")
	env.adapter.events <- groupEvent("e2", "g1", "u1", "member-u1", "再看一次", true, "gm2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:再看一次" {
		t.Fatalf("second reply = %q", out.Text)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	sys2 := calls[1].Messages[0].text()
	if !strings.Contains(sys2, "群人格v2（已热更新）") || strings.Contains(sys2, "群人格v1") {
		t.Fatalf("persona hot reload failed: %q", sys2)
	}
}

func TestAppWorldbookKeywordInjection(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		base := baseConfigYAML(u)
		off := "rules:\n  quiet_window:\n    idle_ms: 0"
		on := "rules:\n  quiet_window:\n    idle_ms: 0"
		return strings.Replace(base, off, on, 1)
	})
	wbDir := filepath.Join(env.dir, "persona", "worldbook")
	if err := os.MkdirAll(wbDir, 0o755); err != nil {
		t.Fatalf("mkdir worldbook: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wbDir, "coffee.md"), []byte(`---
keywords: [咖啡, 拿铁]
scope: group
---
群里的咖啡话题设定。
`), 0o644); err != nil {
		t.Fatalf("write worldbook: %v", err)
	}
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- groupEvent("e1", "g1", "u1", "群友", "今天喝咖啡了吗", true, "gm1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:今天喝咖啡了吗" {
		t.Fatalf("matched reply = %q", out.Text)
	}
	env.adapter.events <- groupEvent("e2", "g1", "u1", "群友", "今晚吃什么", true, "gm2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:今晚吃什么" {
		t.Fatalf("unmatched reply = %q", out.Text)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	if sys := calls[0].Messages[0].text(); !strings.Contains(sys, "群里的咖啡话题设定") {
		t.Fatalf("matched system prompt missing worldbook: %q", sys)
	}
	if sys := calls[1].Messages[0].text(); strings.Contains(sys, "群里的咖啡话题设定") {
		t.Fatalf("unmatched system prompt leaked worldbook: %q", sys)
	}
}
