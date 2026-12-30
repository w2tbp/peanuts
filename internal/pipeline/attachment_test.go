package pipeline

import (
	"context"
	"errors"
	"sync"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/media"
)

type fakeAttachmentFetcher struct {
	mu    sync.Mutex
	reqs  []media.Request
	refs  map[string]media.Ref
	fails map[string]error
}

func (f *fakeAttachmentFetcher) Fetch(ctx context.Context, req media.Request) (media.Ref, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	if err := f.fails[req.URL]; err != nil {
		return media.Ref{}, err
	}
	return f.refs[req.URL], nil
}

func (f *fakeAttachmentFetcher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func TestAttachmentDownloadsTriggeredAttachments(t *testing.T) {
	ff := &fakeAttachmentFetcher{
		refs: map[string]media.Ref{
			"https://cdn/img": {Path: "/data/media/qq-main/20261230/a.png", Filename: "a.jpg", Size: 123, MIME: "image/png"},
			"https://cdn/doc": {Path: "/data/media/qq-main/20261230/b.pdf", Size: 456, MIME: "application/pdf"},
		},
		fails: map[string]error{
			"https://cdn/broken": errors.New("boom"),
		},
	}
	mw := NewAttachment(AttachmentOptions{Fetcher: ff, Log: testLogger()})
	ev := groupEvent("e1", "g1", "u1", "看图", true)
	ev.Kind = channel.KindMessage
	ev.Attachments = []channel.Attachment{
		{Kind: "image", URL: "https://cdn/img", Filename: "", MIME: "image/jpeg"},
		{Kind: "voice", URL: "https://cdn/voice", ASRText: "你好"},
		{Kind: "file", URL: "https://cdn/broken", Filename: "bad.bin", Size: 9},
		{Kind: "image", URL: "https://cdn/doc", Filename: "report.pdf", MIME: "application/pdf"},
		{Kind: "image"},
	}
	m := &Message{Ev: ev, SessionKey: "qq-main:group:g1"}
	called := false
	if err := mw.Handle(context.Background(), m, func(_ context.Context, got *Message) error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !called {
		t.Fatal("next was not called")
	}
	if ff.count() != 3 {
		t.Fatalf("fetch calls = %d, want 3 (image, broken file, doc image)", ff.count())
	}
	img := m.Ev.Attachments[0]
	if img.LocalPath != "/data/media/qq-main/20261230/a.png" || img.MIME != "image/png" || img.Size != 123 || img.Filename != "a.jpg" {
		t.Fatalf("image attachment = %+v", img)
	}
	voice := m.Ev.Attachments[1]
	if voice.LocalPath != "" || voice.ASRText != "你好" {
		t.Fatalf("voice attachment = %+v", voice)
	}
	broken := m.Ev.Attachments[2]
	if broken.LocalPath != "" || broken.Filename != "bad.bin" || broken.Size != 9 {
		t.Fatalf("failed attachment = %+v", broken)
	}
	doc := m.Ev.Attachments[3]
	if doc.LocalPath != "/data/media/qq-main/20261230/b.pdf" || doc.MIME != "application/pdf" || doc.Size != 456 {
		t.Fatalf("doc attachment = %+v", doc)
	}
	noURL := m.Ev.Attachments[4]
	if noURL.LocalPath != "" || noURL.Kind != "image" {
		t.Fatalf("no-url attachment = %+v", noURL)
	}
	// Requests carry channel metadata and normalized kind.
	if ff.reqs[0].ChannelID != "qq-main" || ff.reqs[0].Kind != "image" || ff.reqs[0].Filename != "" {
		t.Fatalf("request[0] = %+v", ff.reqs[0])
	}
}

func TestAttachmentDisabledAndNilPassthrough(t *testing.T) {
	ctx := context.Background()
	ff := &fakeAttachmentFetcher{refs: map[string]media.Ref{"https://cdn/img": {Path: "/tmp/a.png"}}}
	msg := func() *Message {
		ev := c2cEvent("e1", "u1", "hi")
		ev.Attachments = []channel.Attachment{{Kind: "image", URL: "https://cdn/img"}}
		return &Message{Ev: ev}
	}

	disabled := NewAttachment(AttachmentOptions{Fetcher: ff, Enabled: func() bool { return false }, Log: testLogger()})
	m := msg()
	called := false
	if err := disabled.Handle(ctx, m, func(_ context.Context, _ *Message) error { called = true; return nil }); err != nil || !called {
		t.Fatalf("disabled Handle called=%v err=%v", called, err)
	}
	if ff.count() != 0 || m.Ev.Attachments[0].LocalPath != "" {
		t.Fatalf("disabled stage fetched: calls=%d att=%+v", ff.count(), m.Ev.Attachments[0])
	}

	noFetcher := NewAttachment(AttachmentOptions{Log: testLogger()})
	m = msg()
	called = false
	if err := noFetcher.Handle(ctx, m, func(_ context.Context, _ *Message) error { called = true; return nil }); err != nil || !called {
		t.Fatalf("nil fetcher Handle called=%v err=%v", called, err)
	}
	if m.Ev.Attachments[0].LocalPath != "" {
		t.Fatalf("nil fetcher touched attachment: %+v", m.Ev.Attachments[0])
	}

	empty := &Message{Ev: c2cEvent("e2", "u1", "text")}
	called = false
	if err := disabled.Handle(ctx, empty, func(_ context.Context, _ *Message) error { called = true; return nil }); err != nil || !called {
		t.Fatalf("no attachments Handle called=%v err=%v", called, err)
	}
}

func TestAttachmentChainOrderBeforeQuietWindow(t *testing.T) {
	ff := &fakeAttachmentFetcher{refs: map[string]media.Ref{
		"https://cdn/a": {Path: "/tmp/a.png", MIME: "image/png", Size: 10},
	}}
	att := NewAttachment(AttachmentOptions{Fetcher: ff, Log: testLogger()})
	chain := NewChain(att, NewTrigger())
	ev := groupEvent("e1", "g1", "u1", "看图", true)
	ev.Attachments = []channel.Attachment{{Kind: "image", URL: "https://cdn/a"}}
	tr, err := chain.Run(context.Background(), &Message{Ev: ev, SessionKey: "qq-main:group:g1", TriggerText: "看图"})
	if err != nil || tr == nil {
		t.Fatalf("Run tr=%v err=%v", tr, err)
	}
	if got := tr.Message.Ev.Attachments[0].LocalPath; got != "/tmp/a.png" {
		t.Fatalf("trigger attachment LocalPath = %q", got)
	}
}
