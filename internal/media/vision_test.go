package media_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"peanuts/internal/media"
)

type fakeImageCaller struct {
	model  string
	prompt string
	image  []byte
	mime   string
	calls  int
	out    string
	err    error
	block  bool
}

func (f *fakeImageCaller) CompleteImage(ctx context.Context, model, prompt string, image []byte, mimeType string) (string, error) {
	f.calls++
	f.model = model
	f.prompt = prompt
	f.image = append([]byte(nil), image...)
	f.mime = mimeType
	if f.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return f.out, f.err
}

var (
	pngHead  = []byte("\x89PNG\r\n\x1a\n")
	jpgHead  = []byte{0xff, 0xd8, 0xff, 0xe0}
	gifHead  = []byte("GIF89a")
	webpHead = []byte("RIFF\x00\x00\x00\x00WEBP")
)

func writeBytes(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func TestVisionDescribeFormatsPromptAndErrors(t *testing.T) {
	ctx := context.Background()
	pngPath := writeBytes(t, "pic.png", append(append([]byte(nil), pngHead...), "payload"...))
	caller := &fakeImageCaller{out: "  一只猫在窗台  "}
	v := media.NewVision(media.VisionOptions{Caller: caller, Model: "vision-model"})

	got, err := v.Describe(ctx, pngPath, "")
	if err != nil {
		t.Fatalf("Describe default: %v", err)
	}
	if got != "一只猫在窗台" {
		t.Fatalf("text = %q", got)
	}
	if caller.calls != 1 || caller.model != "vision-model" || caller.mime != "image/png" {
		t.Fatalf("caller = %+v", caller)
	}
	if caller.prompt != media.DefaultVisionPrompt {
		t.Fatalf("default prompt = %q", caller.prompt)
	}
	if !bytes.HasPrefix(caller.image, pngHead) {
		t.Fatalf("image bytes not passed through")
	}

	caller.out = "文字内容"
	got, err = v.Describe(ctx, pngPath, "  转写图中文字  ")
	if err != nil || got != "文字内容" {
		t.Fatalf("Describe custom = %q, %v", got, err)
	}
	if caller.prompt != "转写图中文字" {
		t.Fatalf("custom prompt = %q", caller.prompt)
	}

	for _, tc := range []struct {
		name string
		head []byte
		mime string
	}{
		{"a.jpg", jpgHead, "image/jpeg"},
		{"a.gif", gifHead, "image/gif"},
		{"a.webp", webpHead, "image/webp"},
	} {
		p := writeBytes(t, tc.name, append(append([]byte(nil), tc.head...), "data"...))
		if _, err := v.Describe(ctx, p, "x"); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if caller.mime != tc.mime {
			t.Fatalf("%s mime = %q, want %q", tc.name, caller.mime, tc.mime)
		}
	}

	// Unsupported format never reaches the model.
	bad := writeBytes(t, "note.txt", []byte("plain text not an image"))
	before := caller.calls
	if _, err := v.Describe(ctx, bad, ""); !errors.Is(err, media.ErrImageUnsupported) {
		t.Fatalf("unsupported err = %v", err)
	}
	if caller.calls != before {
		t.Fatalf("caller called for unsupported format")
	}
	// BMP is not accepted even though the downloader recognizes its magic.
	bmp := writeBytes(t, "a.bmp", []byte("BM\x00\x00\x00\x00"))
	if _, err := v.Describe(ctx, bmp, ""); !errors.Is(err, media.ErrImageUnsupported) {
		t.Fatalf("bmp err = %v", err)
	}

	empty := writeBytes(t, "empty.png", nil)
	if _, err := v.Describe(ctx, empty, ""); !errors.Is(err, media.ErrImageEmpty) {
		t.Fatalf("empty err = %v", err)
	}
	if _, err := v.Describe(ctx, filepath.Join(t.TempDir(), "missing.png"), ""); !errors.Is(err, media.ErrImageNotFound) {
		t.Fatalf("missing err = %v", err)
	}
	if _, err := v.Describe(ctx, t.TempDir(), ""); !errors.Is(err, media.ErrImageNotFile) {
		t.Fatalf("dir err = %v", err)
	}

	small := media.NewVision(media.VisionOptions{Caller: caller, Model: "vision-model", MaxBytes: 4})
	if _, err := small.Describe(ctx, pngPath, ""); !errors.Is(err, media.ErrImageTooLarge) {
		t.Fatalf("too large err = %v", err)
	}

	if _, err := (&media.Vision{}).Describe(ctx, pngPath, ""); !errors.Is(err, media.ErrVisionUnavailable) {
		t.Fatalf("nil vision err = %v", err)
	}
	noModel := media.NewVision(media.VisionOptions{Caller: caller})
	if _, err := noModel.Describe(ctx, pngPath, ""); !errors.Is(err, media.ErrVisionUnavailable) {
		t.Fatalf("missing model err = %v", err)
	}

	caller.out = ""
	caller.err = nil
	if _, err := v.Describe(ctx, pngPath, ""); !errors.Is(err, media.ErrVisionEmpty) {
		t.Fatalf("empty output err = %v", err)
	}
	caller.err = errors.New("upstream 500 secret-detail")
	if _, err := v.Describe(ctx, pngPath, ""); !errors.Is(err, media.ErrVisionCall) {
		t.Fatalf("call error = %v", err)
	}
}

func TestVisionDescribeTimeoutAndCancel(t *testing.T) {
	ctx := context.Background()
	pngPath := writeBytes(t, "pic.png", append(append([]byte(nil), pngHead...), "payload"...))
	caller := &fakeImageCaller{block: true}
	v := media.NewVision(media.VisionOptions{Caller: caller, Model: "m", Timeout: 10 * time.Millisecond})
	if _, err := v.Describe(ctx, pngPath, ""); !errors.Is(err, media.ErrVisionTimeout) {
		t.Fatalf("timeout err = %v", err)
	}

	cctx, cancel := context.WithCancel(ctx)
	go func() {
		time.Sleep(5 * time.Millisecond)
		cancel()
	}()
	slow := media.NewVision(media.VisionOptions{Caller: &fakeImageCaller{block: true}, Model: "m", Timeout: time.Minute})
	if _, err := slow.Describe(cctx, pngPath, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}
}
