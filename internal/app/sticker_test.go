package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveStickerDir(t *testing.T) {
	dataDir := t.TempDir()
	absDir := filepath.Join(t.TempDir(), "absorbed-stickers")
	cases := []struct {
		dataDir, dir, want string
	}{
		{dataDir, "data/stickers", filepath.Join(dataDir, "stickers")},
		{dataDir, "data", dataDir},
		{dataDir, "my-stickers", filepath.Join(dataDir, "my-stickers")},
		{dataDir, "", filepath.Join(dataDir, "stickers")},
		{dataDir, absDir, filepath.Clean(absDir)},
	}
	for _, tc := range cases {
		if got := resolveStickerDir(tc.dataDir, tc.dir); got != tc.want {
			t.Errorf("resolveStickerDir(%q, %q) = %q, want %q", tc.dataDir, tc.dir, got, tc.want)
		}
	}
}

func TestStickerOverviewWiringFromDataDir(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	writeSticker := func(cat, name string, tags string) {
		t.Helper()
		dir := filepath.Join(env.dir, "stickers", cat)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("PNGDATA"), 0o644); err != nil {
			t.Fatalf("write sticker: %v", err)
		}
		if tags != "" {
			tagPath := filepath.Join(dir, strings.TrimSuffix(name, filepath.Ext(name))+".tags")
			if err := os.WriteFile(tagPath, []byte(tags), 0o644); err != nil {
				t.Fatalf("write tags: %v", err)
			}
		}
	}

	writeSticker("开心", "大笑.png", "笑死")
	env.adapter.events <- groupEvent("e1", "g1", "u1", "member-u1", "在吗", true, "gm1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:在吗" {
		t.Fatalf("reply = %q", out.Text)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 1 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	sys := calls[0].Messages[0].text()
	if !strings.Contains(sys, "[梗图库]\n") || !strings.Contains(sys, "分类概览：开心（1 张）") {
		t.Fatalf("system prompt missing sticker overview from data dir: %q", sys)
	}
	if strings.Contains(sys, env.dir) || strings.Contains(sys, "大笑.png") {
		t.Fatalf("overview leaked path or file list: %q", sys)
	}
	if strings.Index(sys, "[梗图库]") > strings.Index(sys, "[当前会话]") {
		t.Fatalf("sticker overview out of order: %q", sys)
	}

	// Hot add: a new category shows up on the next turn without restart.
	writeSticker("动物", "猫猫.jpg", "")
	env.adapter.events <- groupEvent("e2", "g1", "u1", "member-u1", "再来", true, "gm2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:再来" {
		t.Fatalf("second reply = %q", out.Text)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	sys2 := calls[1].Messages[0].text()
	if !strings.Contains(sys2, "动物（1 张）") || !strings.Contains(sys2, "开心（1 张）") {
		t.Fatalf("hot-added sticker missing from overview: %q", sys2)
	}
}
