package sticker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	maxTags      = 30
	maxTagRunes  = 40
	maxStemRunes = 60
	maxCatRunes  = 40
)

// NormalizeTags splits, trims, de-duplicates and validates admin-supplied tags.
func NormalizeTags(in []string) ([]string, error) {
	seen := make(map[string]bool)
	var out []string
	for _, raw := range in {
		for _, t := range parseRawTags(raw) {
			if utf8.RuneCountInString(t) > maxTagRunes {
				return nil, fmt.Errorf("%w：单个标签最多 %d 个字", ErrInvalidInput, maxTagRunes)
			}
			key := strings.ToLower(t)
			if seen[key] {
				continue
			}
			if len(out) >= maxTags {
				return nil, fmt.Errorf("%w：标签最多 %d 个", ErrInvalidInput, maxTags)
			}
			seen[key] = true
			out = append(out, t)
		}
	}
	return out, nil
}

// Add stores an uploaded image under root/<category>/<name>.<ext>. A numeric
// suffix is appended when a file with the same name already exists. Tags are
// written to the <name>.tags sidecar.
func (l *Library) Add(category, filename string, data []byte, tags []string) (Item, error) {
	if l == nil || strings.TrimSpace(l.root) == "" {
		return Item{}, fmt.Errorf("%w：梗图库目录未配置", ErrInvalidInput)
	}
	cat, err := cleanCategory(category)
	if err != nil {
		return Item{}, err
	}
	stem, ext, err := cleanFilename(filename)
	if err != nil {
		return Item{}, err
	}
	if len(data) == 0 {
		return Item{}, fmt.Errorf("%w：文件为空", ErrInvalidInput)
	}
	if len(data) > MaxBytes {
		return Item{}, fmt.Errorf("%w：最大 %d MB", ErrTooLarge, MaxBytes>>20)
	}
	detected := detectImageExt(data)
	if detected == "" {
		return Item{}, fmt.Errorf("%w：无法识别的图片内容", ErrUnsupported)
	}
	if !extMatches(ext, detected) {
		return Item{}, fmt.Errorf("%w：扩展名 %s 与图片内容不符", ErrUnsupported, ext)
	}
	normalized, err := NormalizeTags(tags)
	if err != nil {
		return Item{}, err
	}

	catPath := filepath.Join(l.root, cat)
	if err := os.MkdirAll(catPath, 0o755); err != nil {
		return Item{}, fmt.Errorf("sticker: create category dir: %w", err)
	}
	var (
		dest      string
		finalFile string
		fh        *os.File
	)
	for i := 0; i < 1000; i++ {
		name := stem + ext
		if i > 0 {
			name = fmt.Sprintf("%s-%d%s", stem, i+1, ext)
		}
		path := filepath.Join(catPath, name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return Item{}, fmt.Errorf("sticker: create file: %w", err)
		}
		dest, finalFile, fh = path, name, f
		break
	}
	if fh == nil {
		return Item{}, fmt.Errorf("%w：同名文件过多", ErrInvalidInput)
	}
	if _, err := fh.Write(data); err != nil {
		_ = fh.Close()
		_ = os.Remove(dest)
		return Item{}, fmt.Errorf("sticker: write file: %w", err)
	}
	if err := fh.Close(); err != nil {
		_ = os.Remove(dest)
		return Item{}, fmt.Errorf("sticker: close file: %w", err)
	}
	finalStem := strings.TrimSuffix(finalFile, filepath.Ext(finalFile))
	if len(normalized) > 0 {
		if err := os.WriteFile(filepath.Join(catPath, finalStem+".tags"), []byte(strings.Join(normalized, ", ")), 0o644); err != nil {
			_ = os.Remove(dest)
			return Item{}, fmt.Errorf("sticker: write tags: %w", err)
		}
	}
	if it, ok := l.find(cat, finalFile); ok {
		return it, nil
	}
	return Item{}, fmt.Errorf("%w：%s/%s", ErrNotFound, cat, finalFile)
}

// SetTags replaces the sidecar tags of an existing sticker. Empty tags remove
// the sidecar file entirely.
func (l *Library) SetTags(category, file string, tags []string) (Item, error) {
	if l == nil || strings.TrimSpace(l.root) == "" {
		return Item{}, fmt.Errorf("%w：梗图库目录未配置", ErrInvalidInput)
	}
	item, ok := l.find(category, file)
	if !ok {
		return Item{}, fmt.Errorf("%w：%s/%s", ErrNotFound, category, file)
	}
	normalized, err := NormalizeTags(tags)
	if err != nil {
		return Item{}, err
	}
	catPath := filepath.Join(l.root, item.Category)
	seen := make(map[string]bool)
	for _, p := range []string{
		filepath.Join(catPath, item.Name+".tags"),
		filepath.Join(catPath, item.File+".tags"),
	} {
		if seen[p] {
			continue
		}
		seen[p] = true
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Item{}, fmt.Errorf("sticker: remove old tags: %w", err)
		}
	}
	if len(normalized) > 0 {
		if err := os.WriteFile(filepath.Join(catPath, item.Name+".tags"), []byte(strings.Join(normalized, ", ")), 0o644); err != nil {
			return Item{}, fmt.Errorf("sticker: write tags: %w", err)
		}
	}
	if it, ok := l.find(item.Category, item.File); ok {
		return it, nil
	}
	return Item{}, fmt.Errorf("%w：%s/%s", ErrNotFound, category, file)
}

// Delete removes a sticker image and its sidecar tag files.
func (l *Library) Delete(category, file string) error {
	if l == nil || strings.TrimSpace(l.root) == "" {
		return fmt.Errorf("%w：梗图库目录未配置", ErrInvalidInput)
	}
	item, ok := l.find(category, file)
	if !ok {
		return fmt.Errorf("%w：%s/%s", ErrNotFound, category, file)
	}
	catPath := filepath.Join(l.root, item.Category)
	if err := os.Remove(item.Path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w：%s/%s", ErrNotFound, category, file)
		}
		return fmt.Errorf("sticker: delete file: %w", err)
	}
	for _, p := range []string{
		filepath.Join(catPath, item.Name+".tags"),
		filepath.Join(catPath, item.File+".tags"),
	} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("sticker: delete tags: %w", err)
		}
	}
	_ = os.Remove(catPath)
	return nil
}

// Read returns the image bytes and MIME type of an indexed sticker.
func (l *Library) Read(category, file string) ([]byte, string, error) {
	if l == nil || strings.TrimSpace(l.root) == "" {
		return nil, "", fmt.Errorf("%w：梗图库目录未配置", ErrInvalidInput)
	}
	item, ok := l.find(category, file)
	if !ok {
		return nil, "", fmt.Errorf("%w：%s/%s", ErrNotFound, category, file)
	}
	data, err := os.ReadFile(item.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", fmt.Errorf("%w：%s/%s", ErrNotFound, category, file)
		}
		return nil, "", fmt.Errorf("sticker: read file: %w", err)
	}
	return data, imageMIME(filepath.Ext(item.File)), nil
}

func (l *Library) find(category, file string) (Item, bool) {
	for _, it := range l.List() {
		if it.Category == category && it.File == file {
			return it, true
		}
	}
	return Item{}, false
}

func cleanCategory(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("%w：分类不能为空", ErrInvalidInput)
	}
	if utf8.RuneCountInString(s) > maxCatRunes {
		return "", fmt.Errorf("%w：分类名称最多 %d 个字", ErrInvalidInput, maxCatRunes)
	}
	if s == "." || s == ".." || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") {
		return "", fmt.Errorf("%w：分类名称不能以点开头或结尾", ErrInvalidInput)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) {
			return "", fmt.Errorf("%w：分类名称包含非法字符", ErrInvalidInput)
		}
	}
	return s, nil
}

func cleanFilename(raw string) (stem, ext string, err error) {
	base := baseName(raw)
	if base == "" {
		return "", "", fmt.Errorf("%w：文件名不能为空", ErrInvalidInput)
	}
	origExt := filepath.Ext(base)
	ext = strings.ToLower(origExt)
	if !imageExts[ext] {
		return "", "", fmt.Errorf("%w：仅支持 png/jpg/jpeg/gif/webp/bmp", ErrUnsupported)
	}
	stem = strings.TrimSpace(strings.TrimSuffix(base, origExt))
	if stem == "" || stem == "." || stem == ".." || strings.HasPrefix(stem, ".") || strings.HasSuffix(stem, ".") {
		return "", "", fmt.Errorf("%w：文件名不合法", ErrInvalidInput)
	}
	if utf8.RuneCountInString(stem) > maxStemRunes {
		return "", "", fmt.Errorf("%w：文件名最多 %d 个字", ErrInvalidInput, maxStemRunes)
	}
	for _, r := range stem {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) {
			return "", "", fmt.Errorf("%w：文件名包含非法字符", ErrInvalidInput)
		}
	}
	return stem, ext, nil
}

func baseName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndexAny(name, "/\\"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

func detectImageExt(data []byte) string {
	switch {
	case len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n":
		return ".png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return ".jpg"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return ".gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return ".webp"
	case len(data) >= 2 && data[0] == 'B' && data[1] == 'M':
		return ".bmp"
	}
	return ""
}

func extMatches(ext, detected string) bool {
	if ext == detected {
		return true
	}
	return detected == ".jpg" && (ext == ".jpg" || ext == ".jpeg")
}

func imageMIME(ext string) string {
	switch strings.ToLower(ext) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	}
	return "application/octet-stream"
}
