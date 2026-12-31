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
	if !strings.Contains(dp.System, "### a\n教训A") || !strings.Contains(dp.System, "### b\n教训B") {
		t.Fatalf("lessons missing filename headings: %q", dp.System)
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

func TestParseAndApplyStickerLevels(t *testing.T) {
	doc := `# 说明
## quiet
- 只在点名时配（peanuts-sticker）

## active
- 默认配一张（peanuts-sticker）
- 连着两轮纯文字先翻索引

## bogus
- 忽略

## normal
- 不应生效
`
	blocks := persona.ParseStickerLevels(doc)
	if blocks["quiet"] != "- 只在点名时配（peanuts-sticker）" {
		t.Fatalf("quiet block = %q", blocks["quiet"])
	}
	if blocks["active"] != "- 默认配一张（peanuts-sticker）\n- 连着两轮纯文字先翻索引" {
		t.Fatalf("active block = %q", blocks["active"])
	}
	if _, ok := blocks["bogus"]; ok {
		t.Fatal("unknown level should be ignored")
	}

	text := "第一行\n你可以用 peanuts-sticker 发梗图\n第三行"
	if got := persona.ApplyStickerLevel(text, persona.StickerNormal, blocks); got != text {
		t.Fatalf("normal must be identity, got %q", got)
	}
	if got := persona.ApplyStickerLevel(text, persona.StickerOff, blocks); got != "第一行\n第三行" {
		t.Fatalf("off = %q", got)
	}
	wantQuiet := "第一行\n" + blocks["quiet"] + "\n第三行"
	if got := persona.ApplyStickerLevel(text, persona.StickerQuiet, blocks); got != wantQuiet {
		t.Fatalf("quiet = %q, want %q", got, wantQuiet)
	}
	wantActive := "第一行\n" + blocks["active"] + "\n第三行"
	if got := persona.ApplyStickerLevel(text, persona.StickerActive, blocks); got != wantActive {
		t.Fatalf("active = %q, want %q", got, wantActive)
	}
	if strings.Count(persona.ApplyStickerLevel(text, persona.StickerActive, blocks), persona.StickerAnchor) != 1 {
		t.Fatal("active replacement must not duplicate the anchor")
	}

	noAnchor := "第一行\n第二行"
	if got := persona.ApplyStickerLevel(noAnchor, persona.StickerActive, blocks); got != noAnchor {
		t.Fatalf("missing anchor must be identity, got %q", got)
	}
	if got := persona.ApplyStickerLevel(text, persona.StickerActive, persona.StickerBlocks{}); got != text {
		t.Fatalf("missing block must be identity, got %q", got)
	}
	if got := persona.ApplyStickerLevel(text, persona.StickerQuiet, nil); got != text {
		t.Fatalf("nil blocks must be identity, got %q", got)
	}
}

func TestFileLoaderStickerLevelsHotReload(t *testing.T) {
	dir := t.TempDir()
	group := filepath.Join(dir, "group.md")
	levels := filepath.Join(dir, "sticker-levels.md")
	writeFile(t, group, "群人格\n- 可以用 peanuts-sticker 发梗图\n结束")
	writeFile(t, levels, "## quiet\n- 安静档（peanuts-sticker）\n\n## active\n- 积极档（peanuts-sticker）\n- 多翻索引")

	loader := persona.NewFileLoaderOptions(persona.FileLoaderOptions{
		DirectFile:        filepath.Join(dir, "direct.md"),
		GroupFile:         group,
		StickerLevelsFile: levels,
		Enabled:           true,
		Log:               slog.New(slog.DiscardHandler),
	})
	ctx := context.Background()

	p, err := loader.LoadWithLevel(ctx, channel.ScopeGroup, persona.StickerActive)
	if err != nil {
		t.Fatalf("load active: %v", err)
	}
	if !strings.Contains(p.System, "积极档（peanuts-sticker）") || !strings.Contains(p.System, "多翻索引") {
		t.Fatalf("active prompt = %q", p.System)
	}
	if strings.Contains(p.System, "可以用 peanuts-sticker 发梗图") {
		t.Fatalf("anchor line should be replaced: %q", p.System)
	}

	p, _ = loader.LoadWithLevel(ctx, channel.ScopeGroup, persona.StickerOff)
	if strings.Contains(p.System, "peanuts-sticker") {
		t.Fatalf("off should drop anchor line: %q", p.System)
	}
	p, _ = loader.LoadWithLevel(ctx, channel.ScopeGroup, persona.StickerNormal)
	if !strings.Contains(p.System, "可以用 peanuts-sticker 发梗图") {
		t.Fatalf("normal should keep original line: %q", p.System)
	}
	// Direct chat has no anchor line: every level is identity.
	direct, _ := loader.LoadWithLevel(ctx, channel.ScopeC2C, persona.StickerActive)
	if direct.System != persona.BaseRules {
		t.Fatalf("direct prompt changed by sticker level: %q", direct.System)
	}

	// Editing the levels file takes effect on the next load without restart.
	writeFile(t, levels, "## quiet\n- 安静档\n\n## active\n- 改版积极档（peanuts-sticker）")
	p, _ = loader.LoadWithLevel(ctx, channel.ScopeGroup, persona.StickerActive)
	if !strings.Contains(p.System, "改版积极档") || strings.Contains(p.System, "多翻索引") {
		t.Fatalf("reloaded active prompt = %q", p.System)
	}
}

func TestFileLoaderDisabledReturnsEmptyPrompt(t *testing.T) {
	dir := t.TempDir()
	direct := filepath.Join(dir, "direct.md")
	writeFile(t, direct, "私聊人格")
	loader := persona.NewFileLoaderOptions(persona.FileLoaderOptions{
		DirectFile: direct,
		Enabled:    false,
		Log:        slog.New(slog.DiscardHandler),
	})
	p, err := loader.Load(context.Background(), channel.ScopeC2C)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if p.System != "" {
		t.Fatalf("disabled persona prompt = %q, want empty", p.System)
	}
}

func TestFileLoaderWorldbookKeywordAndScope(t *testing.T) {
	dir := t.TempDir()
	group := filepath.Join(dir, "group.md")
	worldbook := filepath.Join(dir, "worldbook")
	writeFile(t, group, "群聊人格")
	writeFile(t, filepath.Join(worldbook, "b-coffee.md"), `---
keywords: [咖啡, 拿铁]
scope: group
---
咖啡相关知识：拿铁是咖啡加牛奶。
`)
	writeFile(t, filepath.Join(worldbook, "a-direct.md"), `---
keywords: 咖啡
scope: c2c
---
私聊咖啡知识。
`)
	writeFile(t, filepath.Join(worldbook, "c-all.md"), `---
keywords:
  - 甜点
  - 蛋糕
  - Cake
---
通用甜点知识。
`)
	writeFile(t, filepath.Join(worldbook, "d-nokeywords.md"), `---
scope: all
---
缺少关键词，不应注入。
`)
	writeFile(t, filepath.Join(worldbook, "e-invalid.md"), `没有 front matter。`)

	loader := persona.NewFileLoaderOptions(persona.FileLoaderOptions{
		DirectFile:        filepath.Join(dir, "direct.md"),
		GroupFile:         group,
		WorldbookDir:      worldbook,
		StickerLevelsFile: filepath.Join(dir, "levels.md"),
		Enabled:           true,
		Log:               slog.New(slog.DiscardHandler),
	})
	ctx := context.Background()

	p, err := loader.LoadWithLevelText(ctx, channel.ScopeGroup, persona.StickerNormal, "想喝 COFFEE 吗")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if strings.Contains(p.System, "COFFEE") && strings.Contains(p.System, "咖啡知识") {
		t.Fatalf("english keyword should not match chinese entry: %q", p.System)
	}
	if strings.Contains(p.System, "私聊咖啡知识") {
		t.Fatalf("c2c worldbook leaked into group prompt: %q", p.System)
	}

	p, err = loader.LoadWithLevelText(ctx, channel.ScopeGroup, persona.StickerNormal, "今天想喝咖啡")
	if err != nil {
		t.Fatalf("load coffee: %v", err)
	}
	if !strings.Contains(p.System, "# 世界书") || !strings.Contains(p.System, "### b-coffee\n咖啡相关知识") {
		t.Fatalf("matched worldbook missing: %q", p.System)
	}
	if strings.Contains(p.System, "私聊咖啡知识") || strings.Contains(p.System, "通用甜点知识") {
		t.Fatalf("unexpected worldbook entries: %q", p.System)
	}
	if strings.Contains(p.System, "缺少关键词") || strings.Contains(p.System, "没有 front matter") {
		t.Fatalf("invalid worldbook injected: %q", p.System)
	}

	// Case-insensitive ASCII match and list keywords for c2c scope.
	p, _ = loader.LoadWithLevelText(ctx, channel.ScopeC2C, persona.StickerNormal, "来份 Cake")
	if !strings.Contains(p.System, "通用甜点知识") || strings.Contains(p.System, "咖啡相关知识") {
		t.Fatalf("c2c worldbook prompt = %q", p.System)
	}

	// No keyword hit: worldbook section omitted entirely.
	p, _ = loader.LoadWithLevelText(ctx, channel.ScopeGroup, persona.StickerNormal, "随便聊聊")
	if strings.Contains(p.System, "# 世界书") || strings.Contains(p.System, "咖啡相关知识") {
		t.Fatalf("worldbook injected without keyword: %q", p.System)
	}

	// Hot reload: editing the file updates the injected body next load.
	writeFile(t, filepath.Join(worldbook, "b-coffee.md"), `---
keywords: [咖啡]
scope: group
---
咖啡知识（已热更新）。
`)
	p, _ = loader.LoadWithLevelText(ctx, channel.ScopeGroup, persona.StickerNormal, "咖啡")
	if !strings.Contains(p.System, "已热更新") || strings.Contains(p.System, "拿铁是咖啡加牛奶") {
		t.Fatalf("worldbook hot reload failed: %q", p.System)
	}
}
