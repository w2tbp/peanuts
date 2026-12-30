package kernel

import (
	"context"
	"log/slog"

	"testing"
	"time"
)

func TestBusPublishSubscribe(t *testing.T) {
	b := NewBus()
	defer b.Close()
	got := make(chan Event, 4)
	cancel := b.Subscribe(TopicMessageInbound, func(ctx context.Context, ev Event) {
		got <- ev
	})
	defer cancel()

	if err := b.Publish(context.Background(), Event{Topic: TopicMessageInbound, ChannelID: "c", SessionID: "s"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case ev := <-got:
		if ev.ChannelID != "c" || ev.Time.IsZero() {
			t.Errorf("unexpected event %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber did not receive event")
	}

	// Cancelled subscriber receives nothing further.
	cancel()
	if err := b.Publish(context.Background(), Event{Topic: TopicMessageInbound}); err != nil {
		t.Fatalf("Publish after cancel: %v", err)
	}
	select {
	case ev := <-got:
		t.Errorf("unexpected event after cancel: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestBusDropTopicNeverBlocks(t *testing.T) {
	b := NewBus()
	defer b.Close()
	// Subscriber that never drains quickly: buffer 64 + 1000 publishes must not block.
	block := make(chan struct{})
	cancel := b.Subscribe(TopicLog, func(ctx context.Context, ev Event) { <-block })
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			_ = b.Publish(context.Background(), Event{Topic: TopicLog})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publishing to drop topic blocked")
	}
	close(block)
}

func TestBusBackpressureRespectsContext(t *testing.T) {
	b := NewBus()
	defer b.Close()
	block := make(chan struct{})
	cancel := b.Subscribe(TopicMessageInbound, func(ctx context.Context, ev Event) { <-block })
	defer cancel()
	// Fill subscriber buffer and worker.
	for i := 0; i < 65; i++ {
		ctx, c := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_ = b.Publish(ctx, Event{Topic: TopicMessageInbound})
		c()
	}
	ctx, c := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer c()
	if err := b.Publish(ctx, Event{Topic: TopicMessageInbound}); err == nil {
		t.Errorf("expected ctx error when subscriber is saturated")
	}
	close(block)
}

func TestLogRingAndHandler(t *testing.T) {
	ring := NewLogRing(3)
	ring.Add(LogEntry{Level: "info", Message: "1"})
	ring.Add(LogEntry{Level: "warn", Message: "2"})
	ring.Add(LogEntry{Level: "error", Message: "3"})
	ring.Add(LogEntry{Level: "info", Message: "4"}) // evicts "1"

	snap := ring.Snapshot("", 0)
	if len(snap) != 3 || snap[0].Message != "2" || snap[2].Message != "4" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if got := ring.Snapshot("warn", 0); len(got) != 2 || got[0].Message != "2" {
		t.Errorf("warn+ snapshot = %+v", got)
	}
	if got := ring.Snapshot("", 1); len(got) != 1 || got[0].Message != "4" {
		t.Errorf("limit snapshot = %+v", got)
	}

	ch, cancel := ring.Subscribe(2)
	defer cancel()
	ring.Add(LogEntry{Level: "warn", Message: "live"})
	select {
	case e := <-ch:
		if e.Message != "live" {
			t.Errorf("live = %+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber got no entry")
	}

	// slog integration with attrs and groups
	var lv slog.LevelVar
	lv.Set(slog.LevelDebug)
	logger := slog.New(NewRingHandler(ring, &lv)).With("mod", "test").WithGroup("g")
	logger.Debug("hello", "n", 1)
	found := false
	for _, e := range ring.Snapshot("", 0) {
		if e.Message == "hello" {
			found = true
			if e.Level != "debug" {
				t.Errorf("level = %q", e.Level)
			}
			if e.Attrs["mod"] != "test" || e.Attrs["g.n"] == nil {
				t.Errorf("attrs = %+v", e.Attrs)
			}
			if _, grouped := e.Attrs["g.mod"]; grouped {
				t.Errorf("attrs added before WithGroup must stay ungrouped: %+v", e.Attrs)
			}
		}
	}
	if !found {
		t.Errorf("handler entry not stored")
	}
}

func TestTeeHandler(t *testing.T) {
	ring := NewLogRing(10)
	h := NewTee(NewRingHandler(ring, slog.LevelInfo))
	slog.New(h).Info("via tee")
	if len(ring.Snapshot("", 0)) != 1 {
		t.Errorf("tee did not forward")
	}
}
