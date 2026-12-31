package channel

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDispatcherStreamSerializesAndReusesAnchor(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true, Streaming: true, Buttons: true, MaxTextLen: 1000}, DispatcherOptions{})
	ctx := context.Background()
	scope, peer, msgID := ScopeC2C, "U1", "m1"
	d.Remember(scope, peer, ReplyRef{MsgID: msgID})
	ref := &ReplyRef{MsgID: msgID}

	var calls atomic.Int32
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	fa.hook = func(Outbound) {
		if calls.Add(1) == 1 {
			close(firstEntered)
			<-releaseFirst
		}
	}

	firstErr := make(chan error, 1)
	go func() {
		_, err := d.Send(ctx, Outbound{
			Scope: scope, PeerID: peer, Kind: OutKindMarkdown, Text: "第一段",
			ReplyTo: ref, StreamKey: "sk-1",
		})
		firstErr <- err
	}()
	<-firstEntered

	secondDone := make(chan error, 1)
	go func() {
		_, err := d.Send(ctx, Outbound{
			Scope: scope, PeerID: peer, Kind: OutKindMarkdown, Text: "第一段第二段",
			ReplyTo: ref, StreamKey: "sk-1",
		})
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		t.Fatalf("second stream update finished while first was blocked: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if calls.Load() != 1 {
		t.Fatalf("concurrent sends = %d, want 1 while first is blocked", calls.Load())
	}
	close(releaseFirst)
	if err := <-firstErr; err != nil {
		t.Fatalf("first update: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second update: %v", err)
	}

	kb := &Keyboard{Content: KeyboardContent{Rows: []KeyboardRow{{Buttons: []KeyboardButton{{ID: "b1"}}}}}}
	if _, err := d.Send(ctx, Outbound{
		Scope: scope, PeerID: peer, Kind: OutKindMarkdown, Text: "第一段第二段完",
		ReplyTo: ref, Keyboard: kb, StreamKey: "sk-1", StreamFinal: true,
	}); err != nil {
		t.Fatalf("final update: %v", err)
	}
	sent := fa.snapshot()
	if len(sent) != 3 {
		t.Fatalf("sent = %d, want 3: %+v", len(sent), sent)
	}
	for i, msg := range sent {
		if msg.StreamKey != "sk-1" {
			t.Errorf("sent[%d].StreamKey = %q", i, msg.StreamKey)
		}
		if wantFinal := i == 2; msg.StreamFinal != wantFinal {
			t.Errorf("sent[%d].StreamFinal = %v, want %v", i, msg.StreamFinal, wantFinal)
		}
		if msg.ReplyTo == nil || msg.ReplyTo.MsgID != msgID || msg.ReplyTo.Seq != 1 {
			t.Errorf("sent[%d].ReplyTo = %+v, want m1 seq 1", i, msg.ReplyTo)
		}
		if i < 2 && msg.Keyboard != nil {
			t.Errorf("sent[%d] has keyboard on intermediate update", i)
		}
	}
	if sent[0].Text != "第一段" || sent[1].Text != "第一段第二段" || sent[2].Text != "第一段第二段完" {
		t.Errorf("stream texts = %q, %q, %q", sent[0].Text, sent[1].Text, sent[2].Text)
	}
	if sent[2].Keyboard == nil {
		t.Error("final update lost keyboard")
	}

	// Later outbounds on the same anchor continue the shared msg_seq sequence.
	receipts, err := d.Send(ctx, Outbound{Scope: scope, PeerID: peer, Kind: OutKindMarkdown, Text: "后续消息"})
	if err != nil {
		t.Fatalf("subsequent send: %v", err)
	}
	if len(receipts) != 1 || receipts[0].Seq != 2 || !receipts[0].Passive {
		t.Fatalf("subsequent receipts = %+v, want one passive seq 2", receipts)
	}
}

func TestDispatcherStreamingDegradesWithoutCapability(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true, MaxTextLen: 10}, DispatcherOptions{})
	ctx := context.Background()
	d.Remember(ScopeC2C, "U1", ReplyRef{MsgID: "m1"})
	ref := &ReplyRef{MsgID: "m1"}

	r, err := d.Send(ctx, Outbound{
		Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: "中间片段",
		ReplyTo: ref, StreamKey: "sk-2",
	})
	if err != nil || len(r) != 0 {
		t.Fatalf("intermediate = %+v, %v", r, err)
	}
	if len(fa.snapshot()) != 0 {
		t.Fatalf("intermediate should be dropped without Streaming capability")
	}

	long := "0123456789abcdef"
	receipts, err := d.Send(ctx, Outbound{
		Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: long,
		ReplyTo: ref, StreamKey: "sk-2", StreamFinal: true,
	})
	if err != nil {
		t.Fatalf("final: %v", err)
	}
	if len(receipts) != 2 {
		t.Fatalf("receipts = %d, want 2 chunks: %+v", len(receipts), receipts)
	}
	sent := fa.snapshot()
	if len(sent) != 2 {
		t.Fatalf("sent = %d, want 2", len(sent))
	}
	for i, msg := range sent {
		if msg.Kind != OutKindMarkdown || msg.StreamKey != "" || msg.StreamFinal {
			t.Errorf("sent[%d] not degraded to plain markdown: %+v", i, msg)
		}
		if msg.ReplyTo == nil || msg.ReplyTo.Seq != i+1 {
			t.Errorf("sent[%d].ReplyTo = %+v, want seq %d", i, msg.ReplyTo, i+1)
		}
	}
	if sent[0].Text+sent[1].Text != long {
		t.Errorf("chunks = %q + %q, want %q", sent[0].Text, sent[1].Text, long)
	}
}

func TestDispatcherStreamingFinalWithoutUpdatesChunks(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true, Streaming: true, MaxTextLen: 8}, DispatcherOptions{})
	ctx := context.Background()
	d.Remember(ScopeC2C, "U1", ReplyRef{MsgID: "m1"})
	text := strings.Repeat("a", 20)
	receipts, err := d.Send(ctx, Outbound{
		Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: text,
		ReplyTo: &ReplyRef{MsgID: "m1"}, StreamKey: "sk-3", StreamFinal: true,
	})
	if err != nil {
		t.Fatalf("final without updates: %v", err)
	}
	sent := fa.snapshot()
	if len(sent) != len(receipts) || len(sent) < 2 {
		t.Fatalf("sent=%d receipts=%d, want segmented fallback", len(sent), len(receipts))
	}
	for i, msg := range sent {
		if msg.StreamKey != "" || msg.StreamFinal {
			t.Errorf("sent[%d] kept stream flags on chunked fallback: %+v", i, msg)
		}
	}
	// The failed-caps state was cleared, so a later stream key starts fresh.
	if _, err := d.Send(ctx, Outbound{
		Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: "fresh",
		StreamKey: "sk-3",
	}); err != nil {
		t.Fatalf("reuse stream key: %v", err)
	}
	sent = fa.snapshot()
	if last := sent[len(sent)-1]; last.StreamFinal || last.StreamKey != "sk-3" {
		t.Errorf("fresh stream update = %+v", last)
	}
}

func TestDispatcherStreamActivePushUpdatesStaySerial(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true, Streaming: true, MaxTextLen: 1000}, DispatcherOptions{})
	ctx := context.Background()
	// No remembered anchors: stream opens through active push.
	for _, msg := range []Outbound{
		{Scope: ScopeC2C, PeerID: "U9", Kind: OutKindMarkdown, Text: "a", StreamKey: "sk-active"},
		{Scope: ScopeC2C, PeerID: "U9", Kind: OutKindMarkdown, Text: "ab", StreamKey: "sk-active"},
		{Scope: ScopeC2C, PeerID: "U9", Kind: OutKindMarkdown, Text: "abc", StreamKey: "sk-active", StreamFinal: true},
	} {
		if _, err := d.Send(ctx, msg); err != nil {
			t.Fatalf("active stream send: %v", err)
		}
	}
	sent := fa.snapshot()
	if len(sent) != 3 {
		t.Fatalf("sent = %d, want 3", len(sent))
	}
	for i, msg := range sent {
		if msg.ReplyTo != nil {
			t.Errorf("sent[%d].ReplyTo = %+v, want nil active push", i, msg.ReplyTo)
		}
	}
}

func TestDispatcherStreamConcurrentKeysDoNotSerialize(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true, Streaming: true, MaxTextLen: 1000}, DispatcherOptions{})
	ctx := context.Background()
	var active, maxActive atomic.Int32
	fa.hook = func(Outbound) {
		n := active.Add(1)
		for {
			old := maxActive.Load()
			if n <= old || maxActive.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		active.Add(-1)
	}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.Send(ctx, Outbound{
				Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: "x", StreamKey: "sk-a",
			}); err != nil {
				t.Errorf("send a: %v", err)
			}
		}()
	}
	wg.Wait()
	// Distinct stream keys may proceed concurrently.
	start := time.Now()
	var wg2 sync.WaitGroup
	for _, key := range []string{"sk-b", "sk-c"} {
		wg2.Add(1)
		go func(key string) {
			defer wg2.Done()
			_, _ = d.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: "y", StreamKey: key})
		}(key)
	}
	wg2.Wait()
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("distinct stream keys serialized unexpectedly: %v", elapsed)
	}
}
