package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrVisionUnavailable = errors.New("media: vision model is not configured")
	ErrImageNotFound     = errors.New("media: image not found")
	ErrImageNotFile      = errors.New("media: image path is not a regular file")
	ErrImageEmpty        = errors.New("media: image is empty")
	ErrImageTooLarge     = errors.New("media: image exceeds size limit")
	ErrImageUnsupported  = errors.New("media: unsupported image format")
	ErrImageRead         = errors.New("media: read image failed")
	ErrVisionCall        = errors.New("media: vision model call failed")
	ErrVisionTimeout     = errors.New("media: vision model timed out")
	ErrVisionEmpty       = errors.New("media: vision model returned no text")
)

const (
	DefaultVisionPrompt = "请详细描述这张图片的内容，包括画面主体、场景、图中文字（如有请完整转写）和重要细节。"
	defaultVisionMax    = 10 << 20
	defaultVisionWait   = 120 * time.Second
)

// ImageCaller performs a single multimodal completion (text prompt + image).
// *agent.OpenAI implements it via CompleteImage.
type ImageCaller interface {
	CompleteImage(ctx context.Context, model, prompt string, image []byte, mimeType string) (string, error)
}

type VisionOptions struct {
	Caller        ImageCaller
	Model         string
	DefaultPrompt string
	MaxBytes      int64
	Timeout       time.Duration
	Logger        *slog.Logger
}

// Vision describes one local image with a vision-capable model.
type Vision struct {
	caller   ImageCaller
	model    string
	prompt   string
	maxBytes int64
	timeout  time.Duration
	log      *slog.Logger
}

func NewVision(opts VisionOptions) *Vision {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultVisionMax
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultVisionWait
	}
	prompt := strings.TrimSpace(opts.DefaultPrompt)
	if prompt == "" {
		prompt = DefaultVisionPrompt
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Vision{
		caller:   opts.Caller,
		model:    strings.TrimSpace(opts.Model),
		prompt:   prompt,
		maxBytes: maxBytes,
		timeout:  timeout,
		log:      logger,
	}
}

// Describe loads the image at path, validates its format from magic bytes and
// asks the vision model for a description. An empty prompt uses the default.
func (v *Vision) Describe(ctx context.Context, path, prompt string) (string, error) {
	if v == nil || v.caller == nil || v.model == "" {
		return "", ErrVisionUnavailable
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return "", ErrImageNotFound
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", ErrImageNotFound, filepath.Base(path))
		}
		return "", fmt.Errorf("%w: %v", ErrImageRead, err)
	}
	if !info.Mode().IsRegular() {
		return "", ErrImageNotFile
	}
	if info.Size() <= 0 {
		return "", ErrImageEmpty
	}
	if info.Size() > v.maxBytes {
		return "", ErrImageTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", ErrImageNotFound, filepath.Base(path))
		}
		return "", fmt.Errorf("%w: %v", ErrImageRead, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, v.maxBytes+1))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrImageRead, err)
	}
	if len(data) == 0 {
		return "", ErrImageEmpty
	}
	if int64(len(data)) > v.maxBytes {
		return "", ErrImageTooLarge
	}
	mimeType := visionImageMIME(data)
	if mimeType == "" {
		return "", ErrImageUnsupported
	}
	text := strings.TrimSpace(prompt)
	if text == "" {
		text = v.prompt
	}
	callCtx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()
	out, err := v.caller.CompleteImage(callCtx, v.model, text, data, mimeType)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			v.log.Warn("vision call timed out", "model", v.model, "file", filepath.Base(path))
			return "", fmt.Errorf("%w: %v", ErrVisionTimeout, err)
		}
		v.log.Warn("vision call failed", "model", v.model, "file", filepath.Base(path), "err", err)
		return "", fmt.Errorf("%w: %v", ErrVisionCall, err)
	}
	out = strings.TrimSpace(out)
	if out == "" {
		v.log.Warn("vision returned empty text", "model", v.model, "file", filepath.Base(path))
		return "", ErrVisionEmpty
	}
	return out, nil
}

func visionImageMIME(head []byte) string {
	switch ext := imageExtension(head); ext {
	case ".png", ".jpg", ".gif", ".webp":
		return imageMIME(ext)
	default:
		return ""
	}
}
