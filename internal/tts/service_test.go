package tts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeProvider struct {
	mu    sync.Mutex
	calls []Request
	data  []byte
	mime  string
	err   error
}

func (f *fakeProvider) Synthesize(ctx context.Context, req Request) (Audio, error) {
	if err := ctx.Err(); err != nil {
		return Audio{}, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, req)
	err := f.err
	raw := f.data
	mime := f.mime
	f.mu.Unlock()
	if err != nil {
		return Audio{}, err
	}
	if raw == nil {
		return Audio{Data: []byte("ID3fake-audio"), MIME: mime}, nil
	}
	data := make([]byte, len(raw))
	copy(data, raw)
	return Audio{Data: data, MIME: mime}, nil
}

func (f *fakeProvider) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeProvider) lastCall() Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return Request{}
	}
	return f.calls[len(f.calls)-1]
}

func newTestService(root string, st *Settings, provider *fakeProvider) *Service {
	providers := map[string]Provider{}
	if provider != nil {
		providers["fake"] = provider
	}
	return NewService(ServiceOptions{
		Root:      root,
		Providers: providers,
		Settings:  func() Settings { return *st },
		Now:       func() time.Time { return time.Date(2026, 12, 31, 10, 30, 0, 0, time.UTC) },
	})
}

func TestServiceSynthesizeAndCache(t *testing.T) {
	root := t.TempDir()
	prov := &fakeProvider{data: []byte("ID3audio-bytes")}
	st := Settings{Enabled: true, Provider: "fake", Model: "tts-1", Voice: "alloy", Format: "mp3", Speed: 1.25, MaxChars: 100}
	svc := newTestService(root, &st, prov)

	file, err := svc.Synthesize(context.Background(), "  你好，世界  ")
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	req := prov.lastCall()
	if req.Model != "tts-1" || req.Text != "你好，世界" || req.Voice != "alloy" || req.Format != "mp3" || req.Speed != 1.25 {
		t.Fatalf("provider request = %+v", req)
	}
	if file.Cached || file.Format != "mp3" || file.MIME != "audio/mpeg" || file.Size != int64(len("ID3audio-bytes")) {
		t.Fatalf("file = %+v", file)
	}
	if filepath.Dir(file.Path) != filepath.Join(root, "20261231") {
		t.Fatalf("file dir = %q", filepath.Dir(file.Path))
	}
	base := filepath.Base(file.Path)
	if !strings.HasPrefix(base, "tts-") || !strings.HasSuffix(base, ".mp3") || file.Filename != base {
		t.Fatalf("filename = %q / %q", base, file.Filename)
	}
	stored, err := os.ReadFile(file.Path)
	if err != nil || string(stored) != "ID3audio-bytes" {
		t.Fatalf("stored audio = %q, %v", stored, err)
	}

	// Same input and settings hit the cache without calling the provider.
	cached, err := svc.Synthesize(context.Background(), "你好，世界")
	if err != nil {
		t.Fatalf("Synthesize cached: %v", err)
	}
	if !cached.Cached || cached.Path != file.Path || cached.Size != file.Size || prov.callCount() != 1 {
		t.Fatalf("cached = %+v calls=%d", cached, prov.callCount())
	}

	// Different text misses the cache and produces a distinct file.
	other, err := svc.Synthesize(context.Background(), "另一段文字")
	if err != nil {
		t.Fatalf("Synthesize other: %v", err)
	}
	if other.Cached || other.Path == file.Path || prov.callCount() != 2 {
		t.Fatalf("other = %+v calls=%d", other, prov.callCount())
	}

	// Changing the format changes the extension, MIME and cache key.
	st.Format = "wav"
	st.Voice = "nova"
	st.Speed = 0
	prov.mu.Lock()
	prov.data = []byte("RIFFwav")
	prov.mu.Unlock()
	wav, err := svc.Synthesize(context.Background(), "你好，世界")
	if err != nil {
		t.Fatalf("Synthesize wav: %v", err)
	}
	if wav.Format != "wav" || wav.MIME != "audio/wav" || !strings.HasSuffix(wav.Path, ".wav") || wav.Cached {
		t.Fatalf("wav = %+v", wav)
	}
	if req := prov.lastCall(); req.Speed != 1.0 || req.Voice != "nova" || req.Format != "wav" {
		t.Fatalf("wav request = %+v", req)
	}
}

func TestServiceValidationAndErrors(t *testing.T) {
	root := t.TempDir()
	prov := &fakeProvider{}
	st := Settings{Enabled: false, Provider: "fake", Model: "tts-1", Voice: "alloy", Format: "mp3", Speed: 1, MaxChars: 3}
	svc := newTestService(root, &st, prov)

	if _, err := svc.Synthesize(context.Background(), "x"); !errors.Is(err, ErrDisabled) || prov.callCount() != 0 {
		t.Fatalf("disabled err = %v calls=%d", err, prov.callCount())
	}

	st.Enabled = true
	if _, err := svc.Synthesize(context.Background(), "  "); !errors.Is(err, ErrEmptyText) {
		t.Fatalf("empty err = %v", err)
	}
	if _, err := svc.Synthesize(context.Background(), "你好世界"); !errors.Is(err, ErrTextTooLong) {
		t.Fatalf("too long err = %v", err)
	}
	// Three runes including a multi-byte emoji fit the limit.
	if _, err := svc.Synthesize(context.Background(), "你好👋"); err != nil {
		t.Fatalf("rune-length text err = %v", err)
	}

	st.Format = "ogg"
	if _, err := svc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("format err = %v", err)
	}
	st.Format = "mp3"
	st.Provider = ""
	if _, err := svc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("no provider err = %v", err)
	}
	st.Provider = "missing"
	if _, err := svc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing provider err = %v", err)
	}
	st.Provider = "fake"
	st.Model = ""
	if _, err := svc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing model err = %v", err)
	}
	st.Model = "tts-1"
	st.Voice = ""
	if _, err := svc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing voice err = %v", err)
	}
	st.Voice = "alloy"

	// Provider failures are classified.
	prov.err = errors.New("boom")
	if _, err := svc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrCallFailed) {
		t.Fatalf("provider failure err = %v", err)
	}
	prov.err = fmt.Errorf("%w: bad", ErrEmptyAudio)
	if _, err := svc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrEmptyAudio) {
		t.Fatalf("provider empty err = %v", err)
	}
	prov.err = context.DeadlineExceeded
	if _, err := svc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrTimeout) {
		t.Fatalf("provider timeout err = %v", err)
	}
	prov.err = nil
	prov.data = []byte{}
	if _, err := svc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrEmptyAudio) {
		t.Fatalf("empty audio err = %v", err)
	}
	prov.data = []byte("12345")
	small := NewService(ServiceOptions{
		Root:      root,
		Providers: map[string]Provider{"fake": prov},
		Settings:  func() Settings { return st },
		MaxBytes:  4,
	})
	if _, err := small.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrAudioTooLarge) {
		t.Fatalf("large audio err = %v", err)
	}

	// Parent context cancellation propagates as context.Canceled.
	prob := &fakeProvider{}
	ctxSvc := newTestService(root, &st, prob)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ctxSvc.Synthesize(ctx, "ok"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}

	// Non-directory root surfaces ErrWrite.
	fileRoot := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(fileRoot, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file root: %v", err)
	}
	prob2 := &fakeProvider{}
	writeSvc := newTestService(fileRoot, &st, prob2)
	if _, err := writeSvc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrWrite) {
		t.Fatalf("write err = %v", err)
	}

	// Nil service / settings func are disabled.
	var nilSvc *Service
	if _, err := nilSvc.Synthesize(context.Background(), "ok"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("nil service err = %v", err)
	}
	if _, err := NewService(ServiceOptions{}).Synthesize(context.Background(), "ok"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("no settings err = %v", err)
	}
}

func TestServiceTimeout(t *testing.T) {
	root := t.TempDir()
	prov := &blockingProvider{}
	st := Settings{Enabled: true, Provider: "fake", Model: "tts-1", Voice: "alloy", Format: "mp3", Speed: 1, MaxChars: 10}
	svc := NewService(ServiceOptions{
		Root:      root,
		Providers: map[string]Provider{"fake": prov},
		Settings:  func() Settings { return st },
		Timeout:   30 * time.Millisecond,
	})
	_, err := svc.Synthesize(context.Background(), "ok")
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("timeout err = %v", err)
	}
}

type blockingProvider struct{}

func (blockingProvider) Synthesize(ctx context.Context, req Request) (Audio, error) {
	<-ctx.Done()
	return Audio{}, ctx.Err()
}

func TestFormatInfo(t *testing.T) {
	cases := []struct {
		format, mime, ext string
		ok                bool
	}{
		{"mp3", "audio/mpeg", ".mp3", true},
		{"opus", "audio/ogg", ".opus", true},
		{"aac", "audio/aac", ".aac", true},
		{"flac", "audio/flac", ".flac", true},
		{"wav", "audio/wav", ".wav", true},
		{"MP3", "audio/mpeg", ".mp3", true},
		{"ogg", "", "", false},
		{"", "", "", false},
	}
	for _, tc := range cases {
		mime, ext, ok := FormatInfo(tc.format)
		if mime != tc.mime || ext != tc.ext || ok != tc.ok {
			t.Errorf("FormatInfo(%q) = %q %q %v, want %q %q %v", tc.format, mime, ext, ok, tc.mime, tc.ext, tc.ok)
		}
		if ValidFormat(tc.format) != tc.ok {
			t.Errorf("ValidFormat(%q) = %v", tc.format, !tc.ok)
		}
	}
}
