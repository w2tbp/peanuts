package app

import (
	"context"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/kernel"
)

func waitBusEvent(t *testing.T, ch <-chan kernel.Event) kernel.Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for bus event")
		return kernel.Event{}
	}
}

func TestAppPublishesBusMessageAndUsageEvents(t *testing.T) {
	env := newTestEnv(t, nil)
	inbound := make(chan kernel.Event, 8)
	outbound := make(chan kernel.Event, 8)
	usageCh := make(chan kernel.Event, 8)
	cancelIn := env.app.bus.Subscribe(kernel.TopicMessageInbound, func(_ context.Context, ev kernel.Event) {
		inbound <- ev
	})
	cancelOut := env.app.bus.Subscribe(kernel.TopicMessageOutbound, func(_ context.Context, ev kernel.Event) {
		outbound <- ev
	})
	cancelUsage := env.app.bus.Subscribe(kernel.TopicUsage, func(_ context.Context, ev kernel.Event) {
		usageCh <- ev
	})
	defer cancelIn()
	defer cancelOut()
	defer cancelUsage()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	// Denied peers must never surface an inbound summary.
	env.adapter.events <- c2cEvent("e0", "u-denied", "u-denied", "陌生人", "不该出现", "m0")
	time.Sleep(50 * time.Millisecond)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "你好", "m1")
	out := waitOutbound(t, env.adapter)
	if out.Text != "回复:你好" {
		t.Fatalf("outbound = %+v", out)
	}

	ev := waitBusEvent(t, inbound)
	summary, ok := ev.Payload.(messageSummary)
	if !ok {
		t.Fatalf("inbound payload type = %T", ev.Payload)
	}
	if summary.Direction != "inbound" || summary.ChannelID != "qq-main" || summary.Scope != "c2c" ||
		summary.PeerID != "u1" || summary.SenderID != "u1" || summary.SenderName != "小明" ||
		summary.Preview != "你好" || summary.Length != 2 || !summary.Triggered ||
		summary.SessionKey != "qq-main:c2c:u1" || summary.Time.IsZero() {
		t.Fatalf("inbound summary = %+v", summary)
	}
	if ev.ChannelID != "qq-main" || ev.Time.IsZero() {
		t.Fatalf("inbound envelope = %+v", ev)
	}

	outEv := waitBusEvent(t, outbound)
	outSummary, ok := outEv.Payload.(messageSummary)
	if !ok {
		t.Fatalf("outbound payload type = %T", outEv.Payload)
	}
	if outSummary.Direction != "outbound" || outSummary.ChannelID != "qq-main" || outSummary.Scope != "c2c" ||
		outSummary.PeerID != "u1" || outSummary.Preview != "回复:你好" || outSummary.Length != len([]rune("回复:你好")) ||
		outSummary.Kind != string(channel.OutKindMarkdown) || outSummary.Time.IsZero() {
		t.Fatalf("outbound summary = %+v", outSummary)
	}

	usageEv := waitBusEvent(t, usageCh)
	usageSum, ok := usageEv.Payload.(usageSummary)
	if !ok {
		t.Fatalf("usage payload type = %T", usageEv.Payload)
	}
	if usageSum.Provider != "fake" || usageSum.Model != "fake-model" ||
		usageSum.InputTokens != 10 || usageSum.OutputTokens != 4 || usageSum.IsError || usageSum.SessionID == "" {
		t.Fatalf("usage summary = %+v", usageSum)
	}

	// Untriggered group chatter is summarized with triggered=false.
	env.adapter.events <- groupEvent("e2", "g1", "u2", "成员", "群闲聊", false, "m2")
	ev = waitBusEvent(t, inbound)
	summary, ok = ev.Payload.(messageSummary)
	if !ok {
		t.Fatalf("group inbound payload type = %T", ev.Payload)
	}
	if summary.Scope != "group" || summary.PeerID != "g1" || summary.SenderID != "u2" ||
		summary.Preview != "群闲聊" || summary.Triggered {
		t.Fatalf("group inbound summary = %+v", summary)
	}
}
