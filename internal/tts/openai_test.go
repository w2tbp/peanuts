package tts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOpenAISynthesizeRequestAndResponse(t *testing.T) {
	var gotPath, gotAuth, gotCT string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg; charset=binary")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ID3fake-audio"))
	}))
	defer srv.Close()

	p := NewOpenAI(OpenAIOptions{Name: "fake", BaseURL: srv.URL + "/v1/", APIKey: "sk-tts"})
	audio, err := p.Synthesize(context.Background(), Request{
		Model: "tts-1", Text: "你好，世界", Voice: "alloy", Format: "mp3", Speed: 1.25,
	})
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if string(audio.Data) != "ID3fake-audio" || audio.MIME != "audio/mpeg" {
		t.Fatalf("audio = %q %q", audio.Data, audio.MIME)
	}
	if gotPath != "/v1/audio/speech" || gotAuth != "Bearer sk-tts" || gotCT != "application/json" {
		t.Fatalf("request path=%q auth=%q ct=%q", gotPath, gotAuth, gotCT)
	}
	if gotBody["model"] != "tts-1" || gotBody["input"] != "你好，世界" || gotBody["voice"] != "alloy" ||
		gotBody["response_format"] != "mp3" || gotBody["speed"] != 1.25 {
		t.Fatalf("request body = %#v", gotBody)
	}

	// Non-audio content type falls back to the format MIME, and empty format
	// defaults to mp3 without speed when speed is zero.
	gotBody = nil
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("RIFFwav"))
	}))
	defer srv2.Close()
	p2 := NewOpenAI(OpenAIOptions{BaseURL: srv2.URL, APIKey: ""})
	audio, err = p2.Synthesize(context.Background(), Request{Model: "m", Text: " hi ", Voice: "v", Format: ""})
	if err != nil {
		t.Fatalf("Synthesize defaults: %v", err)
	}
	if audio.MIME != "audio/mpeg" || gotBody["response_format"] != "mp3" {
		t.Fatalf("defaults: mime=%q body=%#v", audio.MIME, gotBody)
	}
	if _, ok := gotBody["speed"]; ok {
		t.Fatalf("zero speed should be omitted: %#v", gotBody)
	}

	// Audio content type is preserved.
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write([]byte("RIFF"))
	}))
	defer srv3.Close()
	p3 := NewOpenAI(OpenAIOptions{BaseURL: srv3.URL})
	audio, err = p3.Synthesize(context.Background(), Request{Model: "m", Text: "x", Voice: "v", Format: "wav"})
	if err != nil || audio.MIME != "audio/wav" {
		t.Fatalf("wav mime = %q, %v", audio.MIME, err)
	}
}

func TestOpenAIErrorMapping(t *testing.T) {
	t.Run("http error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		}))
		defer srv.Close()
		p := NewOpenAI(OpenAIOptions{BaseURL: srv.URL})
		_, err := p.Synthesize(context.Background(), Request{Model: "m", Text: "x", Voice: "v", Format: "mp3"})
		if !errors.Is(err, ErrCallFailed) {
			t.Fatalf("err = %v", err)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests || apiErr.Message != `{"error":{"message":"rate limited"}}` {
			t.Fatalf("apiErr = %+v", apiErr)
		}
	})

	t.Run("empty body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		p := NewOpenAI(OpenAIOptions{BaseURL: srv.URL})
		_, err := p.Synthesize(context.Background(), Request{Model: "m", Text: "x", Voice: "v", Format: "mp3"})
		if !errors.Is(err, ErrEmptyAudio) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("too large", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("12345"))
		}))
		defer srv.Close()
		p := NewOpenAI(OpenAIOptions{BaseURL: srv.URL, MaxBytes: 4})
		_, err := p.Synthesize(context.Background(), Request{Model: "m", Text: "x", Voice: "v", Format: "mp3"})
		if !errors.Is(err, ErrAudioTooLarge) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(300 * time.Millisecond):
			case <-r.Context().Done():
			}
		}))
		defer srv.Close()
		p := NewOpenAI(OpenAIOptions{BaseURL: srv.URL, Timeout: 40 * time.Millisecond})
		_, err := p.Synthesize(context.Background(), Request{Model: "m", Text: "x", Voice: "v", Format: "mp3"})
		if !errors.Is(err, ErrTimeout) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-started:
			default:
				close(started)
			}
			<-release
		}))
		defer srv.Close()
		defer close(release)
		p := NewOpenAI(OpenAIOptions{BaseURL: srv.URL})
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-started
			cancel()
		}()
		_, err := p.Synthesize(ctx, Request{Model: "m", Text: "x", Voice: "v", Format: "mp3"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("validation", func(t *testing.T) {
		p := NewOpenAI(OpenAIOptions{})
		if _, err := p.Synthesize(context.Background(), Request{Text: "x", Format: "mp3"}); !errors.Is(err, ErrCallFailed) {
			t.Fatalf("missing base url err = %v", err)
		}
		p = NewOpenAI(OpenAIOptions{BaseURL: "http://127.0.0.1:1"})
		if _, err := p.Synthesize(context.Background(), Request{Text: "  ", Format: "mp3"}); !errors.Is(err, ErrEmptyText) {
			t.Fatalf("empty text err = %v", err)
		}
		if _, err := p.Synthesize(context.Background(), Request{Text: "x", Format: "ogg"}); !errors.Is(err, ErrUnsupportedFormat) {
			t.Fatalf("unsupported format err = %v", err)
		}
	})
}

var _ Provider = (*OpenAI)(nil)

func TestOpenAIReadBodyError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: audio/mpeg\r\nContent-Length: 100\r\n\r\nshort")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	defer srv.Close()
	p := NewOpenAI(OpenAIOptions{BaseURL: srv.URL})
	_, err := p.Synthesize(context.Background(), Request{Model: "m", Text: "x", Voice: "v", Format: "mp3"})
	if !errors.Is(err, ErrCallFailed) {
		t.Fatalf("read error = %v", err)
	}
}
