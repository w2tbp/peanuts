package channel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSplitMarkdownBasics(t *testing.T) {
	if got := SplitMarkdown("  ", 100); got != nil {
		t.Errorf("empty text should yield nil, got %v", got)
	}
	if got := SplitMarkdown("hello", 100); len(got) != 1 || got[0] != "hello" {
		t.Errorf("short text: %v", got)
	}
}

func TestSplitMarkdownFenceBalanced(t *testing.T) {
	code := "```go\n" + strings.Repeat("fmt.Println(\"hello world\")\n", 12) + "```"
	text := "intro paragraph\n\n" + code + "\n\noutro paragraph"
	const limit = 120
	chunks := SplitMarkdown(text, limit)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	var codeChunks int
	for i, c := range chunks {
		if runeLen(c) > limit {
			t.Errorf("chunk %d exceeds limit: %d > %d", i, runeLen(c), limit)
		}
		if strings.Count(c, "```")%2 != 0 {
			t.Errorf("chunk %d has unbalanced fences:\n%s", i, c)
		}
		if strings.Contains(c, "```") {
			codeChunks++
			if !strings.HasPrefix(c, "```") || !strings.HasSuffix(c, "```") {
				t.Errorf("code chunk %d not wrapped in fences:\n%s", i, c)
			}
		}
	}
	if codeChunks < 2 {
		t.Errorf("expected code block to be split into >=2 chunks, got %d", codeChunks)
	}
	// All code lines must survive.
	var joined strings.Builder
	for _, c := range chunks {
		joined.WriteString(c)
		joined.WriteString("\n")
	}
	if !strings.Contains(joined.String(), "intro paragraph") || !strings.Contains(joined.String(), "outro paragraph") {
		t.Errorf("paragraph text lost")
	}
	if got := strings.Count(joined.String(), "fmt.Println"); got != 12 {
		t.Errorf("code lines lost: %d", got)
	}
}

func TestSplitMarkdownUnterminatedFence(t *testing.T) {
	text := "```python\n" + strings.Repeat("print(1234567890)\n", 10)
	chunks := SplitMarkdown(text, 80)
	for i, c := range chunks {
		if strings.Count(c, "```")%2 != 0 {
			t.Errorf("chunk %d unclosed:\n%s", i, c)
		}
	}
}

func TestSplitMarkdownTableRepeatsHeader(t *testing.T) {
	rows := []string{"| 1 | alpha |", "| 2 | beta |", "| 3 | gamma |", "| 4 | delta |", "| 5 | epsilon |", "| 6 | zeta |"}
	text := "| id | name |\n|---|---|\n" + strings.Join(rows, "\n")
	const limit = 60
	chunks := SplitMarkdown(text, limit)
	if len(chunks) < 2 {
		t.Fatalf("expected table split, got %d chunks: %v", len(chunks), chunks)
	}
	for i, c := range chunks {
		if runeLen(c) > limit {
			t.Errorf("chunk %d too long: %d", i, runeLen(c))
		}
		if !strings.HasPrefix(c, "| id | name |\n|---|---|") {
			t.Errorf("chunk %d lost table header:\n%s", i, c)
		}
	}
}

func TestSplitMarkdownLongParagraph(t *testing.T) {
	para := strings.Repeat("今天天气很好，我们去公园散步吧。", 30)
	const limit = 100
	chunks := SplitMarkdown(para, limit)
	if len(chunks) < 2 {
		t.Fatalf("expected splits, got %d", len(chunks))
	}
	total := 0
	for i, c := range chunks {
		if runeLen(c) > limit {
			t.Errorf("chunk %d too long: %d", i, runeLen(c))
		}
		total += runeLen(c)
	}
	if total != runeLen(para) {
		t.Errorf("chars lost: %d != %d", total, runeLen(para))
	}
}

type fakeAdapter struct {
	mu   sync.Mutex
	sent []Outbound
	fail func(Outbound) error
	hook func(Outbound)
	caps Capabilities
}

func (f *fakeAdapter) ID() string { return "fake" }
func (f *fakeAdapter) Start(ctx context.Context) error {
	<-ctx.Done()
	return nil
}
func (f *fakeAdapter) Events() <-chan Event { return nil }
func (f *fakeAdapter) Send(_ context.Context, msg Outbound) (Receipt, error) {
	f.mu.Lock()
	hook := f.hook
	fail := f.fail
	f.mu.Unlock()
	if hook != nil {
		hook(msg)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if fail != nil {
		if err := fail(msg); err != nil {
			return Receipt{}, err
		}
	}
	f.sent = append(f.sent, msg)
	return Receipt{PlatformMsgID: fmt.Sprintf("out-%d", len(f.sent)), SentAt: time.Now()}, nil
}
func (f *fakeAdapter) Capabilities() Capabilities { return f.caps }
func (f *fakeAdapter) Health() Health             { return Health{State: "connected"} }

func (f *fakeAdapter) snapshot() []Outbound {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Outbound(nil), f.sent...)
}

func newTestDispatcher(caps Capabilities, opts DispatcherOptions) (*Dispatcher, *fakeAdapter) {
	fa := &fakeAdapter{caps: caps}
	return NewDispatcher(fa, opts), fa
}

func TestDispatcherSeqAndActiveFallback(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true, MaxTextLen: 1000}, DispatcherOptions{})
	ctx := context.Background()
	scope, peer, msgID := ScopeGroup, "G1", "m1"
	d.Remember(scope, peer, ReplyRef{MsgID: msgID})

	// 1: explicit anchor -> seq 1
	ref := ReplyRef{MsgID: msgID}
	r, err := d.Send(ctx, Outbound{Scope: scope, PeerID: peer, Kind: OutKindText, Text: "one", ReplyTo: &ref})
	if err != nil || len(r) != 1 || !r[0].Passive || r[0].Seq != 1 {
		t.Fatalf("explicit reply: %+v err=%v", r, err)
	}
	// 2: no ReplyTo -> cached anchor -> seq 2
	r, err = d.Send(ctx, Outbound{Scope: scope, PeerID: peer, Kind: OutKindText, Text: "two"})
	if err != nil || !r[0].Passive || r[0].Seq != 2 {
		t.Fatalf("cached reply: %+v err=%v", r, err)
	}
	// 3..5: explicit anchor continues numbering
	for want := 3; want <= 5; want++ {
		r, err = d.Send(ctx, Outbound{Scope: scope, PeerID: peer, Kind: OutKindText, Text: "more", ReplyTo: &ref})
		if err != nil || !r[0].Passive || r[0].Seq != want {
			t.Fatalf("reply %d: %+v err=%v", want, r, err)
		}
	}
	// 6: limiter exhausted -> active push (no ReplyTo)
	r, err = d.Send(ctx, Outbound{Scope: scope, PeerID: peer, Kind: OutKindText, Text: "active", ReplyTo: &ref})
	if err != nil || r[0].Passive || r[0].Seq != 0 {
		t.Fatalf("active fallback: %+v err=%v", r, err)
	}
	sent := fa.snapshot()
	if len(sent) != 6 {
		t.Fatalf("sent %d", len(sent))
	}
	if sent[5].ReplyTo != nil {
		t.Errorf("active push must not carry ReplyTo, got %+v", sent[5].ReplyTo)
	}
	for i := 0; i < 5; i++ {
		if sent[i].ReplyTo == nil || sent[i].ReplyTo.MsgID != msgID || sent[i].ReplyTo.Seq != i+1 {
			t.Errorf("sent[%d] anchor = %+v", i, sent[i].ReplyTo)
		}
	}
}

func TestDispatcherRejectedFallsBackToNewerAnchor(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true}, DispatcherOptions{})
	fa.fail = func(m Outbound) error {
		if m.ReplyTo != nil && m.ReplyTo.MsgID == "old" {
			return fmt.Errorf("%w: expired", ErrPassiveReplyRejected)
		}
		return nil
	}
	ctx := context.Background()
	scope, peer := ScopeGroup, "G1"
	d.Remember(scope, peer, ReplyRef{MsgID: "old"})
	d.Remember(scope, peer, ReplyRef{MsgID: "new"})

	ref := ReplyRef{MsgID: "old"}
	r, err := d.Send(ctx, Outbound{Scope: scope, PeerID: peer, Kind: OutKindText, Text: "hello", ReplyTo: &ref})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !r[0].Passive || r[0].Seq != 1 {
		t.Fatalf("receipt = %+v", r[0])
	}
	sent := fa.snapshot()
	if len(sent) != 1 || sent[0].ReplyTo.MsgID != "new" || sent[0].ReplyTo.Seq != 1 {
		t.Fatalf("sent = %+v", sent)
	}
	// Old anchor is now marked failed; a subsequent cached send must use "new" seq 2.
	r, err = d.Send(ctx, Outbound{Scope: scope, PeerID: peer, Kind: OutKindText, Text: "again"})
	if err != nil || !r[0].Passive || r[0].Seq != 2 {
		t.Fatalf("second send: %+v err=%v", r, err)
	}
	sent = fa.snapshot()
	if sent[1].ReplyTo.MsgID != "new" || sent[1].ReplyTo.Seq != 2 {
		t.Errorf("second sent = %+v", sent[1].ReplyTo)
	}
}

func TestDispatcherAllRejectedFallsToActive(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true}, DispatcherOptions{})
	fa.fail = func(m Outbound) error {
		if m.ReplyTo != nil {
			return fmt.Errorf("%w: gone", ErrPassiveReplyRejected)
		}
		return nil
	}
	ctx := context.Background()
	d.Remember(ScopeC2C, "U1", ReplyRef{MsgID: "m1"})
	ref := ReplyRef{MsgID: "m1"}
	r, err := d.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindText, Text: "hi", ReplyTo: &ref})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if r[0].Passive {
		t.Errorf("expected active push, got passive %+v", r[0])
	}
	sent := fa.snapshot()
	if len(sent) != 1 || sent[0].ReplyTo != nil {
		t.Errorf("sent = %+v", sent)
	}
}

func TestDispatcherChunksShareAnchorSeq(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true, MaxTextLen: 12}, DispatcherOptions{ChunkLimit: 100})
	ctx := context.Background()
	d.Remember(ScopeC2C, "U1", ReplyRef{MsgID: "m1"})
	ref := ReplyRef{MsgID: "m1"}
	text := strings.Repeat("abcdefghij", 4) // 40 runes -> chunks of <= 12
	r, err := d.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: text, ReplyTo: &ref})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if len(r) < 3 {
		t.Fatalf("expected >=3 chunks, got %d", len(r))
	}
	for i, rec := range r {
		if !rec.Passive || rec.Seq != i+1 {
			t.Errorf("receipt[%d] = %+v", i, rec)
		}
	}
	sent := fa.snapshot()
	for i, m := range sent {
		if runeLen(m.Text) > 12 {
			t.Errorf("chunk %d too long: %d", i, runeLen(m.Text))
		}
		if m.Kind != OutKindMarkdown {
			t.Errorf("kind = %q", m.Kind)
		}
		if m.ReplyTo == nil || m.ReplyTo.MsgID != "m1" || m.ReplyTo.Seq != i+1 {
			t.Errorf("chunk %d anchor = %+v", i, m.ReplyTo)
		}
	}
}

func TestDispatcherDegradesMarkdownAndCard(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: false, Card: false}, DispatcherOptions{})
	ctx := context.Background()
	if _, err := d.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: "**hi**"}); err != nil {
		t.Fatalf("Send markdown: %v", err)
	}
	if _, err := d.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindCard, Card: &Card{Title: "T", Desc: "D"}}); err != nil {
		t.Fatalf("Send card: %v", err)
	}
	sent := fa.snapshot()
	if sent[0].Kind != OutKindText {
		t.Errorf("markdown should degrade to text, got %q", sent[0].Kind)
	}
	if sent[1].Kind != OutKindText || !strings.Contains(sent[1].Text, "T") {
		t.Errorf("card should degrade to text, got %+v", sent[1])
	}
}

func TestCardValidate(t *testing.T) {
	valid := func() *Card {
		return &Card{Title: "标题", Desc: "描述", URL: "https://example.com/a", CoverURL: "https://example.com/p.png"}
	}
	tests := []struct {
		name    string
		card    *Card
		wantErr string
	}{
		{name: "valid", card: valid()},
		{name: "uppercase scheme ok", card: &Card{Title: "T", Desc: "D", URL: "HTTPS://e.com", CoverURL: "https://c"}},
		{name: "nil card", card: nil, wantErr: "card"},
		{name: "empty title", card: &Card{Title: " ", Desc: "D", URL: "https://e", CoverURL: "https://c"}, wantErr: "title 不能为空"},
		{name: "title 50 ok", card: &Card{Title: strings.Repeat("字", 50), Desc: "D", URL: "https://e", CoverURL: "https://c"}},
		{name: "title too long", card: &Card{Title: strings.Repeat("字", 51), Desc: "D", URL: "https://e", CoverURL: "https://c"}, wantErr: "title 最多 50 字"},
		{name: "empty desc", card: &Card{Title: "T", Desc: "", URL: "https://e", CoverURL: "https://c"}, wantErr: "description 不能为空"},
		{name: "desc 200 ok", card: &Card{Title: "T", Desc: strings.Repeat("字", 200), URL: "https://e", CoverURL: "https://c"}},
		{name: "desc too long", card: &Card{Title: "T", Desc: strings.Repeat("字", 201), URL: "https://e", CoverURL: "https://c"}, wantErr: "description 最多 200 字"},
		{name: "empty url", card: &Card{Title: "T", Desc: "D", URL: " ", CoverURL: "https://c"}, wantErr: "url 不能为空"},
		{name: "http url", card: &Card{Title: "T", Desc: "D", URL: "http://e.com", CoverURL: "https://c"}, wantErr: "https://"},
		{name: "url too long", card: &Card{Title: "T", Desc: "D", URL: "https://" + strings.Repeat("a", 1020), CoverURL: "https://c"}, wantErr: "url 最多 1024 字符"},
		{name: "empty pic", card: &Card{Title: "T", Desc: "D", URL: "https://e", CoverURL: ""}, wantErr: "pic_url 不能为空"},
		{name: "http pic", card: &Card{Title: "T", Desc: "D", URL: "https://e", CoverURL: "http://c/p.png"}, wantErr: "pic_url 必须是以 https:// 开头"},
		{name: "pic too long", card: &Card{Title: "T", Desc: "D", URL: "https://e", CoverURL: "https://" + strings.Repeat("p", 1020)}, wantErr: "pic_url 最多 1024 字符"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.card.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want contains %q", err, tc.wantErr)
			}
		})
	}
}

func TestDispatcherCardPassThroughAndQuoteFirstChunk(t *testing.T) {
	ctx := context.Background()
	d, fa := newTestDispatcher(Capabilities{Markdown: true, Card: true, MaxTextLen: 12}, DispatcherOptions{ChunkLimit: 100})
	d.Remember(ScopeGroup, "G1", ReplyRef{MsgID: "m1"})

	card := &Card{Title: "T", Desc: "D", URL: "https://e", CoverURL: "https://c"}
	r, err := d.Send(ctx, Outbound{Scope: ScopeGroup, PeerID: "G1", Kind: OutKindCard, Card: card, QuoteID: "REFIDX_c"})
	if err != nil || len(r) != 1 || !r[0].Passive || r[0].Seq != 1 {
		t.Fatalf("card send = %+v err=%v", r, err)
	}
	sent := fa.snapshot()
	if sent[0].Kind != OutKindCard || sent[0].Card == nil || sent[0].Card.Title != "T" || sent[0].QuoteID != "REFIDX_c" || sent[0].ReplyTo == nil || sent[0].ReplyTo.MsgID != "m1" {
		t.Fatalf("card sent = %+v", sent[0])
	}

	// Multi-chunk text only carries QuoteID on the first chunk; seq is shared.
	text := strings.Repeat("abcdefghij", 4)
	r, err = d.Send(ctx, Outbound{Scope: ScopeGroup, PeerID: "G1", Kind: OutKindText, Text: text, QuoteID: "REFIDX_t"})
	if err != nil {
		t.Fatalf("chunked send: %v", err)
	}
	if len(r) < 3 {
		t.Fatalf("expected >=3 chunks, got %d", len(r))
	}
	sent = fa.snapshot()
	chunks := sent[1:]
	for i, m := range chunks {
		wantQuote := ""
		if i == 0 {
			wantQuote = "REFIDX_t"
		}
		if m.QuoteID != wantQuote {
			t.Errorf("chunk %d quote = %q, want %q", i, m.QuoteID, wantQuote)
		}
		if m.ReplyTo == nil || m.ReplyTo.Seq != i+2 {
			t.Errorf("chunk %d anchor = %+v", i, m.ReplyTo)
		}
	}

	// Card degradation keeps QuoteID.
	d2, fa2 := newTestDispatcher(Capabilities{Card: false}, DispatcherOptions{})
	if _, err := d2.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindCard, Card: card, QuoteID: "REFIDX_d"}); err != nil {
		t.Fatalf("degrade send: %v", err)
	}
	deg := fa2.snapshot()
	if len(deg) != 1 || deg[0].Kind != OutKindText || deg[0].QuoteID != "REFIDX_d" || !strings.Contains(deg[0].Text, "T") {
		t.Fatalf("degraded card = %+v", deg)
	}
}

func TestAnchorTTLExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cache := NewAnchorCache(time.Minute, 10*time.Minute)
	cache.now = func() time.Time { return now }
	lim := NewReplyLimiter(5, 0)
	lim.now = func() time.Time { return now }

	cache.Remember(ScopeGroup, "G", ReplyRef{MsgID: "m1"})
	if _, ok := cache.ClaimLatest(ScopeGroup, "G", lim, nil); !ok {
		t.Fatal("expected anchor before expiry")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := cache.ClaimLatest(ScopeGroup, "G", lim, nil); ok {
		t.Fatal("group anchor should expire after 5m")
	}
	// c2c TTL is longer
	cache.Remember(ScopeC2C, "U", ReplyRef{MsgID: "m2"})
	now = now.Add(9 * time.Minute)
	if _, ok := cache.ClaimLatest(ScopeC2C, "U", lim, nil); !ok {
		t.Fatal("c2c anchor should still be valid after 9m")
	}
}

func TestEventAnchorSingleUse(t *testing.T) {
	cache := NewAnchorCache(time.Minute, time.Minute)
	lim := NewReplyLimiter(5, 0)
	ref := ReplyRef{EventID: "e1"}
	cache.Remember(ScopeGroup, "G", ref)
	r, ok := cache.Claim(ScopeGroup, "G", ref, lim)
	if !ok || r.EventID != "e1" || r.Seq != 1 {
		t.Fatalf("first claim: %+v %v", r, ok)
	}
	if _, ok := cache.Claim(ScopeGroup, "G", ref, lim); ok {
		t.Errorf("event anchor must be single-use")
	}
	if _, ok := cache.ClaimLatest(ScopeGroup, "G", lim, nil); ok {
		t.Errorf("event anchor must not be reused by fallback")
	}
}

func TestReplyLimiterCooldown(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := NewReplyLimiter(2, 500*time.Millisecond)
	l.now = func() time.Time { return now }
	if !l.Acquire("k") {
		t.Fatal("first acquire")
	}
	if l.Acquire("k") {
		t.Fatal("second acquire should hit cooldown")
	}
	now = now.Add(time.Second)
	if !l.Acquire("k") {
		t.Fatal("third acquire after cooldown")
	}
	now = now.Add(time.Second)
	if l.Acquire("k") {
		t.Fatal("fourth acquire should hit max count")
	}
	if got := l.Uses("k"); got != 2 {
		t.Errorf("uses = %d", got)
	}
}

func TestDispatcherErrorPropagatesNonPassive(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true}, DispatcherOptions{})
	boom := errors.New("network down")
	fa.fail = func(m Outbound) error { return boom }
	_, err := d.Send(context.Background(), Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindText, Text: "hi"})
	if !errors.Is(err, boom) {
		t.Fatalf("want boom, got %v", err)
	}
}

func TestDispatcherKeyboardCapabilities(t *testing.T) {
	ctx := context.Background()
	kb := &Keyboard{Content: KeyboardContent{Rows: []KeyboardRow{{Buttons: []KeyboardButton{{ID: "b1"}}}}}}

	// Buttons unsupported: keyboard dropped.
	d, fa := newTestDispatcher(Capabilities{Markdown: true, Buttons: false, MaxTextLen: 1000}, DispatcherOptions{})
	if _, err := d.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: "**q**", Keyboard: kb}); err != nil {
		t.Fatalf("send markdown: %v", err)
	}
	sent := fa.snapshot()
	if len(sent) != 1 || sent[0].Kind != OutKindMarkdown || sent[0].Keyboard != nil {
		t.Fatalf("keyboard should be dropped: %+v", sent)
	}

	// Text + keyboard upgrades to markdown when supported.
	d2, fa2 := newTestDispatcher(Capabilities{Markdown: true, Buttons: true, MaxTextLen: 1000}, DispatcherOptions{})
	if _, err := d2.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindText, Text: "q", Keyboard: kb}); err != nil {
		t.Fatalf("send text+keyboard: %v", err)
	}
	sent2 := fa2.snapshot()
	if len(sent2) != 1 || sent2[0].Kind != OutKindMarkdown || sent2[0].Keyboard == nil {
		t.Fatalf("text+keyboard should become markdown: %+v", sent2)
	}

	// Multi-chunk markdown keeps the keyboard only on the last chunk.
	d3, fa3 := newTestDispatcher(Capabilities{Markdown: true, Buttons: true, MaxTextLen: 20}, DispatcherOptions{})
	if _, err := d3.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindMarkdown, Text: strings.Repeat("a", 55), Keyboard: kb}); err != nil {
		t.Fatalf("send chunked: %v", err)
	}
	sent3 := fa3.snapshot()
	if len(sent3) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(sent3))
	}
	for i, m := range sent3 {
		last := i == len(sent3)-1
		if last && m.Keyboard == nil {
			t.Errorf("last chunk missing keyboard: %+v", m)
		}
		if !last && m.Keyboard != nil {
			t.Errorf("chunk %d should not carry keyboard", i)
		}
	}

	// Text + keyboard without button support stays plain text with keyboard dropped.
	d4, fa4 := newTestDispatcher(Capabilities{Markdown: true, Buttons: false, MaxTextLen: 1000}, DispatcherOptions{})
	if _, err := d4.Send(ctx, Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindText, Text: "q", Keyboard: kb}); err != nil {
		t.Fatalf("send text: %v", err)
	}
	sent4 := fa4.snapshot()
	if len(sent4) != 1 || sent4[0].Kind != OutKindText || sent4[0].Keyboard != nil {
		t.Fatalf("text without button caps = %+v", sent4)
	}
}
