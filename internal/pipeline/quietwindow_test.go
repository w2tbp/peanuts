package pipeline

import (
	"context"
	"sync"
	"testing"
	"time"
)

type fakeTimer struct {
	at      time.Duration
	seq     int
	fn      func()
	done    bool
	stopped bool
}

func (t *fakeTimer) Stop() bool {
	if t.done || t.stopped {
		return false
	}
	t.stopped = true
	return true
}

// fakeScheduler drives quietwindow timers deterministically: advancing time
// fires due timers synchronously in deadline order.
type fakeScheduler struct {
	mu     sync.Mutex
	now    time.Duration
	seq    int
	timers []*fakeTimer
}

func (s *fakeScheduler) afterFunc(d time.Duration, fn func()) quietTimer {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &fakeTimer{at: s.now + d, seq: s.seq, fn: fn}
	s.seq++
	s.timers = append(s.timers, t)
	return t
}

func (s *fakeScheduler) active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.timers {
		if !t.done && !t.stopped {
			n++
		}
	}
	return n
}

func (s *fakeScheduler) advance(d time.Duration) {
	target := s.now + d
	for {
		s.mu.Lock()
		var next *fakeTimer
		for _, t := range s.timers {
			if t.done || t.stopped || t.at > target {
				continue
			}
			if next == nil || t.at < next.at || (t.at == next.at && t.seq < next.seq) {
				next = t
			}
		}
		if next == nil {
			s.now = target
			s.mu.Unlock()
			return
		}
		next.done = true
		s.now = next.at
		s.mu.Unlock()
		next.fn()
	}
}

type quietHarness struct {
	t        *testing.T
	q        *QuietWindow
	sched    *fakeScheduler
	chain    *Chain
	cfg      QuietWindowConfig
	mu       sync.Mutex
	released []*Trigger
}

func newQuietHarness(t *testing.T, cfg QuietWindowConfig) *quietHarness {
	t.Helper()
	h := &quietHarness{t: t, sched: &fakeScheduler{}, cfg: cfg}
	tail := NewChain(NewFragmentMerge(), NewTrigger())
	h.q = NewQuietWindow(QuietWindowOptions{
		Config: func() QuietWindowConfig { return h.cfg },
		Tail:   tail,
		Release: func(_ context.Context, tr *Trigger) {
			h.mu.Lock()
			h.released = append(h.released, tr)
			h.mu.Unlock()
		},
		Logger:    testLogger(),
		afterFunc: h.sched.afterFunc,
	})
	h.chain = NewChain(h.q, NewFragmentMerge(), NewTrigger())
	return h
}

func (h *quietHarness) setConfig(cfg QuietWindowConfig) { h.cfg = cfg }

func (h *quietHarness) run(m *Message) *Trigger {
	h.t.Helper()
	tr, err := h.chain.Run(context.Background(), m)
	if err != nil {
		h.t.Fatalf("chain.Run: %v", err)
	}
	return tr
}

func (h *quietHarness) triggers() []*Trigger {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*Trigger(nil), h.released...)
}

func qGroup(id, group, sender, text string, at bool) *Message {
	return &Message{Ev: groupEvent(id, group, sender, text, at), ReceivedAt: baseTime}
}

func TestQuietWindowDisabledPassesThrough(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 0, MaxWaitMS: 1000, MaxFragments: 4})
	m := qGroup("a", "g1", "u1", "一句话", true)
	tr := h.run(m)
	if tr == nil || tr.Message != m {
		t.Fatalf("disabled quietwindow must pass through synchronously, got %+v", tr)
	}
	if h.sched.active() != 0 {
		t.Fatalf("disabled quietwindow scheduled %d timers", h.sched.active())
	}
	if len(h.triggers()) != 0 {
		t.Fatal("disabled quietwindow must not call Release")
	}
	if h.q.Active(m.SessionKey, "u1") {
		t.Fatal("disabled quietwindow must not open a bucket")
	}
}

func TestQuietWindowMissingHardCapDisabled(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 0, MaxFragments: 4})
	m := qGroup("a", "g1", "u1", "一句话", true)
	if tr := h.run(m); tr == nil || tr.Message != m {
		t.Fatalf("missing hard cap must not hold messages forever, got %+v", tr)
	}
	if h.sched.active() != 0 {
		t.Fatalf("timers = %d", h.sched.active())
	}
}

func TestQuietWindowMergesThreeFragments(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 4})
	a := qGroup("a", "g1", "u1", "第一片", true)
	b := qGroup("b", "g1", "u1", "第二片", false)
	c := qGroup("c", "g1", "u1", "第三片", false)
	for i, m := range []*Message{a, b, c} {
		if tr := h.run(m); tr != nil {
			t.Fatalf("fragment %d must be held, got %+v", i, tr)
		}
	}
	if !h.q.Active(a.SessionKey, "u1") {
		t.Fatal("bucket must be active while held")
	}
	if h.sched.active() != 2 {
		t.Fatalf("active timers = %d, want quiet+cap", h.sched.active())
	}
	h.sched.advance(ms(99))
	if len(h.triggers()) != 0 {
		t.Fatal("flushed before idle window elapsed")
	}
	h.sched.advance(ms(1))
	got := h.triggers()
	if len(got) != 1 {
		t.Fatalf("triggers = %d, want 1", len(got))
	}
	tr := got[0]
	if tr.Message != c {
		t.Fatal("survivor must be the last fragment")
	}
	if tr.Message.TriggerText != "第一片\n第二片\n第三片" {
		t.Fatalf("trigger text = %q", tr.Message.TriggerText)
	}
	if len(tr.Message.Fragments) != 3 || tr.Message.Fragments[0].Text != "第一片" || tr.Message.Fragments[2].Text != "第三片" {
		t.Fatalf("fragments = %+v", tr.Message.Fragments)
	}
	if tr.Message.ReplyRef == nil || tr.Message.ReplyRef.MsgID != "pm-a" {
		t.Fatalf("anchor = %+v, want first fragment pm-a", tr.Message.ReplyRef)
	}
	if h.q.Active(a.SessionKey, "u1") {
		t.Fatal("bucket must close after flush")
	}
	if h.sched.active() != 0 {
		t.Fatalf("timers left after flush = %d", h.sched.active())
	}
}

func TestQuietWindowSingleFragmentNoViews(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 4})
	only := qGroup("a", "g1", "u1", "就一句话", true)
	h.run(only)
	h.sched.advance(ms(100))
	got := h.triggers()
	if len(got) != 1 || got[0].Message != only {
		t.Fatalf("triggers = %+v", got)
	}
	if only.Fragments != nil {
		t.Fatalf("single fragment views = %+v", only.Fragments)
	}
}

func TestQuietWindowCleansEarlyFragments(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 4})
	dirty := qGroup("a", "g1", "u1", "<@!10000> 帮我看 [<face,id=5/>] 这张", false)
	last := qGroup("b", "g1", "u1", "<@!10000> 就这张", false)
	h.run(dirty)
	h.run(last)
	h.sched.advance(ms(100))
	got := h.triggers()
	if len(got) != 1 {
		t.Fatalf("triggers = %d", len(got))
	}
	views := got[0].Message.Fragments
	if views[0].Text != "帮我看  这张" || views[1].Text != "就这张" {
		t.Fatalf("views = %+v", views)
	}
	if got[0].Message.TriggerText != "帮我看  这张\n就这张" {
		t.Fatalf("trigger text = %q", got[0].Message.TriggerText)
	}
}

func TestQuietWindowHardCapNotExtended(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 250, MaxFragments: 10})
	msgs := []*Message{
		qGroup("a", "g1", "u1", "一", true),
		qGroup("b", "g1", "u1", "二", false),
		qGroup("c", "g1", "u1", "三", false),
		qGroup("d", "g1", "u1", "四", false),
	}
	h.run(msgs[0])
	h.sched.advance(ms(80))
	h.run(msgs[1])
	h.sched.advance(ms(80))
	h.run(msgs[2])
	h.sched.advance(ms(80))
	h.run(msgs[3])
	h.sched.advance(ms(9))
	if len(h.triggers()) != 0 {
		t.Fatal("flushed before hard cap")
	}
	h.sched.advance(ms(1))
	got := h.triggers()
	if len(got) != 1 || got[0].Message != msgs[3] {
		t.Fatalf("triggers = %+v", got)
	}
	if got[0].Message.TriggerText != "一\n二\n三\n四" {
		t.Fatalf("trigger text = %q", got[0].Message.TriggerText)
	}
}

func TestQuietWindowEmptyShellLongWindow(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, EmptyShellMS: 400, MaxWaitMS: 1000, MaxFragments: 4})
	shell := qGroup("a", "g1", "u1", "<@!10000>", false)
	h.run(shell)
	h.sched.advance(ms(100))
	if len(h.triggers()) != 0 {
		t.Fatal("empty shell must wait for the long window")
	}
	h.sched.advance(ms(299))
	if len(h.triggers()) != 0 {
		t.Fatal("empty shell flushed early")
	}
	h.sched.advance(ms(1))
	if got := h.triggers(); len(got) != 1 || got[0].Message != shell {
		t.Fatalf("triggers = %+v", got)
	}
}

func TestQuietWindowEmptyShellSwitchesToShortWindow(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, EmptyShellMS: 400, MaxWaitMS: 1000, MaxFragments: 4})
	shell := qGroup("a", "g1", "u1", "", false)
	real := qGroup("b", "g1", "u1", "正事", false)
	h.run(shell)
	h.run(real)
	h.sched.advance(ms(100))
	got := h.triggers()
	if len(got) != 1 || got[0].Message != real || got[0].Message.TriggerText != "正事" {
		t.Fatalf("triggers = %+v", got)
	}
}

func TestQuietWindowMaxFragmentsFlushImmediately(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 3})
	msgs := []*Message{
		qGroup("a", "g1", "u1", "一", true),
		qGroup("b", "g1", "u1", "二", false),
		qGroup("c", "g1", "u1", "三", false),
	}
	h.run(msgs[0])
	h.run(msgs[1])
	if len(h.triggers()) != 0 {
		t.Fatal("flushed before max_fragments")
	}
	h.run(msgs[2])
	got := h.triggers()
	if len(got) != 1 || got[0].Message != msgs[2] || got[0].Message.TriggerText != "一\n二\n三" {
		t.Fatalf("triggers = %+v", got)
	}
	if h.sched.active() != 0 {
		t.Fatalf("timers left = %d", h.sched.active())
	}
	if h.q.Active(msgs[0].SessionKey, "u1") {
		t.Fatal("bucket must close after immediate flush")
	}
}

func TestQuietWindowSeparateSendersAndScopes(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 4})
	h.run(qGroup("a", "g1", "u1", "甲说", false))
	h.run(qGroup("b", "g1", "u2", "乙说", false))
	h.sched.advance(ms(100))
	if len(h.triggers()) != 2 {
		t.Fatalf("two senders must produce two batches, got %d", len(h.triggers()))
	}

	h2 := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 4})
	direct := &Message{Ev: c2cEvent("c", "u9", "私聊那句"), ReceivedAt: baseTime}
	grouped := qGroup("d", "g1", "u9", "群里那句", true)
	h2.run(direct)
	h2.run(grouped)
	h2.sched.advance(ms(100))
	if len(h2.triggers()) != 2 {
		t.Fatalf("c2c and group buckets must not mix, got %d", len(h2.triggers()))
	}
}

func TestQuietWindowHistoryAbsorbsEarlyFragments(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 4})
	a := qGroup("a", "g1", "u1", "第一片", true)
	b := qGroup("b", "g1", "u1", "第二片", false)
	c := qGroup("c", "g1", "u1", "第三片", false)
	c.History = []HistoryItem{
		{SenderID: "u1", MsgID: "pm-a", Text: "第一片"},
		{SenderID: "u1", MsgID: "pm-b", Text: "第二片"},
		{SenderID: "u2", MsgID: "older", Text: "更早的一句"},
	}
	h.run(a)
	h.run(b)
	h.run(c)
	h.sched.advance(ms(100))
	got := h.triggers()
	if len(got) != 1 {
		t.Fatalf("triggers = %d", len(got))
	}
	hist := got[0].Message.History
	if len(hist) != 1 || hist[0].MsgID != "older" {
		t.Fatalf("history = %+v, want only older", hist)
	}
}

func TestQuietWindowCloseDropsPending(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 4})
	m := qGroup("a", "g1", "u1", "还没说完", true)
	h.run(m)
	if !h.q.Active(m.SessionKey, "u1") {
		t.Fatal("bucket should be active")
	}
	h.q.Close()
	if h.q.Active(m.SessionKey, "u1") {
		t.Fatal("bucket should be cleared on Close")
	}
	h.sched.advance(10 * time.Second)
	if len(h.triggers()) != 0 {
		t.Fatalf("closed quietwindow released %d batches", len(h.triggers()))
	}
	// Messages arriving after Close are dropped, never held or released.
	if tr := h.run(qGroup("b", "g1", "u1", "关窗后", true)); tr != nil {
		t.Fatalf("message after Close must not trigger synchronously: %+v", tr)
	}
	h.sched.advance(time.Second)
	if len(h.triggers()) != 0 {
		t.Fatalf("closed quietwindow released after late message")
	}
	h.q.Close()
}

func TestQuietWindowConfigHotReload(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 0, MaxWaitMS: 1000, MaxFragments: 4})
	m1 := qGroup("a", "g1", "u1", "直通", true)
	if tr := h.run(m1); tr == nil {
		t.Fatal("disabled config must pass through")
	}
	h.setConfig(QuietWindowConfig{IdleMS: 50, MaxWaitMS: 1000, MaxFragments: 4})
	m2 := qGroup("b", "g1", "u1", "攒批", true)
	if tr := h.run(m2); tr != nil {
		t.Fatal("enabled config must hold messages")
	}
	h.sched.advance(ms(50))
	got := h.triggers()
	if len(got) != 1 || got[0].Message != m2 {
		t.Fatalf("triggers = %+v", got)
	}
}

func TestQuietWindowNilReceiverSafe(t *testing.T) {
	var q *QuietWindow
	if q.Active("s", "u") {
		t.Fatal("nil quietwindow Active = true")
	}
	q.Close()
	m := qGroup("a", "g1", "u1", "x", true)
	called := false
	if err := q.Handle(context.Background(), m, func(context.Context, *Message) error { called = true; return nil }); err != nil || !called {
		t.Fatalf("nil quietwindow Handle: err=%v called=%v", err, called)
	}
}

func TestQuietWindowWakeActiveWindowIntegration(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 4})
	wake := NewWake(WakeOptions{Active: h.q.Active})
	chain := NewChain(wake, h.q, NewFragmentMerge(), NewTrigger())
	run := func(m *Message) *Trigger {
		t.Helper()
		tr, err := chain.Run(context.Background(), m)
		if err != nil {
			t.Fatalf("chain.Run: %v", err)
		}
		return tr
	}

	first := qGroup("a", "g1", "u1", "在吗", true)
	if tr := run(first); tr != nil {
		t.Fatal("first trigger must be held by quietwindow")
	}
	followUp := qGroup("b", "g1", "u1", "还有这个", false)
	if tr := run(followUp); tr != nil {
		t.Fatal("follow-up fragment must be held by quietwindow")
	}
	// A different sender without @ is dropped by wake and never enters a bucket.
	other := qGroup("c", "g1", "u2", "路过", false)
	if tr := run(other); tr != nil {
		t.Fatal("non-triggering group message must be dropped")
	}
	if h.q.Active(other.SessionKey, "u2") {
		t.Fatal("dropped message must not open a quietwindow bucket")
	}

	h.sched.advance(ms(100))
	got := h.triggers()
	if len(got) != 1 {
		t.Fatalf("triggers = %d, want 1", len(got))
	}
	if got[0].Message.TriggerText != "在吗\n还有这个" || len(got[0].Message.Fragments) != 2 {
		t.Fatalf("merged = %q views=%+v", got[0].Message.TriggerText, got[0].Message.Fragments)
	}

	// Window closed: a follow-up without @ must require an explicit trigger again.
	if tr := run(qGroup("d", "g1", "u1", "关窗后闲聊", false)); tr != nil {
		t.Fatal("after flush a non-@ group message must be dropped by wake")
	}
	h.sched.advance(ms(1000))
	if len(h.triggers()) != 1 {
		t.Fatalf("late triggers = %d", len(h.triggers()))
	}
}

func TestQuietWindowC2CFragmentsMerge(t *testing.T) {
	h := newQuietHarness(t, QuietWindowConfig{IdleMS: 100, MaxWaitMS: 1000, MaxFragments: 4})
	wake := NewWake(WakeOptions{Active: h.q.Active})
	chain := NewChain(wake, h.q, NewFragmentMerge(), NewTrigger())
	m1 := &Message{Ev: c2cEvent("a", "u1", "你好"), ReceivedAt: baseTime}
	m2 := &Message{Ev: c2cEvent("b", "u1", "在吗"), ReceivedAt: baseTime}
	for _, m := range []*Message{m1, m2} {
		tr, err := chain.Run(context.Background(), m)
		if err != nil || tr != nil {
			t.Fatalf("c2c fragment: tr=%+v err=%v", tr, err)
		}
	}
	h.sched.advance(ms(100))
	got := h.triggers()
	if len(got) != 1 || got[0].Message.TriggerText != "你好\n在吗" {
		t.Fatalf("c2c merged = %+v", got)
	}
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestQuietWindowConfigForKey(t *testing.T) {
	sched := &fakeScheduler{}
	var mu sync.Mutex
	var released []*Trigger
	tail := NewChain(NewFragmentMerge(), NewTrigger())
	q := NewQuietWindow(QuietWindowOptions{
		ConfigForKey: func(key string) QuietWindowConfig {
			switch key {
			case "qq-main:group:g-slow":
				return QuietWindowConfig{IdleMS: 16000, MaxWaitMS: 60000, MaxFragments: 4}
			case "qq-main:group:g-fast":
				return QuietWindowConfig{IdleMS: 4000, MaxWaitMS: 20000, MaxFragments: 4}
			}
			return QuietWindowConfig{}
		},
		Tail: tail,
		Release: func(_ context.Context, tr *Trigger) {
			mu.Lock()
			released = append(released, tr)
			mu.Unlock()
		},
		Logger:    testLogger(),
		afterFunc: sched.afterFunc,
	})
	chain := NewChain(q, NewFragmentMerge(), NewTrigger())
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(released)
	}

	// Slow group: held until its 16s idle window, not the 8s default.
	m := &Message{Ev: groupEvent("cf1", "g-slow", "u1", "慢一点", true), ReceivedAt: baseTime}
	if tr, err := chain.Run(context.Background(), m); err != nil || tr != nil {
		t.Fatalf("slow run tr=%v err=%v", tr, err)
	}
	sched.advance(8 * time.Second)
	if count() != 0 {
		t.Fatalf("released after default idle window: %d", count())
	}
	sched.advance(8 * time.Second)
	if count() != 1 || released[0].Message.Ev.PeerID != "g-slow" || released[0].Message.TriggerText != "慢一点" {
		t.Fatalf("slow released = %d %+v", count(), released)
	}

	// Fast group: released after 4s.
	m2 := &Message{Ev: groupEvent("cf2", "g-fast", "u1", "快一点", true), ReceivedAt: baseTime}
	if tr, err := chain.Run(context.Background(), m2); err != nil || tr != nil {
		t.Fatalf("fast run tr=%v err=%v", tr, err)
	}
	sched.advance(4 * time.Second)
	if count() != 2 || released[1].Message.Ev.PeerID != "g-fast" {
		t.Fatalf("fast released = %d", count())
	}

	// Unknown session key falls back to disabled (passes straight through).
	m3 := &Message{Ev: groupEvent("cf3", "g-off", "u1", "直通", true), ReceivedAt: baseTime}
	tr, err := chain.Run(context.Background(), m3)
	if err != nil || tr == nil || tr.Message.Ev.PeerID != "g-off" {
		t.Fatalf("disabled run tr=%v err=%v", tr, err)
	}
	q.Close()
}
