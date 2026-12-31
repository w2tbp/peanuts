package tts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultMaxChars = 500
	defaultMaxBytes = 10 << 20
)

type ServiceOptions struct {
	Root      string
	Providers map[string]Provider
	// ProvidersFn, when set, supplies live providers from the current config.
	ProvidersFn func() map[string]Provider
	Settings    func() Settings
	Timeout   time.Duration
	MaxBytes  int64
	Now       func() time.Time
	Logger    *slog.Logger
}

// Service reads the current tts settings on every call, caches synthesized
// audio files by content hash and returns the stored file for delivery.
type Service struct {
	root        string
	providers   map[string]Provider
	providersFn func() map[string]Provider
	settings    func() Settings
	timeout   time.Duration
	maxBytes  int64
	now       func() time.Time
	log       *slog.Logger
}

func NewService(opts ServiceOptions) *Service {
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		root = filepath.Join("data", "media", "tts")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		root:        root,
		providers:   opts.Providers,
		providersFn: opts.ProvidersFn,
		settings:    opts.Settings,
		timeout:   timeout,
		maxBytes:  maxBytes,
		now:       now,
		log:       logger,
	}
}

func (s *Service) Synthesize(ctx context.Context, text string) (File, error) {
	if s == nil || s.settings == nil {
		return File{}, ErrDisabled
	}
	st := s.settings()
	if !st.Enabled {
		return File{}, ErrDisabled
	}
	clean := strings.TrimSpace(text)
	if clean == "" {
		return File{}, ErrEmptyText
	}
	maxChars := st.MaxChars
	if maxChars <= 0 {
		maxChars = defaultMaxChars
	}
	if utf8.RuneCountInString(clean) > maxChars {
		return File{}, ErrTextTooLong
	}
	format := strings.ToLower(strings.TrimSpace(st.Format))
	if format == "" {
		format = "mp3"
	}
	mime, ext, ok := FormatInfo(format)
	if !ok {
		return File{}, ErrUnsupportedFormat
	}
	providerName := strings.TrimSpace(st.Provider)
	if providerName == "" {
		return File{}, ErrNoProvider
	}
	providers := s.providers
	if s.providersFn != nil {
		providers = s.providersFn()
	}
	provider, ok := providers[providerName]
	if !ok || provider == nil {
		return File{}, ErrUnavailable
	}
	model := strings.TrimSpace(st.Model)
	if model == "" {
		return File{}, fmt.Errorf("%w: model is not configured", ErrUnavailable)
	}
	voice := strings.TrimSpace(st.Voice)
	if voice == "" {
		return File{}, fmt.Errorf("%w: voice is not configured", ErrUnavailable)
	}
	speed := st.Speed
	if speed <= 0 {
		speed = 1.0
	}

	sum := sha256.Sum256([]byte(strings.Join([]string{
		providerName, model, voice, format, strconv.FormatFloat(speed, 'f', -1, 64), clean,
	}, "\x00")))
	hash := hex.EncodeToString(sum[:8])
	dir := filepath.Join(s.root, s.now().Format("20060102"))
	finalPath := filepath.Join(dir, "tts-"+hash+ext)
	if info, err := os.Stat(finalPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return File{
			Path:     finalPath,
			Filename: filepath.Base(finalPath),
			MIME:     mime,
			Format:   format,
			Size:     info.Size(),
			Cached:   true,
		}, nil
	}

	callCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	audio, err := provider.Synthesize(callCtx, Request{
		Model:  model,
		Text:   clean,
		Voice:  voice,
		Format: format,
		Speed:  speed,
	})
	if err != nil {
		if ctx.Err() != nil {
			return File{}, ctx.Err()
		}
		if errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			s.log.Warn("tts call timed out", "provider", providerName, "model", model)
			return File{}, fmt.Errorf("%w: %v", ErrTimeout, err)
		}
		if errors.Is(err, ErrEmptyAudio) || errors.Is(err, ErrAudioTooLarge) || errors.Is(err, ErrCallFailed) ||
			errors.Is(err, ErrUnsupportedFormat) || errors.Is(err, ErrDisabled) {
			return File{}, err
		}
		s.log.Warn("tts call failed", "provider", providerName, "model", model, "err", err)
		return File{}, fmt.Errorf("%w: %v", ErrCallFailed, err)
	}
	if len(audio.Data) == 0 {
		return File{}, ErrEmptyAudio
	}
	if s.maxBytes > 0 && int64(len(audio.Data)) > s.maxBytes {
		return File{}, ErrAudioTooLarge
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return File{}, fmt.Errorf("%w: %v", ErrWrite, err)
	}
	tmp, err := os.CreateTemp(dir, ".tts-*.tmp")
	if err != nil {
		return File{}, fmt.Errorf("%w: %v", ErrWrite, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(audio.Data); err != nil {
		_ = tmp.Close()
		return File{}, fmt.Errorf("%w: %v", ErrWrite, err)
	}
	_ = tmp.Chmod(0o644)
	if err := tmp.Close(); err != nil {
		return File{}, fmt.Errorf("%w: %v", ErrWrite, err)
	}
	if err := os.Rename(tmpName, finalPath); err != nil {
		if info, statErr := os.Stat(finalPath); statErr == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return File{
				Path:     finalPath,
				Filename: filepath.Base(finalPath),
				MIME:     mime,
				Format:   format,
				Size:     info.Size(),
				Cached:   true,
			}, nil
		}
		return File{}, fmt.Errorf("%w: %v", ErrWrite, err)
	}
	cleanup = false
	return File{
		Path:     finalPath,
		Filename: filepath.Base(finalPath),
		MIME:     mime,
		Format:   format,
		Size:     int64(len(audio.Data)),
	}, nil
}
