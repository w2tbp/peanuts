package pipeline

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/command"
)

var baseTime = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

func testLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

type fakeExecutor struct {
	mu    sync.Mutex
	reqs  []command.Request
	known map[string]bool
}

func (f *fakeExecutor) Execute(ctx context.Context, req command.Request) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	fields := strings.Fields(req.Text)
	if len(fields) == 0 {
		return false, nil
	}
	if f.known == nil {
		return false, nil
	}
	return f.known[fields[0]], nil
}

func (f *fakeExecutor) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *fakeExecutor) snapshot() []command.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]command.Request(nil), f.reqs...)
}

type fakeSink struct {
	mu    sync.Mutex
	items []*Message
	err   error
}

func (s *fakeSink) RecordGroupMessage(ctx context.Context, m *Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.items = append(s.items, m)
	return nil
}

func (s *fakeSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

func c2cEvent(id, peer, text string) channel.Event {
	return channel.Event{
		ID: id, Kind: channel.KindMessage, ChannelID: "qq-main",
		Scope: channel.ScopeC2C, PeerID: peer, SenderID: peer, SenderName: "user-" + peer,
		Text: text, AtBot: true, ReplyRef: &channel.ReplyRef{MsgID: "pm-" + id}, ReceivedAt: baseTime,
	}
}

func groupEvent(id, group, sender, text string, at bool) channel.Event {
	return channel.Event{
		ID: id, Kind: channel.KindMessage, ChannelID: "qq-main",
		Scope: channel.ScopeGroup, PeerID: group, SenderID: sender, SenderName: "member-" + sender,
		Text: text, AtBot: at, ReplyRef: &channel.ReplyRef{MsgID: "pm-" + id}, ReceivedAt: baseTime,
	}
}

type fixture struct {
	access *Access
	tier   *Tier
	hist   *History
	wake   *Wake
	exec   *fakeExecutor
	sink   *fakeSink
	chain  *Chain
}

func newFixture(t *testing.T, cfg AccessConfig, owners []string, histLimit int, active func(string, string) bool) *fixture {
	t.Helper()
	acc, err := NewAccess(cfg)
	if err != nil {
		t.Fatalf("NewAccess: %v", err)
	}
	exec := &fakeExecutor{known: map[string]bool{"/ping": true, "/stop": true}}
	sink := &fakeSink{}
	hist := NewHistory(HistoryOptions{Limit: histLimit, Sink: sink, Log: testLogger()})
	wake := NewWake(WakeOptions{Active: active, Untriggered: hist.RecordUntriggered})
	chain := NewChain(
		NewDedup(time.Minute, 256),
		acc,
		NewTier(TierOptions{Owners: owners}),
		NewCommand(exec),
		hist,
		wake,
		NewQuietWindow(QuietWindowOptions{}),
		NewFragmentMerge(),
		NewTrigger(),
	)
	return &fixture{access: acc, tier: NewTier(TierOptions{Owners: owners}), hist: hist, wake: wake, exec: exec, sink: sink, chain: chain}
}

func defaultAccessConfig() AccessConfig {
	return AccessConfig{
		C2CMode:    "allowlist",
		C2CAllow:   []string{"u-ok"},
		C2CDeny:    []string{"u-ban"},
		GroupMode:  "allowlist",
		GroupAllow: []string{"g-ok"},
		GroupDeny:  []string{"g-ban"},
	}
}

func TestChainMiddlewareOrder(t *testing.T) {
	fx := newFixture(t, defaultAccessConfig(), []string{"u-owner"}, 10, nil)
	got := strings.Join(fx.chain.Middlewares(), ",")
	want := "dedup,access,tier,command,history,wake,quietwindow,fragmentmerge,trigger"
	if got != want {
		t.Fatalf("middleware order = %s, want %s", got, want)
	}
}

func TestPipelineUnauthorizedAndBlacklistedZeroSideEffects(t *testing.T) {
	fx := newFixture(t, defaultAccessConfig(), nil, 10, nil)
	ctx := context.Background()

	cases := []struct {
		name string
		ev   channel.Event
	}{
		{"blacklisted c2c", c2cEvent("e1", "u-ban", "/ping")},
		{"unauthorized c2c allowlist", c2cEvent("e2", "u-stranger", "hello")},
		{"unauthorized group", groupEvent("e3", "g-other", "mem1", "@bot hi", true)},
		{"blacklisted group even when listed", groupEvent("e4", "g-ban", "mem1", "/stop", true)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := &Message{Ev: tc.ev}
			tr, err := fx.chain.Run(ctx, msg)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if tr != nil {
				t.Errorf("expected no trigger, got %+v", tr)
			}
			if !msg.SilentDrop || msg.Allowed {
				t.Errorf("flags: silentDrop=%v allowed=%v", msg.SilentDrop, msg.Allowed)
			}
			if fx.exec.count() != 0 {
				t.Errorf("command executor called %d times", fx.exec.count())
			}
			if fx.sink.count() != 0 {
				t.Errorf("history sink called %d times", fx.sink.count())
			}
			if h := fx.hist.Snapshot(msg.SessionKey); len(h) != 0 {
				t.Errorf("history buffer has %d items", len(h))
			}
		})
	}
}

func TestPipelineCommandShortCircuit(t *testing.T) {
	fx := newFixture(t, defaultAccessConfig(), []string{"u-owner"}, 10, nil)
	ctx := context.Background()

	// C2C command.
	msg := &Message{Ev: c2cEvent("c1", "u-ok", "  /ping  ")}
	tr, err := fx.chain.Run(ctx, msg)
	if err != nil || tr != nil {
		t.Fatalf("c2c command: tr=%v err=%v", tr, err)
	}
	if fx.exec.count() != 1 || fx.exec.snapshot()[0].Text != "  /ping  " {
		t.Fatalf("executor reqs = %+v", fx.exec.snapshot())
	}
	if fx.sink.count() != 0 {
		t.Errorf("command must not be persisted to history, sink=%d", fx.sink.count())
	}
	if msg.SenderTier != auth.TierMember {
		t.Errorf("tier = %v, want member", msg.SenderTier)
	}

	// Group command without @ must still short-circuit before wake.
	msg2 := &Message{Ev: groupEvent("c2", "g-ok", "mem1", "/stop", false)}
	tr, err = fx.chain.Run(ctx, msg2)
	if err != nil || tr != nil {
		t.Fatalf("group command: tr=%v err=%v", tr, err)
	}
	if fx.exec.count() != 2 {
		t.Fatalf("executor should have handled group command too, count=%d", fx.exec.count())
	}
	if h := fx.hist.Snapshot(msg2.SessionKey); len(h) != 0 || fx.sink.count() != 0 {
		t.Errorf("group command must not enter history: buf=%d sink=%d", len(h), fx.sink.count())
	}

	// Unknown slash text falls through as an ordinary message.
	msg3 := &Message{Ev: c2cEvent("c3", "u-ok", "/unknown arg")}
	tr, err = fx.chain.Run(ctx, msg3)
	if err != nil || tr == nil {
		t.Fatalf("unknown slash: tr=%v err=%v", tr, err)
	}
	if tr.Message.TriggerText != "/unknown arg" {
		t.Errorf("triggerText = %q", tr.Message.TriggerText)
	}
}

func TestPipelineGroupWakeAndHistory(t *testing.T) {
	active := map[string]bool{}
	var activeCalls [][2]string
	activeFn := func(sessionKey, senderID string) bool {
		activeCalls = append(activeCalls, [2]string{sessionKey, senderID})
		return active[sessionKey+"|"+senderID]
	}
	fx := newFixture(t, defaultAccessConfig(), []string{"u-owner"}, 10, activeFn)
	ctx := context.Background()

	// 1. Group plain chat without @: history only, no trigger, no sink? sink records it.
	plain := &Message{Ev: groupEvent("g1", "g-ok", "mem1", "  今天吃什么  ", false)}
	tr, err := fx.chain.Run(ctx, plain)
	if err != nil || tr != nil {
		t.Fatalf("plain chat: tr=%v err=%v", tr, err)
	}
	if !plain.Drop {
		t.Error("plain group chat should be dropped by wake")
	}
	if fx.sink.count() != 1 {
		t.Errorf("sink=%d, want 1", fx.sink.count())
	}
	buf := fx.hist.Snapshot(plain.SessionKey)
	if len(buf) != 1 || buf[0].Text != "今天吃什么" || buf[0].SenderID != "mem1" || buf[0].MsgID != "pm-g1" {
		t.Fatalf("history = %+v", buf)
	}
	if activeCalls[0][0] != plain.SessionKey || activeCalls[0][1] != "mem1" {
		t.Errorf("active callback args = %v", activeCalls)
	}
	if plain.SenderTier != auth.TierMember {
		t.Errorf("tier = %v", plain.SenderTier)
	}

	// 2. Follow-up fragment while the sender's quietwindow batch is active passes without @.
	active[plain.SessionKey+"|mem1"] = true
	frag := &Message{Ev: groupEvent("g2", "g-ok", "mem1", "  随便吧 ", false)}
	tr, err = fx.chain.Run(ctx, frag)
	if err != nil || tr == nil {
		t.Fatalf("active fragment: tr=%v err=%v", tr, err)
	}
	if tr.Message.TriggerText != "随便吧" {
		t.Errorf("triggerText = %q", tr.Message.TriggerText)
	}
	if len(tr.Message.History) != 1 || tr.Message.History[0].Text != "今天吃什么" {
		t.Errorf("history on trigger = %+v", tr.Message.History)
	}
	if tr.Message.ReplyRef == nil || tr.Message.ReplyRef.MsgID != "pm-g2" {
		t.Errorf("replyRef = %+v", tr.Message.ReplyRef)
	}
	if got := fx.hist.Snapshot(frag.SessionKey); len(got) != 2 {
		t.Errorf("history buffer after frag = %+v", got)
	}

	// 3. Another sender in the same group without @ is still dropped.
	other := &Message{Ev: groupEvent("g3", "g-ok", "mem2", "我也想说", false)}
	tr, err = fx.chain.Run(ctx, other)
	if err != nil || tr != nil {
		t.Fatalf("other sender: tr=%v err=%v", tr, err)
	}

	// 4. @ mention triggers and carries history excluding itself.
	at := &Message{Ev: groupEvent("g4", "g-ok", "mem1", " @bot 帮我看看 ", true)}
	tr, err = fx.chain.Run(ctx, at)
	if err != nil || tr == nil {
		t.Fatalf("@ message: tr=%v err=%v", tr, err)
	}
	if tr.Message.TriggerText != "@bot 帮我看看" {
		t.Errorf("triggerText = %q", tr.Message.TriggerText)
	}
	if len(tr.Message.History) != 3 {
		t.Errorf("history length = %d, want 3", len(tr.Message.History))
	}
	if tr.Message.TriggerText == "" || !tr.Message.Allowed {
		t.Errorf("trigger message flags = %+v", tr.Message)
	}
	tier := tr.Message.SenderTier
	if tier != auth.TierMember {
		t.Errorf("group member tier = %v", tier)
	}
}

func TestPipelineC2CAndDedup(t *testing.T) {
	fx := newFixture(t, defaultAccessConfig(), []string{"u-ok"}, 10, nil)
	ctx := context.Background()

	ev := c2cEvent("d1", "u-ok", " 你好 ")
	msg := &Message{Ev: ev}
	tr, err := fx.chain.Run(ctx, msg)
	if err != nil || tr == nil {
		t.Fatalf("first c2c: tr=%v err=%v", tr, err)
	}
	if tr.Message.TriggerText != "你好" {
		t.Errorf("triggerText = %q", tr.Message.TriggerText)
	}
	if tr.Message.SenderTier != auth.TierOwner {
		t.Errorf("owner tier = %v", tr.Message.SenderTier)
	}
	if tr.Message.ReplyRef == nil || tr.Message.ReplyRef.MsgID != "pm-d1" {
		t.Errorf("replyRef = %+v", tr.Message.ReplyRef)
	}
	if fx.sink.count() != 0 {
		t.Errorf("c2c messages must not go to the group history sink, got %d", fx.sink.count())
	}
	if h := fx.hist.Snapshot(msg.SessionKey); len(h) != 0 {
		t.Errorf("c2c history buffer = %+v", h)
	}

	// Duplicate event id is dropped.
	dup := &Message{Ev: ev}
	tr, err = fx.chain.Run(ctx, dup)
	if err != nil || tr != nil {
		t.Fatalf("duplicate: tr=%v err=%v", tr, err)
	}
	if !dup.Drop || dup.SilentDrop {
		t.Errorf("duplicate flags: drop=%v silent=%v", dup.Drop, dup.SilentDrop)
	}
}

func TestPipelineSessionKeyAndDefaults(t *testing.T) {
	fx := newFixture(t, defaultAccessConfig(), nil, 10, nil)
	msg := &Message{Ev: groupEvent("s1", "g-ok", "mem1", "hi", true)}
	msg.ReceivedAt = time.Time{}
	ev := msg.Ev
	ev.ReceivedAt = time.Time{}
	msg.Ev = ev
	tr, err := fx.chain.Run(context.Background(), msg)
	if err != nil || tr == nil {
		t.Fatalf("Run: tr=%v err=%v", tr, err)
	}
	if tr.SessionKey != "qq-main:group:g-ok" {
		t.Errorf("sessionKey = %q", tr.SessionKey)
	}
	if tr.Message.ReceivedAt.IsZero() {
		t.Error("ReceivedAt should default to now when event time is zero")
	}
}

func TestPipelineNonMessageEventsDrop(t *testing.T) {
	fx := newFixture(t, defaultAccessConfig(), nil, 10, nil)
	ev := channel.Event{
		ID: "int1", Kind: channel.KindInteraction, ChannelID: "qq-main",
		Scope: channel.ScopeC2C, PeerID: "u-ok", SenderID: "u-ok", ReceivedAt: baseTime,
	}
	tr, err := fx.chain.Run(context.Background(), &Message{Ev: ev})
	if err != nil || tr != nil {
		t.Fatalf("interaction: tr=%v err=%v", tr, err)
	}
}

func TestAccessMatrix(t *testing.T) {
	cases := []struct {
		name      string
		cfg       AccessConfig
		ev        channel.Event
		wantAllow bool
		wantDrop  bool
		wantMode  string
	}{
		{
			name: "empty mode defaults allowlist and allows listed", cfg: AccessConfig{C2CAllow: []string{"u1"}},
			ev: c2cEvent("1", "u1", "x"), wantAllow: true, wantMode: "allowlist",
		},
		{
			name: "empty mode defaults allowlist and rejects unlisted", cfg: AccessConfig{C2CAllow: []string{"u1"}},
			ev: c2cEvent("1", "u2", "x"), wantAllow: false, wantDrop: true,
		},
		{
			name: "open allows anyone", cfg: AccessConfig{C2CMode: "open"},
			ev: c2cEvent("1", "u2", "x"), wantAllow: true, wantMode: "open",
		},
		{
			name: "deny overrides open", cfg: AccessConfig{C2CMode: "open", C2CDeny: []string{"bad"}},
			ev: c2cEvent("1", "bad", "x"), wantAllow: false, wantDrop: true,
		},
		{
			name: "deny overrides allowlist", cfg: AccessConfig{C2CMode: "allowlist", C2CAllow: []string{"u1"}, C2CDeny: []string{"u1"}},
			ev: c2cEvent("1", "u1", "x"), wantAllow: false, wantDrop: true,
		},
		{
			name: "disabled rejects even listed", cfg: AccessConfig{C2CMode: "disabled", C2CAllow: []string{"u1"}},
			ev: c2cEvent("1", "u1", "x"), wantAllow: false, wantDrop: true,
		},
		{
			name: "group allowlist uses group openid", cfg: AccessConfig{GroupMode: "allowlist", GroupAllow: []string{"g1"}},
			ev: groupEvent("1", "g1", "mem", "x", false), wantAllow: true, wantMode: "allowlist",
		},
		{
			name: "group denied", cfg: AccessConfig{GroupMode: "open", GroupDeny: []string{"g2"}},
			ev: groupEvent("1", "g2", "mem", "x", false), wantAllow: false, wantDrop: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acc, err := NewAccess(tc.cfg)
			if err != nil {
				t.Fatalf("NewAccess: %v", err)
			}
			nextCalled := false
			msg := &Message{Ev: tc.ev}
			err = acc.Handle(context.Background(), msg, func(ctx context.Context, m *Message) error {
				nextCalled = true
				return nil
			})
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			if nextCalled != tc.wantAllow {
				t.Errorf("nextCalled=%v want %v", nextCalled, tc.wantAllow)
			}
			if msg.Allowed != tc.wantAllow {
				t.Errorf("Allowed=%v want %v", msg.Allowed, tc.wantAllow)
			}
			if msg.SilentDrop != tc.wantDrop {
				t.Errorf("SilentDrop=%v want %v", msg.SilentDrop, tc.wantDrop)
			}
			if tc.wantMode != "" && msg.AccessMode != tc.wantMode {
				t.Errorf("AccessMode=%q want %q", msg.AccessMode, tc.wantMode)
			}
		})
	}

	if _, err := NewAccess(AccessConfig{C2CMode: "weird"}); err == nil {
		t.Error("invalid access mode should error")
	}
	if _, err := NewAccess(AccessConfig{GroupMode: "weird"}); err == nil {
		t.Error("invalid group access mode should error")
	}
}

func TestTierResolution(t *testing.T) {
	tier := NewTier(TierOptions{Owners: []string{"owner1"}, Admins: []string{"admin1"}})
	noop := func(ctx context.Context, m *Message) error { return nil }
	cases := []struct {
		sender string
		msg    Message
		want   auth.Tier
	}{
		{"owner1", Message{Allowed: true, AccessMode: AccessOpen}, auth.TierOwner},
		{"admin1", Message{Allowed: true, AccessMode: AccessOpen}, auth.TierAdmin},
		{"member1", Message{Allowed: true, AccessMode: AccessAllow}, auth.TierMember},
		{"stranger1", Message{Allowed: true, AccessMode: AccessOpen}, auth.TierStranger},
		{"unknown", Message{Allowed: false}, auth.TierStranger},
		{"owner1", Message{Allowed: false}, auth.TierOwner},
	}
	for _, tc := range cases {
		msg := tc.msg
		msg.Ev.SenderID = tc.sender
		if err := tier.Handle(context.Background(), &msg, noop); err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if msg.SenderTier != tc.want {
			t.Errorf("sender=%s allowed=%v mode=%q => %v, want %v", tc.sender, tc.msg.Allowed, tc.msg.AccessMode, msg.SenderTier, tc.want)
		}
	}
}

func TestDedupTTLAndCapacity(t *testing.T) {
	now := baseTime
	d := NewDedup(time.Minute, 2)
	d.now = func() time.Time { return now }
	noop := func(ctx context.Context, m *Message) error { return nil }

	run := func(id string) bool {
		msg := &Message{Ev: channel.Event{ID: id, Kind: channel.KindMessage}}
		if err := d.Handle(context.Background(), msg, noop); err != nil {
			t.Fatal(err)
		}
		return msg.Drop
	}
	if run("a") {
		t.Fatal("first a should pass")
	}
	if !run("a") {
		t.Fatal("second a within TTL should drop")
	}
	now = now.Add(2 * time.Minute)
	if run("a") {
		t.Fatal("a after TTL should pass")
	}
	// capacity 2: a and b recorded, c evicts the LRU (a).
	if run("b") {
		t.Fatal("b should pass")
	}
	if !run("b") {
		t.Fatal("duplicate b should drop")
	}
	if run("c") {
		t.Fatal("c should pass")
	}
	if run("a") {
		t.Fatal("a was evicted by LRU and should pass")
	}
	// Empty ID is never deduplicated.
	if run("") || run("") {
		t.Fatal("empty event id should always pass")
	}
}

func TestHistoryRingLimitAndDisable(t *testing.T) {
	ctx := context.Background()
	sink := &fakeSink{}
	h := NewHistory(HistoryOptions{Limit: 3, Sink: sink, Log: testLogger()})
	noop := func(ctx context.Context, m *Message) error { return nil }
	for i := 0; i < 5; i++ {
		m := &Message{Ev: groupEvent("h"+string(rune('0'+i)), "g1", "mem1", "t"+string(rune('0'+i)), false), SessionKey: "s1", ReceivedAt: baseTime.Add(time.Duration(i) * time.Second)}
		if err := h.Handle(ctx, m, noop); err != nil {
			t.Fatalf("Handle: %v", err)
		}
	}
	snap := h.Snapshot("s1")
	if len(snap) != 3 {
		t.Fatalf("snapshot len = %d, want 3", len(snap))
	}
	for i, want := range []string{"t2", "t3", "t4"} {
		if snap[i].Text != want {
			t.Errorf("snap[%d] = %q, want %q", i, snap[i].Text, want)
		}
	}
	if h.Snapshot("other") != nil {
		t.Error("other session should be empty")
	}
	if sink.count() != 0 {
		t.Errorf("history Handle must not persist; sink count = %d", sink.count())
	}
	// Only wake-dropped messages are persisted as context.
	h.RecordUntriggered(ctx, &Message{Ev: groupEvent("h5", "g1", "mem1", "闲聊", false), SessionKey: "s1", ReceivedAt: baseTime})
	if sink.count() != 1 {
		t.Errorf("sink count after RecordUntriggered = %d, want 1", sink.count())
	}

	// Non-group and non-message events are not buffered.
	c2c := &Message{Ev: c2cEvent("x", "u1", "hi"), SessionKey: "s2", ReceivedAt: baseTime}
	_ = h.Handle(ctx, c2c, noop)
	h.RecordUntriggered(ctx, c2c)
	if h.Snapshot("s2") != nil {
		t.Error("c2c message should not enter group history buffer")
	}
	if sink.count() != 1 {
		t.Errorf("c2c RecordUntriggered must not persist, sink=%d", sink.count())
	}

	// Disabled history: no buffer, no sink.
	sink2 := &fakeSink{}
	disabled := NewHistory(HistoryOptions{Limit: 0, Sink: sink2, Log: testLogger()})
	m := &Message{Ev: groupEvent("h9", "g1", "mem1", "text", false), SessionKey: "s3", ReceivedAt: baseTime}
	if err := disabled.Handle(ctx, m, noop); err != nil {
		t.Fatal(err)
	}
	disabled.RecordUntriggered(ctx, m)
	if disabled.Snapshot("s3") != nil || sink2.count() != 0 {
		t.Errorf("disabled history recorded: snap=%v sink=%d", disabled.Snapshot("s3"), sink2.count())
	}
}

func TestHistoryLiveLimit(t *testing.T) {
	ctx := context.Background()
	sink := &fakeSink{}
	limit := 5
	h := NewHistory(HistoryOptions{Limit: 0, LimitFn: func() int { return limit }, Sink: sink, Log: testLogger()})
	noop := func(ctx context.Context, m *Message) error { return nil }
	// LimitFn overrides the static zero: buffering is enabled live.
	for i := 0; i < 4; i++ {
		m := &Message{Ev: groupEvent("l"+string(rune('0'+i)), "g1", "mem1", "t"+string(rune('0'+i)), false), SessionKey: "s1", ReceivedAt: baseTime.Add(time.Duration(i) * time.Second)}
		if err := h.Handle(ctx, m, noop); err != nil {
			t.Fatalf("Handle: %v", err)
		}
	}
	if snap := h.Snapshot("s1"); len(snap) != 4 {
		t.Fatalf("snapshot len = %d, want 4", len(snap))
	}
	// Shrinking the live limit trims the buffer on the next append.
	limit = 2
	if err := h.Handle(ctx, &Message{Ev: groupEvent("l4", "g1", "mem1", "t4", false), SessionKey: "s1", ReceivedAt: baseTime.Add(5 * time.Second)}, noop); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	snap := h.Snapshot("s1")
	if len(snap) != 2 || snap[0].Text != "t3" || snap[1].Text != "t4" {
		t.Fatalf("snap = %+v", snap)
	}
	// Zero disables history live: no prior history is attached and dropped
	// messages are not persisted.
	limit = 0
	m := &Message{Ev: groupEvent("l5", "g1", "mem1", "t5", false), SessionKey: "s1", ReceivedAt: baseTime.Add(6 * time.Second)}
	if err := h.Handle(ctx, m, noop); err != nil {
		t.Fatalf("Handle disabled: %v", err)
	}
	if m.History != nil {
		t.Errorf("disabled history attached: %+v", m.History)
	}
	h.RecordUntriggered(ctx, m)
	if sink.count() != 0 {
		t.Errorf("disabled RecordUntriggered persisted %d rows", sink.count())
	}
}

func TestHistorySanitizeAttachmentsDedupeAndReset(t *testing.T) {
	ctx := context.Background()
	sink := &fakeSink{}
	h := NewHistory(HistoryOptions{Limit: 10, Sink: sink, Log: testLogger()})
	noop := func(ctx context.Context, m *Message) error { return nil }

	ext := base64.StdEncoding.EncodeToString([]byte(`{"text":"微笑"}`))
	ev := groupEvent("h1", "g1", "mem1", `<faceType=1,faceId="14",ext="`+ext+`"> 看这个 [<face,id=5/>]`, false)
	ev.Attachments = []channel.Attachment{
		{Kind: "image"},
		{Kind: "file", Filename: "report.pdf", Size: 2048},
	}
	m := &Message{Ev: ev, SessionKey: "s1", ReceivedAt: baseTime}
	if err := h.Handle(ctx, m, noop); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	dupEv := ev
	dupEv.ID = "h1-dup"
	dupEv.Text = "重复投递"
	if err := h.Handle(ctx, &Message{Ev: dupEv, SessionKey: "s1", ReceivedAt: baseTime}, noop); err != nil {
		t.Fatalf("Handle dup: %v", err)
	}

	snap := h.Snapshot("s1")
	if len(snap) != 1 {
		t.Fatalf("snapshot len = %d, want 1 (duplicate msg id ignored): %+v", len(snap), snap)
	}
	if snap[0].Text != "【表情: 微笑】 看这个" {
		t.Fatalf("history text = %q, want sanitized", snap[0].Text)
	}
	if len(snap[0].Attachments) != 2 || snap[0].Attachments[1].Filename != "report.pdf" {
		t.Fatalf("history attachments = %+v", snap[0].Attachments)
	}

	dropped := &Message{Ev: ev, SessionKey: "s1", ReceivedAt: baseTime}
	h.RecordUntriggered(ctx, dropped)
	if sink.count() != 1 {
		t.Fatalf("sink count = %d, want 1", sink.count())
	}
	want := "【表情: 微笑】 看这个\n[图片]\n[文件: report.pdf (2.0 KB)]"
	if got := sink.items[0].Ev.Text; got != want {
		t.Fatalf("persisted context = %q, want %q", got, want)
	}
	if dropped.Ev.Text == want {
		t.Fatal("RecordUntriggered must not mutate the caller's message")
	}

	empty := &Message{Ev: groupEvent("h2", "g1", "mem1", "   ", false), SessionKey: "s1", ReceivedAt: baseTime}
	h.RecordUntriggered(ctx, empty)
	if sink.count() != 1 {
		t.Fatalf("empty message persisted: sink count = %d", sink.count())
	}

	h.Reset("s1")
	if h.Snapshot("s1") != nil {
		t.Fatalf("Reset did not clear buffer: %+v", h.Snapshot("s1"))
	}
}

func TestHistorySinkErrorDoesNotBreakChain(t *testing.T) {
	sink := &fakeSink{err: errors.New("db down")}
	h := NewHistory(HistoryOptions{Limit: 5, Sink: sink, Log: testLogger()})
	m := &Message{Ev: groupEvent("h1", "g1", "mem1", "text", false), SessionKey: "s1", ReceivedAt: baseTime}
	if err := h.Handle(context.Background(), m, func(ctx context.Context, m *Message) error { return nil }); err != nil {
		t.Fatalf("Handle returned error: %v", err)
	}
	// A failing sink is logged and swallowed by RecordUntriggered.
	h.RecordUntriggered(context.Background(), m)
	if len(h.Snapshot("s1")) != 1 {
		t.Error("in-memory buffer should still record the message")
	}
}

func TestWakeRules(t *testing.T) {
	noop := func(ctx context.Context, m *Message) error { return nil }
	activeKey, activeSender := "", ""
	w := NewWake(WakeOptions{Active: func(sessionKey, senderID string) bool {
		activeKey, activeSender = sessionKey, senderID
		return sessionKey == "s-active" && senderID == "mem1"
	}})
	cases := []struct {
		name     string
		ev       channel.Event
		session  string
		wantDrop bool
		wantText string
	}{
		{"c2c always triggers", c2cEvent("w1", "u1", "  hi "), "s-c2c", false, "hi"},
		{"group at triggers", groupEvent("w2", "g1", "mem2", " @bot hi ", true), "s-g", false, "@bot hi"},
		{"group plain dropped", groupEvent("w3", "g1", "mem2", "chat", false), "s-g", true, ""},
		{"group active sender passes", groupEvent("w4", "g1", "mem1", " frag ", false), "s-active", false, "frag"},
		{"group active different sender dropped", groupEvent("w5", "g1", "mem3", "frag", false), "s-active", true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &Message{Ev: tc.ev, SessionKey: tc.session}
			called := false
			if err := w.Handle(context.Background(), m, func(ctx context.Context, m *Message) error {
				called = true
				return noop(ctx, m)
			}); err != nil {
				t.Fatal(err)
			}
			if m.Drop != tc.wantDrop {
				t.Errorf("Drop=%v want %v", m.Drop, tc.wantDrop)
			}
			if called == tc.wantDrop {
				t.Errorf("next called=%v with wantDrop=%v", called, tc.wantDrop)
			}
			if m.TriggerText != tc.wantText {
				t.Errorf("TriggerText=%q want %q", m.TriggerText, tc.wantText)
			}
		})
	}
	if activeKey == "" || activeSender == "" {
		t.Errorf("active callback was never invoked (key=%q sender=%q)", activeKey, activeSender)
	}
}

func TestChainDropAndErrorSemantics(t *testing.T) {
	// A middleware that sets Drop but still calls next must stop the chain.
	secondCalled := false
	c := NewChain(
		mwFunc{name: "dropper", fn: func(ctx context.Context, m *Message, next Next) error {
			m.Drop = true
			return next(ctx, m)
		}},
		mwFunc{name: "second", fn: func(ctx context.Context, m *Message, next Next) error {
			secondCalled = true
			return next(ctx, m)
		}},
	)
	tr, err := c.Run(context.Background(), &Message{Ev: c2cEvent("e1", "u1", "x")})
	if err != nil || tr != nil || secondCalled {
		t.Fatalf("tr=%v err=%v secondCalled=%v", tr, err, secondCalled)
	}

	// Errors propagate and abort.
	boom := errors.New("boom")
	c2 := NewChain(
		mwFunc{name: "err", fn: func(ctx context.Context, m *Message, next Next) error { return boom }},
		mwFunc{name: "never", fn: func(ctx context.Context, m *Message, next Next) error {
			t.Error("second middleware should not run after error")
			return next(ctx, m)
		}},
	)
	if _, err := c2.Run(context.Background(), &Message{Ev: c2cEvent("e2", "u1", "x")}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}

	// Nil message rejected.
	if _, err := c.Run(context.Background(), nil); err == nil {
		t.Fatal("nil message should error")
	}

	// Middleware can pass a fresh message pointer to next; trigger uses the latest.
	replaced := &Message{Ev: groupEvent("e3", "g1", "m1", "replaced", true), TriggerText: "replaced", SessionKey: "s-new"}
	c3 := NewChain(mwFunc{name: "swap", fn: func(ctx context.Context, m *Message, next Next) error {
		return next(ctx, replaced)
	}})
	tr, err = c3.Run(context.Background(), &Message{Ev: c2cEvent("e4", "u1", "orig")})
	if err != nil || tr == nil || tr.SessionKey != "s-new" || tr.Message.TriggerText != "replaced" {
		t.Fatalf("swapped trigger = %+v err=%v", tr, err)
	}
}

type mwFunc struct {
	name string
	fn   func(ctx context.Context, m *Message, next Next) error
}

func (f mwFunc) Name() string { return f.name }
func (f mwFunc) Handle(ctx context.Context, m *Message, next Next) error {
	return f.fn(ctx, m, next)
}

func TestDedupSeenExported(t *testing.T) {
	d := NewDedup(time.Minute, 2)
	if d.Seen("") {
		t.Fatal("empty id should never be dropped")
	}
	if d.Seen("x") {
		t.Fatal("first Seen(x) should be false")
	}
	if !d.Seen("x") {
		t.Fatal("second Seen(x) should be true")
	}
	err := d.Handle(context.Background(), &Message{Ev: channel.Event{ID: "x"}}, func(context.Context, *Message) error {
		t.Fatal("next should not run for duplicate")
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected handle error: %v", err)
	}
}

func TestWakeSilentDropsGroupMessages(t *testing.T) {
	silent := map[string]bool{"g1": true}
	var untriggered []*Message
	w := NewWake(WakeOptions{
		Silent: func(channelID, peerID string) bool {
			return channelID == "qq-main" && silent[peerID]
		},
		Untriggered: func(ctx context.Context, m *Message) {
			untriggered = append(untriggered, m)
		},
	})
	called := false
	next := func(ctx context.Context, m *Message) error { called = true; return nil }

	// Explicit @ in a muted group is dropped as untriggered before wake.
	m := &Message{Ev: groupEvent("s1", "g1", "u1", "@bot 在吗", true)}
	if err := w.Handle(context.Background(), m, next); err != nil {
		t.Fatal(err)
	}
	if !m.Drop || called || m.TriggerText != "" {
		t.Fatalf("muted group: drop=%v called=%v trigger=%q", m.Drop, called, m.TriggerText)
	}
	if len(untriggered) != 1 || untriggered[0] != m {
		t.Fatalf("untriggered = %+v", untriggered)
	}

	// Turn the mute off: the same message now triggers.
	silent["g1"] = false
	called = false
	m2 := &Message{Ev: groupEvent("s2", "g1", "u1", "@bot 在吗", true)}
	if err := w.Handle(context.Background(), m2, next); err != nil {
		t.Fatal(err)
	}
	if m2.Drop || !called || m2.TriggerText != "@bot 在吗" {
		t.Fatalf("unmuted group: drop=%v called=%v trigger=%q", m2.Drop, called, m2.TriggerText)
	}

	// C2C is never affected by the group mute.
	silent["u1"] = true
	called = false
	m3 := &Message{Ev: c2cEvent("s3", "u1", "晚安")}
	if err := w.Handle(context.Background(), m3, next); err != nil {
		t.Fatal(err)
	}
	if m3.Drop || !called {
		t.Fatalf("c2c should pass: drop=%v called=%v", m3.Drop, called)
	}
}
