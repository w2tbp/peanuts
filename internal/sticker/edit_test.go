package sticker_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"peanuts/internal/sticker"
)

func TestLibraryAddSetTagsDeleteRead(t *testing.T) {
	root := t.TempDir()
	lib := sticker.New(root)
	png := append([]byte("\x89PNG\r\n\x1a\n"), []byte("payload")...)

	it, err := lib.Add("开心", "大笑.png", png, []string{"笑死", "开心", "笑死"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if it.Category != "开心" || it.File != "大笑.png" || it.Index != 1 || it.Size != int64(len(png)) {
		t.Fatalf("item = %+v", it)
	}
	if len(it.ExplicitTags) != 2 || it.ExplicitTags[0] != "笑死" || it.ExplicitTags[1] != "开心" {
		t.Fatalf("explicit tags = %v", it.ExplicitTags)
	}
	if _, err := os.Stat(filepath.Join(root, "开心", "大笑.png")); err != nil {
		t.Fatalf("stored file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "开心", "大笑.tags")); err != nil {
		t.Fatalf("sidecar tags: %v", err)
	}
	// The new sticker is immediately resolvable by its sidecar tag.
	if got, err := lib.Resolve(0, "笑死"); err != nil || got.File != "大笑.png" {
		t.Fatalf("Resolve new tag = %+v, %v", got, err)
	}

	// Same name in the same category gets a numeric suffix instead of overwriting.
	dup, err := lib.Add("开心", "大笑.png", png, nil)
	if err != nil {
		t.Fatalf("Add duplicate: %v", err)
	}
	if dup.File != "大笑-2.png" {
		t.Fatalf("duplicate file = %q", dup.File)
	}
	if body, _ := os.ReadFile(filepath.Join(root, "开心", "大笑.png")); !bytes.Equal(body, png) {
		t.Fatal("original file was overwritten")
	}

	// Replace explicit tags; empty list removes the sidecar.
	updated, err := lib.SetTags("开心", "大笑.png", []string{"#爆笑", "无语", "爆笑"})
	if err != nil {
		t.Fatalf("SetTags: %v", err)
	}
	if len(updated.ExplicitTags) != 2 || updated.ExplicitTags[0] != "爆笑" || updated.ExplicitTags[1] != "无语" {
		t.Fatalf("updated explicit tags = %v", updated.ExplicitTags)
	}
	if _, err := lib.Resolve(0, "爆笑"); err != nil {
		t.Fatalf("Resolve updated tag: %v", err)
	}
	if _, err := lib.Resolve(0, "笑死"); !errors.Is(err, sticker.ErrNotFound) {
		t.Fatalf("old tag should be gone, err = %v", err)
	}
	cleared, err := lib.SetTags("开心", "大笑.png", nil)
	if err != nil || len(cleared.ExplicitTags) != 0 {
		t.Fatalf("clear tags = %+v, %v", cleared, err)
	}
	if _, err := os.Stat(filepath.Join(root, "开心", "大笑.tags")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sidecar should be removed: %v", err)
	}

	// Read returns raw bytes and a MIME derived from the file extension.
	data, mime, err := lib.Read("开心", "大笑.png")
	if err != nil || mime != "image/png" || !bytes.Equal(data, png) {
		t.Fatalf("Read mime=%q err=%v", mime, err)
	}
	if _, _, err := lib.Read("开心", "../secret.png"); !errors.Is(err, sticker.ErrNotFound) {
		t.Fatalf("Read traversal err = %v", err)
	}

	if err := lib.Delete("开心", "大笑.png"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "开心", "大笑.png")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted file still exists: %v", err)
	}
	if err := lib.Delete("开心", "大笑.png"); !errors.Is(err, sticker.ErrNotFound) {
		t.Fatalf("Delete missing err = %v", err)
	}
	if items := lib.List(); len(items) != 1 || items[0].File != "大笑-2.png" {
		t.Fatalf("remaining items = %+v", items)
	}
}

func manyTags(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "tag" + string(rune('a'+i))
	}
	return out
}

func TestLibraryAddValidation(t *testing.T) {
	root := t.TempDir()
	lib := sticker.New(root)
	png := []byte("\x89PNG\r\n\x1a\nx")

	cases := []struct {
		name     string
		category string
		filename string
		data     []byte
		tags     []string
		want     error
	}{
		{"empty category", "  ", "a.png", png, nil, sticker.ErrInvalidInput},
		{"category traversal", "../evil", "a.png", png, nil, sticker.ErrInvalidInput},
		{"category slash", "a/b", "a.png", png, nil, sticker.ErrInvalidInput},
		{"hidden category", ".hide", "a.png", png, nil, sticker.ErrInvalidInput},
		{"bad extension", "cat", "a.exe", png, nil, sticker.ErrUnsupported},
		{"empty data", "cat", "a.png", nil, nil, sticker.ErrInvalidInput},
		{"wrong magic", "cat", "a.png", []byte("not an image"), nil, sticker.ErrUnsupported},
		{"ext mismatch", "cat", "a.gif", png, nil, sticker.ErrUnsupported},
		{"empty filename", "cat", "  ", png, nil, sticker.ErrInvalidInput},
		{"hidden file", "cat", ".a.png", png, nil, sticker.ErrInvalidInput},
		{"too large", "cat", "a.png", bytes.Repeat([]byte{1}, sticker.MaxBytes+1), nil, sticker.ErrTooLarge},
		{"too many tags", "cat", "a.png", png, manyTags(31), sticker.ErrInvalidInput},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := lib.Add(tc.category, tc.filename, tc.data, tc.tags); !errors.Is(err, tc.want) {
				t.Fatalf("Add err = %v, want %v", err, tc.want)
			}
		})
	}
	for _, entry := range []struct{ cat, file string }{{"../cat", "x.png"}, {"cat", "../x.png"}} {
		if _, err := lib.SetTags(entry.cat, entry.file, []string{"a"}); !errors.Is(err, sticker.ErrNotFound) {
			t.Errorf("SetTags(%q,%q) err = %v", entry.cat, entry.file, err)
		}
		if err := lib.Delete(entry.cat, entry.file); !errors.Is(err, sticker.ErrNotFound) {
			t.Errorf("Delete(%q,%q) err = %v", entry.cat, entry.file, err)
		}
	}
	if items := lib.List(); len(items) != 0 {
		t.Fatalf("invalid uploads left files behind: %+v", items)
	}

	// JPEG variants with JPEG magic bytes are accepted.
	jpg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00}
	if _, err := lib.Add("cat", "photo.jpeg", jpg, nil); err != nil {
		t.Fatalf("Add jpeg: %v", err)
	}
	// Long tags are rejected with a readable message.
	if _, err := sticker.NormalizeTags([]string{strings.Repeat("长", 41)}); !errors.Is(err, sticker.ErrInvalidInput) {
		t.Fatalf("long tag err = %v", err)
	}
}
