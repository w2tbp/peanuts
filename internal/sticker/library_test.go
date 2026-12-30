package sticker_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"peanuts/internal/sticker"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestLibraryListResolveAndOverview(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "开心", "大笑.png"), "PNG")
	write(t, filepath.Join(root, "开心", "大笑.tags"), "笑死, 开心\n#无语")
	write(t, filepath.Join(root, "开心", "无语.jpg"), "JPG")
	write(t, filepath.Join(root, "动物", "猫猫.webp"), "WEBP")
	write(t, filepath.Join(root, "动物", "猫猫.webp.tags"), "猫；震惊")
	// Non-image, hidden and root-level files are ignored.
	write(t, filepath.Join(root, "开心", "notes.md"), "text")
	write(t, filepath.Join(root, "开心", ".隐藏.png"), "PNG")
	write(t, filepath.Join(root, ".hidden", "a.png"), "PNG")
	write(t, filepath.Join(root, "根目录图片.png"), "PNG")

	lib := sticker.New(root)
	items := lib.List()
	if len(items) != 3 {
		t.Fatalf("items = %+v, want 3", items)
	}
	// Sorted by category then file name: 动物/猫猫, 开心/大笑, 开心/无语.
	wants := []struct{ cat, name, file string }{
		{"动物", "猫猫", "猫猫.webp"},
		{"开心", "大笑", "大笑.png"},
		{"开心", "无语", "无语.jpg"},
	}
	for i, w := range wants {
		it := items[i]
		if it.Index != i+1 || it.Category != w.cat || it.Name != w.name || it.File != w.file {
			t.Errorf("item[%d] = %+v, want %+v", i, it, w)
		}
		if !filepath.IsAbs(it.Path) && !strings.HasPrefix(it.Path, root) {
			t.Errorf("item[%d] path = %q", i, it.Path)
		}
	}
	if tags := items[0].Tags; !containsAll(tags, "猫", "震惊", "猫猫", "动物") {
		t.Errorf("猫猫 tags = %v", tags)
	}
	if tags := items[1].Tags; !containsAll(tags, "笑死", "开心", "无语", "大笑") {
		t.Errorf("大笑 tags = %v", tags)
	}
	if tags := items[2].Tags; !containsAll(tags, "无语", "开心") {
		t.Errorf("无语 tags = %v", tags)
	}

	// Index lookup is 1-based.
	if it, err := lib.Resolve(2, ""); err != nil || it.Name != "大笑" {
		t.Fatalf("Resolve(2) = %+v, %v", it, err)
	}
	if _, err := lib.Resolve(4, ""); !errors.Is(err, sticker.ErrOutOfRange) {
		t.Fatalf("Resolve(4) err = %v", err)
	}
	if _, err := lib.Resolve(-1, ""); !errors.Is(err, sticker.ErrOutOfRange) {
		t.Fatalf("Resolve(-1) err = %v", err)
	}

	// Exact sidecar tag, exact category tag, partial substring.
	if it, err := lib.Resolve(0, "笑死"); err != nil || it.Name != "大笑" {
		t.Fatalf("Resolve(sidecar tag) = %+v, %v", it, err)
	}
	if it, err := lib.Resolve(0, "猫"); err != nil || it.Name != "猫猫" {
		t.Fatalf("Resolve(exact tag) = %+v, %v", it, err)
	}
	if it, err := lib.Resolve(0, "大"); err != nil || it.Name != "大笑" {
		t.Fatalf("Resolve(partial) = %+v, %v", it, err)
	}

	// Ambiguous matches report candidates for a follow-up index call.
	_, err := lib.Resolve(0, "开心")
	var amb *sticker.AmbiguousError
	if !errors.As(err, &amb) || !errors.Is(err, sticker.ErrAmbiguous) {
		t.Fatalf("Resolve(开心) err = %v", err)
	}
	if len(amb.Candidates) != 2 || amb.Candidates[0].Name != "大笑" || amb.Candidates[1].Name != "无语" {
		t.Fatalf("candidates = %+v", amb.Candidates)
	}
	if _, err := lib.Resolve(0, "不存在"); !errors.Is(err, sticker.ErrNotFound) {
		t.Fatalf("Resolve(missing) err = %v", err)
	}
	if _, err := lib.Resolve(0, "   "); !errors.Is(err, sticker.ErrInvalidArgs) {
		t.Fatalf("Resolve(empty) err = %v", err)
	}

	ov := lib.Overview()
	if !strings.Contains(ov, "动物（1 张）") || !strings.Contains(ov, "开心（2 张）") {
		t.Fatalf("overview missing category counts: %q", ov)
	}
	if !strings.Contains(ov, "sticker_send") {
		t.Fatalf("overview missing tool hint: %q", ov)
	}
	if strings.Contains(ov, "猫猫.webp") || strings.Contains(ov, root) {
		t.Fatalf("overview must not expose full list or paths: %q", ov)
	}
}

func TestLibraryHotReloadAndEmpty(t *testing.T) {
	root := t.TempDir()
	lib := sticker.New(root)
	if items := lib.List(); len(items) != 0 {
		t.Fatalf("empty root items = %+v", items)
	}
	if ov := lib.Overview(); ov != "" {
		t.Fatalf("empty overview = %q", ov)
	}
	if _, err := lib.Resolve(1, ""); !errors.Is(err, sticker.ErrEmpty) {
		t.Fatalf("empty resolve err = %v", err)
	}
	if _, err := lib.Resolve(0, "猫"); !errors.Is(err, sticker.ErrEmpty) {
		t.Fatalf("empty tag resolve err = %v", err)
	}

	write(t, filepath.Join(root, "日常", "点头.gif"), "GIF")
	if ov := lib.Overview(); !strings.Contains(ov, "日常（1 张）") {
		t.Fatalf("overview after add = %q", ov)
	}
	// New file and tags are visible without restarting the library.
	write(t, filepath.Join(root, "日常", "摇头.gif"), "GIF")
	write(t, filepath.Join(root, "日常", "摇头.tags"), "拒绝 否定")
	if it, err := lib.Resolve(0, "否定"); err != nil || it.Name != "摇头" {
		t.Fatalf("Resolve(new tag) = %+v, %v", it, err)
	}
	if items := lib.List(); len(items) != 2 {
		t.Fatalf("items after add = %+v", items)
	}
	// Editing sidecar tags is picked up immediately.
	write(t, filepath.Join(root, "日常", "点头.tags"), "同意")
	if it, err := lib.Resolve(0, "同意"); err != nil || it.Name != "点头" {
		t.Fatalf("Resolve(edited tag) = %+v, %v", it, err)
	}

	var nilLib *sticker.Library
	if len(nilLib.List()) != 0 || nilLib.Overview() != "" || nilLib.Dir() != "" {
		t.Fatal("nil library must be empty")
	}
}

func containsAll(list []string, want ...string) bool {
	set := make(map[string]bool, len(list))
	for _, s := range list {
		set[s] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}
