// Package sticker indexes the local sticker gallery rooted at <data>/stickers.
// Gallery layout: <root>/<category>/<file>.<image-ext>, with optional sidecar
// tag files <name>.tags or <name>.<ext>.tags. The index is rebuilt from disk on
// demand so added, removed or edited stickers take effect on the next lookup.
package sticker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var (
	ErrEmpty        = errors.New("梗图库为空，无法发送")
	ErrNotFound     = errors.New("没有找到匹配的梗图")
	ErrOutOfRange   = errors.New("梗图序号不存在")
	ErrAmbiguous    = errors.New("匹配到多张梗图")
	ErrInvalidArgs  = errors.New("需要提供梗图序号 index 或标签 tag")
	ErrInvalidInput = errors.New("梗图参数无效")
	ErrUnsupported  = errors.New("不支持的图片格式")
	ErrTooLarge     = errors.New("梗图文件过大")
)

// MaxBytes is the largest sticker upload accepted by the admin API.
const MaxBytes = 8 << 20

// Item is one indexed sticker. Index is 1-based over the sorted gallery order
// (category name, then file name).
type Item struct {
	Index        int
	Category     string
	Name         string // file name without extension
	File         string // file name with extension
	Path         string // absolute or root-joined path for sending
	Tags         []string
	ExplicitTags []string // tags stored in the sidecar file, editable from the admin
	Size         int64
	UpdatedAt    time.Time
}

// AmbiguousError reports a tag query matching more than one sticker.
type AmbiguousError struct {
	Query      string
	Candidates []Item
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%s：%q 匹配到 %d 张", ErrAmbiguous, e.Query, len(e.Candidates))
}

func (e *AmbiguousError) Unwrap() error { return ErrAmbiguous }

// Library scans a sticker directory. It holds no mutable state; every call
// reads the directory tree so edits are visible immediately.
type Library struct {
	root string
}

func New(root string) *Library {
	return &Library{root: root}
}

func (l *Library) Dir() string {
	if l == nil {
		return ""
	}
	return l.root
}

var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".bmp": true,
}

// List returns the current index sorted by category and file name.
func (l *Library) List() []Item {
	if l == nil || strings.TrimSpace(l.root) == "" {
		return nil
	}
	cats, err := os.ReadDir(l.root)
	if err != nil {
		return nil
	}
	sort.Slice(cats, func(i, j int) bool { return cats[i].Name() < cats[j].Name() })
	var items []Item
	for _, cat := range cats {
		name := cat.Name()
		if !cat.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		catPath := filepath.Join(l.root, name)
		files, err := os.ReadDir(catPath)
		if err != nil {
			continue
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Name() < files[j].Name() })
		for _, f := range files {
			fname := f.Name()
			if f.IsDir() || strings.HasPrefix(fname, ".") || f.Type()&os.ModeSymlink != 0 {
				continue
			}
			ext := strings.ToLower(filepath.Ext(fname))
			if !imageExts[ext] {
				continue
			}
			info, err := f.Info()
			if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
				continue
			}
			stem := strings.TrimSuffix(fname, filepath.Ext(fname))
			explicit := sidecarTags(catPath, fname, stem)
			items = append(items, Item{
				Index:        len(items) + 1,
				Category:     name,
				Name:         stem,
				File:         fname,
				Path:         filepath.Join(catPath, fname),
				Tags:         collectTags(explicit, stem, name),
				ExplicitTags: explicit,
				Size:         info.Size(),
				UpdatedAt:    info.ModTime(),
			})
		}
	}
	return items
}

// Resolve picks a sticker by 1-based index, or by tag when index <= 0.
// Tag matching tries exact tag/category/name matches first, then substring
// matches; more than one candidate returns *AmbiguousError.
func (l *Library) Resolve(index int, tag string) (Item, error) {
	items := l.List()
	if len(items) == 0 {
		return Item{}, ErrEmpty
	}
	if index < 0 {
		return Item{}, fmt.Errorf("%w：%d（当前共 %d 张）", ErrOutOfRange, index, len(items))
	}
	if index > 0 {
		if index > len(items) {
			return Item{}, fmt.Errorf("%w：%d（当前共 %d 张）", ErrOutOfRange, index, len(items))
		}
		return items[index-1], nil
	}
	q := strings.ToLower(strings.TrimSpace(tag))
	if q == "" {
		return Item{}, ErrInvalidArgs
	}
	exact := matchItems(items, q, true)
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(exact) > 1 {
		return Item{}, &AmbiguousError{Query: q, Candidates: exact}
	}
	partial := matchItems(items, q, false)
	if len(partial) == 1 {
		return partial[0], nil
	}
	if len(partial) > 1 {
		return Item{}, &AmbiguousError{Query: q, Candidates: partial}
	}
	return Item{}, fmt.Errorf("%w：%s", ErrNotFound, strings.TrimSpace(tag))
}

func matchItems(items []Item, q string, exact bool) []Item {
	var out []Item
	for _, it := range items {
		matched := false
		for _, t := range it.Tags {
			lt := strings.ToLower(t)
			if exact {
				if lt == q {
					matched = true
					break
				}
			} else if strings.Contains(lt, q) {
				matched = true
				break
			}
		}
		if matched {
			out = append(out, it)
		}
	}
	return out
}

// Overview returns the compact sticker instructions plus category counts for
// the system prompt. It never lists individual files or filesystem paths.
func (l *Library) Overview() string {
	items := l.List()
	if len(items) == 0 {
		return ""
	}
	counts := make(map[string]int)
	var cats []string
	for _, it := range items {
		if counts[it.Category] == 0 {
			cats = append(cats, it.Category)
		}
		counts[it.Category]++
	}
	sort.Strings(cats)
	parts := make([]string, 0, len(cats))
	for _, c := range cats {
		parts = append(parts, fmt.Sprintf("%s（%d 张）", c, counts[c]))
	}
	var b strings.Builder
	b.WriteString("可用工具 sticker_send 按序号（index）或标签（tag）发送一张梗图。")
	b.WriteString("\n分类概览：")
	b.WriteString(strings.Join(parts, "、"))
	b.WriteString("\n选图方式：已知序号直接传 index；只记得画面、情绪或分类就传 tag 关键词（分类名、文件名或 .tags 标签均可匹配），返回多个候选时再按候选序号用 index 指定。每次只发一张，回复里不要提到本地路径。")
	return b.String()
}

func collectTags(explicit []string, stem, category string) []string {
	var tags []string
	seen := make(map[string]bool)
	add := func(t string) {
		t = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(t), "#"))
		if t == "" {
			return
		}
		key := strings.ToLower(t)
		if seen[key] {
			return
		}
		seen[key] = true
		tags = append(tags, t)
	}
	for _, t := range explicit {
		add(t)
	}
	add(stem)
	add(category)
	for _, t := range splitTags(strings.NewReplacer("_", " ", "-", " ").Replace(stem)) {
		add(t)
	}
	return tags
}

func sidecarTags(dir, fname, stem string) []string {
	candidates := []string{
		filepath.Join(dir, stem+".tags"),
		filepath.Join(dir, fname+".tags"),
	}
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if tags := parseRawTags(string(data)); len(tags) > 0 {
			return tags
		}
	}
	return nil
}

func parseRawTags(s string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, t := range splitTags(s) {
		t = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(t), "#"))
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
	}
	return out
}

func splitTags(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case ',', '，', '、', ';', '；', '\n', '\r', '\t', ' ', '　':
			return true
		}
		return false
	})
}
