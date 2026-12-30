package interaction

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"peanuts/internal/channel"
)

type fakeSender struct {
	mu      sync.Mutex
	buttons bool
	fail    func(channel.Outbound) error
	sent    []channel.Outbound
	attempt int
	notify  chan channel.Outbound
}

func newFakeSender(buttons bool) *fakeSender {
	return &fakeSender{buttons: buttons, notify: make(chan channel.Outbound, 64)}
}

func (f *fakeSender) SupportsButtons(string) bool { return f.buttons }

func (f *fakeSender) Deliver(ctx context.Context, _ string, out channel.Outbound) error {
	f.mu.Lock()
	f.attempt++
	if f.fail != nil {
		if err := f.fail(out); err != nil {
			f.mu.Unlock()
			return err
		}
	}
	f.sent = append(f.sent, out)
	f.mu.Unlock()
	select {
	case f.notify <- out:
	default:
	}
	return nil
}

func (f *fakeSender) next(t *testing.T) channel.Outbound {
	t.Helper()
	select {
	case out := <-f.notify:
		return out
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for outbound")
		return channel.Outbound{}
	}
}

func (f *fakeSender) outbounds() []channel.Outbound {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]channel.Outbound, len(f.sent))
	copy(out, f.sent)
	return out
}

func (f *fakeSender) attempts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempt
}

func testManager(s *fakeSender, qTimeout, aTTL time.Duration) *Manager {
	m := NewManager(Options{Sender: s, QuestionTimeout: qTimeout, ApprovalTTL: aTTL})
	m.nonce = func() (string, error) { return "abcd1234", nil }
	return m
}

func buttonDataOf(t *testing.T, kb *channel.Keyboard, row, idx int) string {
	t.Helper()
	if kb == nil || row >= len(kb.Content.Rows) || idx >= len(kb.Content.Rows[row].Buttons) {
		t.Fatalf("button (%d,%d) missing in keyboard %+v", row, idx, kb)
	}
	return kb.Content.Rows[row].Buttons[idx].Action.Data
}

func questionInteractive(channelID string, scope channel.Scope, peerID, senderID, data string) channel.Event {
	return channel.Event{
		Kind:      channel.KindInteraction,
		ChannelID: channelID,
		Scope:     scope,
		PeerID:    peerID,
		SenderID:  senderID,
		Interaction: &channel.Interaction{
			ButtonData: data,
		},
	}
}

func askMessage(channelID string, scope channel.Scope, peerID, senderID, text string) channel.Event {
	return channel.Event{
		Kind:      channel.KindMessage,
		ChannelID: channelID,
		Scope:     scope,
		PeerID:    peerID,
		SenderID:  senderID,
		Text:      text,
	}
}

type askOutcome struct {
	answers []Answer
	err     error
}

func startAsk(ctx context.Context, m *Manager, req QuestionRequest) <-chan askOutcome {
	ch := make(chan askOutcome, 1)
	go func() {
		answers, err := m.Ask(ctx, req)
		ch <- askOutcome{answers: answers, err: err}
	}()
	return ch
}

func waitAsk(t *testing.T, ch <-chan askOutcome) askOutcome {
	t.Helper()
	select {
	case out := <-ch:
		return out
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Ask result")
		return askOutcome{}
	}
}

func TestAskSingleSelectButton(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	ctx := context.Background()
	req := QuestionRequest{
		ChannelID: "ch",
		Scope:     channel.ScopeC2C,
		PeerID:    "u1",
		SenderID:  "u1",
		Questions: []Question{{
			ID:       "q1",
			Header:   "口味",
			Question: "选一个",
			Options: []QuestionOption{
				{Label: "红色", Description: "热情"},
				{Label: "蓝色"},
				{Label: "绿色"},
			},
		}},
	}
	resCh := startAsk(ctx, m, req)
	out := s.next(t)
	if out.Kind != channel.OutKindMarkdown {
		t.Fatalf("kind = %q, want markdown", out.Kind)
	}
	if !strings.Contains(out.Text, "**口味**") || !strings.Contains(out.Text, "1. 红色 · 热情") || !strings.Contains(out.Text, "点击下方按钮") {
		t.Fatalf("question text = %q", out.Text)
	}
	kb := out.Keyboard
	if kb == nil || len(kb.Content.Rows) != 2 {
		t.Fatalf("keyboard rows = %+v, want 2 rows", kb)
	}
	if len(kb.Content.Rows[0].Buttons) != 2 || len(kb.Content.Rows[1].Buttons) != 1 {
		t.Fatalf("keyboard row sizes = %d,%d", len(kb.Content.Rows[0].Buttons), len(kb.Content.Rows[1].Buttons))
	}
	btn := kb.Content.Rows[0].Buttons[0]
	if btn.GroupID != "q-q1" || btn.RenderData.Style != 1 || btn.Action.Type != 1 || btn.Action.Permission.Type != 2 || btn.Action.ClickLimit != 1 {
		t.Fatalf("button fields = %+v", btn)
	}
	if !strings.Contains(btn.ID, "q-q1-opt-0") {
		t.Fatalf("button id = %q", btn.ID)
	}

	ev := questionInteractive("ch", channel.ScopeC2C, "u1", "u1", buttonDataOf(t, kb, 0, 1))
	if !m.HandleInteraction(ev, false) {
		t.Fatal("expected click to resolve question")
	}
	res := waitAsk(t, resCh)
	if res.err != nil {
		t.Fatalf("Ask err = %v", res.err)
	}
	if len(res.answers) != 1 || res.answers[0].ID != "q1" || len(res.answers[0].Selected) != 1 || res.answers[0].Selected[0] != "蓝色" {
		t.Fatalf("answers = %+v", res.answers)
	}
	if len(s.outbounds()) != 1 {
		t.Fatalf("unexpected extra outbounds: %+v", s.outbounds())
	}
	// Duplicate click after resolution is ignored.
	if m.HandleInteraction(ev, false) {
		t.Fatal("duplicate click should be ignored")
	}
}

func TestQuestionKeyboardLayoutAndLabels(t *testing.T) {
	q := Question{
		ID:       "q9",
		Question: "pick",
		Options: []QuestionOption{
			{Label: "一二三四五六七八九十十一"},
			{Label: "B"},
			{Label: "C"},
			{Label: "D"},
			{Label: "E"},
		},
	}
	kb := buildQuestionKeyboard(q)
	if kb == nil || len(kb.Content.Rows) != 3 {
		t.Fatalf("rows = %+v, want 3", kb)
	}
	label := kb.Content.Rows[0].Buttons[0].RenderData.Label
	if utf8.RuneCountInString(label) != buttonLabelMax || !strings.HasSuffix(label, "…") {
		t.Fatalf("label = %q (runes=%d)", label, utf8.RuneCountInString(label))
	}
	data := kb.Content.Rows[1].Buttons[1].Action.Data
	bd, ok := decodeButtonData(data)
	if !ok || bd.T != "question" || bd.Q != "q9" || bd.I == nil || *bd.I != 3 {
		t.Fatalf("decoded button data = %+v ok=%v (raw=%s)", bd, ok, data)
	}
	multi := q
	multi.MultiSelect = true
	if got := buildQuestionKeyboard(multi); got != nil {
		t.Fatalf("multi-select keyboard = %+v, want nil", got)
	}
}

func TestDecodeButtonDataRejectsBadPayloads(t *testing.T) {
	for _, raw := range []string{"", "  ", "not-json", "{}", `{"t":"other"}`, `{"t":123}`} {
		if _, ok := decodeButtonData(raw); ok {
			t.Errorf("decodeButtonData(%q) accepted, want reject", raw)
		}
	}
	if _, ok := decodeButtonData(`{"t":"approval","d":"allow","n":"x"}`); !ok {
		t.Error("valid approval payload rejected")
	}
}

func TestAskMultiQuestionProgressionAndStaleButton(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	req := QuestionRequest{
		ChannelID: "ch",
		Scope:     channel.ScopeGroup,
		PeerID:    "g1",
		SenderID:  "member1",
		Questions: []Question{
			{ID: "q1", Question: "第一题", Options: []QuestionOption{{Label: "A"}, {Label: "B"}}},
			{ID: "q2", Question: "第二题", Options: []QuestionOption{{Label: "X"}, {Label: "Y"}}},
		},
	}
	resCh := startAsk(context.Background(), m, req)
	out1 := s.next(t)
	if out1.Keyboard == nil || !strings.Contains(out1.Text, "第一题") {
		t.Fatalf("out1 = %+v", out1)
	}
	oldData := buttonDataOf(t, out1.Keyboard, 0, 0)
	if !m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "member2", oldData), false) {
		t.Fatal("q1 click should resolve")
	}
	out2 := s.next(t)
	if out2.Keyboard == nil || !strings.Contains(out2.Text, "第二题") {
		t.Fatalf("out2 = %+v", out2)
	}
	// Stale button from q1 must be ignored while q2 is active.
	if m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "member1", oldData), false) {
		t.Fatal("stale q1 button should be ignored")
	}
	newData := buttonDataOf(t, out2.Keyboard, 0, 1)
	if !m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "member1", newData), false) {
		t.Fatal("q2 click should resolve")
	}
	res := waitAsk(t, resCh)
	if res.err != nil {
		t.Fatalf("Ask err = %v", res.err)
	}
	if len(res.answers) != 2 || res.answers[0].Selected[0] != "A" || res.answers[1].Selected[0] != "Y" {
		t.Fatalf("answers = %+v", res.answers)
	}
}

func TestParseAnswer(t *testing.T) {
	q := Question{ID: "q1", Options: []QuestionOption{{Label: "Red"}, {Label: "Blue"}, {Label: "Green"}}}
	multi := q
	multi.MultiSelect = true
	cases := []struct {
		name     string
		q        Question
		text     string
		selected []string
		custom   string
	}{
		{"single first index", q, "2,3", []string{"Blue"}, ""},
		{"single separators", q, "１", nil, "１"}, // full-width digit is custom text
		{"single punctuation", q, " 3. ", []string{"Green"}, ""},
		{"multi indices", multi, "1,3、1", []string{"Red", "Green"}, ""},
		{"multi invalid skipped", multi, "2,9", []string{"Blue"}, ""},
		{"label casefold", q, "  blue ", []string{"Blue"}, ""},
		{"custom text", q, "都要", nil, "都要"},
		{"no options custom", Question{ID: "q1"}, "随便", nil, "随便"},
		{"out of range custom", q, "9", nil, "9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseAnswer(tc.q, tc.text)
			if strings.Join(got.Selected, ",") != strings.Join(tc.selected, ",") || got.Custom != tc.custom {
				t.Fatalf("parseAnswer(%q) = %+v, want selected=%v custom=%q", tc.text, got, tc.selected, tc.custom)
			}
		})
	}
}

func TestAskTextInterception(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	resCh := startAsk(context.Background(), m, QuestionRequest{
		ChannelID: "ch", Scope: channel.ScopeC2C, PeerID: "u1", SenderID: "u1",
		Questions: []Question{{
			ID: "q1", Question: "多选", MultiSelect: true,
			Options: []QuestionOption{{Label: "A"}, {Label: "B"}, {Label: "C"}},
		}},
	})
	out := s.next(t)
	if out.Keyboard != nil {
		t.Fatalf("multi-select should not send keyboard: %+v", out.Keyboard)
	}
	if !strings.Contains(out.Text, "可多选") || !strings.Contains(out.Text, "1,3") {
		t.Fatalf("multi-select text = %q", out.Text)
	}
	// Slash commands, empty text and attachment-only events are not consumed.
	if m.HandleText(askMessage("ch", channel.ScopeC2C, "u1", "u1", "/stop")) {
		t.Fatal("/stop should not be consumed")
	}
	if m.HandleText(askMessage("ch", channel.ScopeC2C, "u1", "u1", "   ")) {
		t.Fatal("empty text should not be consumed")
	}
	att := askMessage("ch", channel.ScopeC2C, "u1", "u1", "")
	att.Attachments = []channel.Attachment{{Kind: "image", URL: "http://x"}}
	if m.HandleText(att) {
		t.Fatal("attachment-only message should not be consumed")
	}
	if m.HandleText(askMessage("ch", channel.ScopeC2C, "other", "u1", "1")) {
		t.Fatal("other peer should not consume")
	}
	if !m.HandleText(askMessage("ch", channel.ScopeC2C, "u1", "u1", "1,3")) {
		t.Fatal("answer text should be consumed")
	}
	res := waitAsk(t, resCh)
	if res.err != nil || len(res.answers) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if got := strings.Join(res.answers[0].Selected, ","); got != "A,C" {
		t.Fatalf("selected = %q, want A,C", got)
	}
}

func TestAskKeyboardFailureFallsBackToText(t *testing.T) {
	s := newFakeSender(true)
	failed := false
	s.fail = func(out channel.Outbound) error {
		if out.Keyboard != nil && !failed {
			failed = true
			return errors.New("keyboard rejected")
		}
		return nil
	}
	m := testManager(s, time.Second, time.Second)
	resCh := startAsk(context.Background(), m, QuestionRequest{
		ChannelID: "ch", Scope: channel.ScopeC2C, PeerID: "u1", SenderID: "u1",
		Questions: []Question{{
			ID: "q1", Question: "选", Options: []QuestionOption{{Label: "A"}, {Label: "B"}},
		}},
	})
	out := s.next(t)
	if out.Keyboard != nil {
		t.Fatalf("fallback outbound should not carry keyboard: %+v", out.Keyboard)
	}
	if !strings.Contains(out.Text, "回复编号选择") || strings.Contains(out.Text, "点击下方按钮") {
		t.Fatalf("fallback text = %q", out.Text)
	}
	if !m.HandleText(askMessage("ch", channel.ScopeC2C, "u1", "u1", "2")) {
		t.Fatal("text answer should be consumed after fallback")
	}
	res := waitAsk(t, resCh)
	if res.err != nil || len(res.answers) != 1 || res.answers[0].Selected[0] != "B" {
		t.Fatalf("result = %+v", res)
	}
	if len(s.outbounds()) != 1 || s.attempts() != 2 {
		t.Fatalf("outbounds=%d attempts=%d, want 1/2", len(s.outbounds()), s.attempts())
	}
}

func TestAskNoButtonsChannelSendsPlainText(t *testing.T) {
	s := newFakeSender(false)
	m := testManager(s, time.Second, time.Second)
	resCh := startAsk(context.Background(), m, QuestionRequest{
		ChannelID: "ch", Scope: channel.ScopeC2C, PeerID: "u1", SenderID: "u1",
		Questions: []Question{{ID: "q1", Question: "选", Options: []QuestionOption{{Label: "A"}}}},
	})
	out := s.next(t)
	if out.Keyboard != nil || strings.Contains(out.Text, "点击下方按钮") {
		t.Fatalf("no-button channel outbound = %+v", out)
	}
	if !m.HandleText(askMessage("ch", channel.ScopeC2C, "u1", "u1", "a")) {
		t.Fatal("label answer should be consumed")
	}
	if res := waitAsk(t, resCh); res.err != nil || res.answers[0].Selected[0] != "A" {
		t.Fatalf("result = %+v", res)
	}
}

func TestAskSendFailureUnavailable(t *testing.T) {
	s := newFakeSender(true)
	s.fail = func(channel.Outbound) error { return errors.New("boom") }
	m := testManager(s, time.Second, time.Second)
	_, err := m.Ask(context.Background(), QuestionRequest{
		ChannelID: "ch", Scope: channel.ScopeC2C, PeerID: "u1",
		Questions: []Question{{ID: "q1", Question: "在吗"}},
	})
	if !errors.Is(err, ErrQuestionUnavailable) {
		t.Fatalf("err = %v, want ErrQuestionUnavailable", err)
	}
	if s.attempts() != 1 {
		t.Fatalf("attempts = %d, want 1 (free-text question has no keyboard fallback)", s.attempts())
	}
}

func TestAskTimeoutSendsNoticeAndClearsPending(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, 40*time.Millisecond, time.Second)
	resCh := startAsk(context.Background(), m, QuestionRequest{
		ChannelID: "ch", Scope: channel.ScopeC2C, PeerID: "u1", SenderID: "u1",
		Questions: []Question{{ID: "q1", Question: "在吗"}},
	})
	_ = s.next(t)
	res := waitAsk(t, resCh)
	if !errors.Is(res.err, ErrAskTimeout) {
		t.Fatalf("err = %v, want ErrAskTimeout", res.err)
	}
	notice := s.next(t)
	if !strings.Contains(notice.Text, "提问已超时") {
		t.Fatalf("notice = %q", notice.Text)
	}
	if m.HandleText(askMessage("ch", channel.ScopeC2C, "u1", "u1", "在")) {
		t.Fatal("pending should be cleared after timeout")
	}
}

func TestAskCancel(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	resCh := startAsk(ctx, m, QuestionRequest{
		ChannelID: "ch", Scope: channel.ScopeC2C, PeerID: "u1",
		Questions: []Question{{ID: "q1", Question: "在吗"}},
	})
	_ = s.next(t)
	cancel()
	res := waitAsk(t, resCh)
	if !errors.Is(res.err, ErrAskCancelled) {
		t.Fatalf("err = %v, want ErrAskCancelled", res.err)
	}
	if m.HandleText(askMessage("ch", channel.ScopeC2C, "u1", "u1", "在")) {
		t.Fatal("pending should be cleared after cancel")
	}
}

func TestAskSuperseded(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	base := QuestionRequest{
		ChannelID: "ch", Scope: channel.ScopeC2C, PeerID: "u1",
		Questions: []Question{{ID: "q1", Question: "问1"}},
	}
	res1 := startAsk(context.Background(), m, base)
	_ = s.next(t)
	base.Questions = []Question{{ID: "q1", Question: "问2"}}
	res2 := startAsk(context.Background(), m, base)
	_ = s.next(t)
	if r := waitAsk(t, res1); !errors.Is(r.err, ErrSuperseded) {
		t.Fatalf("first err = %v, want ErrSuperseded", r.err)
	}
	if !m.HandleText(askMessage("ch", channel.ScopeC2C, "u1", "u1", "答2")) {
		t.Fatal("second ask should accept answer")
	}
	r2 := waitAsk(t, res2)
	if r2.err != nil || r2.answers[0].Custom != "答2" {
		t.Fatalf("second result = %+v", r2)
	}
}

func TestAskEmptyAndInvalidRequests(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	if _, err := m.Ask(context.Background(), QuestionRequest{ChannelID: "ch", PeerID: "u1"}); !errors.Is(err, ErrQuestionUnavailable) {
		t.Fatalf("empty questions err = %v", err)
	}
	if _, err := m.Ask(context.Background(), QuestionRequest{ChannelID: "", PeerID: "u1", Questions: []Question{{Question: "x"}}}); !errors.Is(err, ErrQuestionUnavailable) {
		t.Fatalf("empty channel err = %v", err)
	}
	if _, err := NewManager(Options{}).Ask(context.Background(), QuestionRequest{ChannelID: "ch", PeerID: "u1", Questions: []Question{{Question: "x"}}}); !errors.Is(err, ErrQuestionUnavailable) {
		t.Fatalf("nil sender err = %v", err)
	}
}

func startApprove(ctx context.Context, m *Manager, req ApprovalRequest) <-chan struct {
	outcome ApprovalOutcome
	err     error
} {
	ch := make(chan struct {
		outcome ApprovalOutcome
		err     error
	}, 1)
	go func() {
		outcome, err := m.Approve(ctx, req)
		ch <- struct {
			outcome ApprovalOutcome
			err     error
		}{outcome, err}
	}()
	return ch
}

func waitApprove(t *testing.T, ch <-chan struct {
	outcome ApprovalOutcome
	err     error
}) (ApprovalOutcome, error) {
	t.Helper()
	select {
	case r := <-ch:
		return r.outcome, r.err
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Approve result")
		return "", nil
	}
}

func approvalRequest() ApprovalRequest {
	return ApprovalRequest{
		ChannelID: "ch",
		Scope:     channel.ScopeGroup,
		PeerID:    "g1",
		SenderID:  "owner1",
		Tool:      "shell",
		Command:   strings.Repeat("x", 600),
		Reason:    "清理临时文件",
	}
}

func TestApprovalAllowOwnerOneShotAndClipping(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, 5*time.Second)
	resCh := startApprove(context.Background(), m, approvalRequest())
	out := s.next(t)
	if out.Kind != channel.OutKindMarkdown || out.Keyboard == nil {
		t.Fatalf("approval outbound = %+v", out)
	}
	if !strings.Contains(out.Text, "执行审批") || !strings.Contains(out.Text, "shell") || !strings.Contains(out.Text, "清理临时文件") {
		t.Fatalf("approval text missing fields: %q", out.Text)
	}
	if strings.Contains(out.Text, strings.Repeat("x", 501)) || !strings.Contains(out.Text, strings.Repeat("x", 500)+"…") {
		t.Fatalf("command was not clipped at 500 runes: %q", out.Text)
	}
	row := out.Keyboard.Content.Rows[0].Buttons
	if len(row) != 2 || row[0].RenderData.Label != "✅ 允许一次" || row[1].RenderData.Label != "❌ 拒绝" {
		t.Fatalf("approval buttons = %+v", row)
	}
	allow := buttonDataOf(t, out.Keyboard, 0, 0)
	deny := buttonDataOf(t, out.Keyboard, 0, 1)
	bd, _ := decodeButtonData(allow)
	if bd.T != "approval" || bd.N != "abcd1234" || bd.D != "allow" {
		t.Fatalf("allow payload = %+v", bd)
	}
	if row[0].GroupID != "approval" || row[1].GroupID != "approval" {
		t.Fatalf("approval group ids = %q/%q", row[0].GroupID, row[1].GroupID)
	}

	// Non-owner click with the right nonce is ignored and leaves the prompt pending.
	if m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "member2", allow), false) {
		t.Fatal("non-owner approval click should be ignored")
	}
	// Wrong nonce from the owner is ignored too.
	wrongNonce := strings.Replace(allow, "abcd1234", "deadbeef", 1)
	if m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "owner1", wrongNonce), true) {
		t.Fatal("wrong-nonce click should be ignored")
	}
	// Text is ignored while approval is pending, but slash commands still flow.
	if !m.HandleText(askMessage("ch", channel.ScopeGroup, "g1", "owner1", "hello")) {
		t.Fatal("plain text should be consumed/ignored during approval")
	}
	if m.HandleText(askMessage("ch", channel.ScopeGroup, "g1", "owner1", "/stop")) {
		t.Fatal("/stop must not be consumed during approval")
	}
	// Owner allow resolves one-shot.
	if !m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "owner1", allow), true) {
		t.Fatal("owner allow click should resolve")
	}
	outcome, err := waitApprove(t, resCh)
	if err != nil || outcome != ApprovalAllowed {
		t.Fatalf("outcome=%q err=%v, want allowed-once", outcome, err)
	}
	if m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "owner1", allow), true) {
		t.Fatal("second click after resolution should be ignored")
	}
	if m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "owner1", deny), true) {
		t.Fatal("deny click after resolution should be ignored")
	}
	if len(s.outbounds()) != 1 {
		t.Fatalf("unexpected extra outbounds: %+v", s.outbounds())
	}
}

func TestApprovalDeny(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	resCh := startApprove(context.Background(), m, approvalRequest())
	out := s.next(t)
	deny := buttonDataOf(t, out.Keyboard, 0, 1)
	if !m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "owner1", deny), true) {
		t.Fatal("deny click should resolve")
	}
	outcome, err := waitApprove(t, resCh)
	if err != nil || outcome != ApprovalRejected {
		t.Fatalf("outcome=%q err=%v, want rejected", outcome, err)
	}
}

func TestApprovalFailClosed(t *testing.T) {
	// Buttons unsupported: no message sent, outcome unavailable.
	s := newFakeSender(false)
	m := testManager(s, time.Second, time.Second)
	outcome, err := m.Approve(context.Background(), approvalRequest())
	if err != nil || outcome != ApprovalUnavailable {
		t.Fatalf("unsupported outcome=%q err=%v, want unavailable", outcome, err)
	}
	if s.attempts() != 0 {
		t.Fatalf("unsupported attempts = %d, want 0", s.attempts())
	}

	// Send failure: no text fallback, outcome unavailable.
	s2 := newFakeSender(true)
	s2.fail = func(channel.Outbound) error { return errors.New("send failed") }
	m2 := testManager(s2, time.Second, time.Second)
	outcome, err = m2.Approve(context.Background(), approvalRequest())
	if err != nil || outcome != ApprovalUnavailable {
		t.Fatalf("send failure outcome=%q err=%v, want unavailable", outcome, err)
	}
	if s2.attempts() != 1 || len(s2.outbounds()) != 0 {
		t.Fatalf("send failure attempts=%d outbounds=%d, want 1/0", s2.attempts(), len(s2.outbounds()))
	}
	if m2.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "owner1", `{"t":"approval","d":"allow","n":"abcd1234"}`), true) {
		t.Fatal("pending should be cleared after send failure")
	}
}

func TestApprovalEmptyToolAndNilSender(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	req := approvalRequest()
	req.Tool = "  "
	outcome, err := m.Approve(context.Background(), req)
	if outcome != ApprovalUnavailable || err == nil {
		t.Fatalf("empty tool outcome=%q err=%v, want unavailable+error", outcome, err)
	}
	if _, err := NewManager(Options{}).Approve(context.Background(), approvalRequest()); err != nil {
		t.Fatalf("nil sender err = %v", err)
	}
}

func TestApprovalTimeoutNoticeAndClearsNonce(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, 40*time.Millisecond)
	resCh := startApprove(context.Background(), m, approvalRequest())
	out := s.next(t)
	allow := buttonDataOf(t, out.Keyboard, 0, 0)
	outcome, err := waitApprove(t, resCh)
	if err != nil || outcome != ApprovalTimeout {
		t.Fatalf("outcome=%q err=%v, want timeout", outcome, err)
	}
	notice := s.next(t)
	if !strings.Contains(notice.Text, "审批请求已超时") {
		t.Fatalf("timeout notice = %q", notice.Text)
	}
	if m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "owner1", allow), true) {
		t.Fatal("old approval button should be ignored after timeout")
	}
}

func TestApprovalCancelAndSuperseded(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	resCh := startApprove(ctx, m, approvalRequest())
	_ = s.next(t)
	cancel()
	if outcome, err := waitApprove(t, resCh); err != nil || outcome != ApprovalCancelled {
		t.Fatalf("cancel outcome=%q err=%v, want cancelled", outcome, err)
	}

	// A newer approval in the same conversation cancels the previous one.
	first := startApprove(context.Background(), m, approvalRequest())
	_ = s.next(t)
	second := startApprove(context.Background(), m, approvalRequest())
	out2 := s.next(t)
	if outcome, err := waitApprove(t, first); err != nil || outcome != ApprovalCancelled {
		t.Fatalf("superseded outcome=%q err=%v, want cancelled", outcome, err)
	}
	deny := buttonDataOf(t, out2.Keyboard, 0, 1)
	if !m.HandleInteraction(questionInteractive("ch", channel.ScopeGroup, "g1", "owner1", deny), true) {
		t.Fatal("new approval should still resolve")
	}
	if outcome, err := waitApprove(t, second); err != nil || outcome != ApprovalRejected {
		t.Fatalf("second outcome=%q err=%v, want rejected", outcome, err)
	}
}

func TestApprovalNonceGeneratorFailure(t *testing.T) {
	s := newFakeSender(true)
	m := testManager(s, time.Second, time.Second)
	m.nonce = func() (string, error) { return "", errors.New("no entropy") }
	outcome, err := m.Approve(context.Background(), approvalRequest())
	if err != nil || outcome != ApprovalUnavailable {
		t.Fatalf("outcome=%q err=%v, want unavailable", outcome, err)
	}
	if s.attempts() != 0 {
		t.Fatalf("attempts = %d, want 0", s.attempts())
	}
}

func TestRandomNonce(t *testing.T) {
	n1, err := randomNonce()
	if err != nil {
		t.Fatal(err)
	}
	n2, err := randomNonce()
	if err != nil {
		t.Fatal(err)
	}
	if len(n1) != 8 || len(n2) != 8 || n1 == n2 {
		t.Fatalf("nonces = %q, %q", n1, n2)
	}
}

func TestManagerSupportsButtons(t *testing.T) {
	if NewManager(Options{}).SupportsButtons("ch") {
		t.Fatal("nil sender should not support buttons")
	}
	if !testManager(newFakeSender(true), time.Second, time.Second).SupportsButtons("ch") {
		t.Fatal("buttons sender should support buttons")
	}
}
