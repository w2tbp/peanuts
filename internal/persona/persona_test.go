package persona_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/persona"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestFileLoaderDirectGroupAndLessons(t *testing.T) {
	dir := t.TempDir()
	direct := filepath.Join(dir, "direct.md")
	group := filepath.Join(dir, "group.md")
	lessons := filepath.Join(dir, "lessons")
	writeFile(t, direct, "私聊人格")
	writeFile(t, group, "群聊人格")
	writeFile(t, filepath.Join(lessons, "b.md"), "教训B")
	writeFile(t, filepath.Join(lessons, "a.md"), "教训A")
	writeFile(t, filepath.Join(lessons, "ignore.txt"), "忽略")

	loader := persona.NewFileLoader(direct, group, lessons, slog.New(slog.DiscardHandler))
	ctx := context.Background()

	dp, err := loader.Load(ctx, channel.ScopeC2C)
	if err != nil {
		t.Fatalf("load direct: %v", err)
	}
	if !strings.Contains(dp.System, persona.BaseRules) || !strings.Contains(dp.System, "私聊人格") {
		t.Fatalf("direct prompt = %q", dp.System)
	}
	if strings.Contains(dp.System, "群聊人格") {
		t.Fatalf("direct prompt leaked group persona: %q", dp.System)
	}
	ia, ib := strings.Index(dp.System, "教训A"), strings.Index(dp.System, "教训B")
	if ia < 0 || ib < 0 || ia > ib {
		t.Fatalf("lessons not sorted: %q", dp.System)
	}
	if strings.Contains(dp.System, "忽略") {
		t.Fatalf("non-md lesson included: %q", dp.System)
	}

	gp, err := loader.Load(ctx, channel.ScopeGroup)
	if err != nil || !strings.Contains(gp.System, "群聊人格") || strings.Contains(gp.System, "私聊人格") {
		t.Fatalf("group prompt = %q, %v", gp.System, err)
	}

	// Hot reload on content change (size changes to guarantee stat difference).
	writeFile(t, direct, "私聊人格（改版）")
	dp2, err := loader.Load(ctx, channel.ScopeC2C)
	if err != nil || !strings.Contains(dp2.System, "改版") {
		t.Fatalf("reloaded prompt = %q, %v", dp2.System, err)
	}

	// Deleted file is evicted from the cache and omitted.
	if err := os.Remove(direct); err != nil {
		t.Fatalf("remove: %v", err)
	}
	dp3, err := loader.Load(ctx, channel.ScopeC2C)
	if err != nil || strings.Contains(dp3.System, "改版") {
		t.Fatalf("prompt after delete = %q, %v", dp3.System, err)
	}
}

func TestFileLoaderMissingFilesFallback(t *testing.T) {
	dir := t.TempDir()
	loader := persona.NewFileLoader(
		filepath.Join(dir, "nope.md"),
		filepath.Join(dir, "nope2.md"),
		filepath.Join(dir, "no-lessons"),
		slog.New(slog.DiscardHandler),
	)
	p, err := loader.Load(context.Background(), channel.ScopeGroup)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if p.System != persona.BaseRules {
		t.Fatalf("fallback prompt = %q", p.System)
	}
}
