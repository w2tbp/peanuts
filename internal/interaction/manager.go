package interaction

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"peanuts/internal/channel"
)

type pendingKind int

const (
	kindQuestion pendingKind = iota + 1
	kindApproval
)

type pendingResult struct {
	answers []Answer
	outcome ApprovalOutcome
	err     error
}

// pending is one in-flight prompt keyed by conversation. It resolves at most
// once; the buffered channel lets timeout/cancel/click race without blocking.
type pending struct {
	kind pendingKind
	ch   chan pendingResult

	questions []Question
	current   *Question
	answered  bool

	nonce string
}

func (p *pending) resolve(res pendingResult) {
	select {
	case p.ch <- res:
	default:
	}
}

// Manager tracks pending questions and approvals, routes inbound button
// callbacks and text answers, and enforces one-shot/timeout semantics.
type Manager struct {
	sender          Sender
	questionTimeout time.Duration
	approvalTTL     time.Duration
	log             *slog.Logger

	mu      sync.Mutex
	pending map[string]*pending
	nonce   func() (string, error)
}

func NewManager(opts Options) *Manager {
	if opts.QuestionTimeout <= 0 {
		opts.QuestionTimeout = DefaultQuestionTimeout
	}
	if opts.ApprovalTTL <= 0 {
		opts.ApprovalTTL = DefaultApprovalTTL
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Manager{
		sender:          opts.Sender,
		questionTimeout: opts.QuestionTimeout,
		approvalTTL:     opts.ApprovalTTL,
		log:             log,
		pending:         make(map[string]*pending),
		nonce:           randomNonce,
	}
}

func promptKey(channelID string, scope channel.Scope, peerID string) string {
	return string(scope) + ":" + peerID + "@" + channelID
}

func (m *Manager) install(key string, p *pending) {
	m.mu.Lock()
	old := m.pending[key]
	m.pending[key] = p
	m.mu.Unlock()
	if old != nil {
		old.resolve(pendingResult{err: ErrSuperseded})
	}
}

func (m *Manager) remove(key string, p *pending) {
	m.mu.Lock()
	if m.pending[key] == p {
		delete(m.pending, key)
	}
	m.mu.Unlock()
}

func (m *Manager) SupportsButtons(channelID string) bool {
	return m.sender != nil && m.sender.SupportsButtons(channelID)
}

// Ask sends each question in order and waits for an answer before moving on.
// Single-select questions with options render inline buttons; keyboard send
// failure falls back to plain numbered text.
func (m *Manager) Ask(ctx context.Context, req QuestionRequest) ([]Answer, error) {
	if m.sender == nil || strings.TrimSpace(req.ChannelID) == "" || strings.TrimSpace(req.PeerID) == "" || len(req.Questions) == 0 {
		return nil, ErrQuestionUnavailable
	}
	qs := make([]Question, len(req.Questions))
	copy(qs, req.Questions)
	for i := range qs {
		if strings.TrimSpace(qs[i].ID) == "" {
			qs[i].ID = "q" + strconv.Itoa(i+1)
		}
	}

	key := promptKey(req.ChannelID, req.Scope, req.PeerID)
	p := &pending{kind: kindQuestion, ch: make(chan pendingResult, 1), questions: qs}
	m.install(key, p)
	defer m.remove(key, p)

	answers := make([]Answer, 0, len(qs))
	for i := range qs {
		q := qs[i]
		m.mu.Lock()
		cur := q
		p.current = &cur
		p.answered = false
		m.mu.Unlock()

		if err := m.sendQuestion(ctx, req, q); err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("%w: %v", ErrAskCancelled, ctx.Err())
			}
			return nil, err
		}

		timer := time.NewTimer(m.questionTimeout)
		select {
		case res := <-p.ch:
			timer.Stop()
			if res.err != nil {
				return nil, res.err
			}
			if len(res.answers) > 0 {
				answers = append(answers, res.answers[0])
			}
		case <-timer.C:
			m.remove(key, p)
			m.notify(ctx, req.ChannelID, req.Scope, req.PeerID, "⚠️ 提问已超时，未收到回答。")
			return nil, ErrAskTimeout
		case <-ctx.Done():
			timer.Stop()
			m.remove(key, p)
			return nil, fmt.Errorf("%w: %v", ErrAskCancelled, ctx.Err())
		}
	}
	return answers, nil
}

func (m *Manager) sendQuestion(ctx context.Context, req QuestionRequest, q Question) error {
	kb := buildQuestionKeyboard(q)
	if kb != nil && m.sender.SupportsButtons(req.ChannelID) {
		out := channel.Outbound{
			Scope:    req.Scope,
			PeerID:   req.PeerID,
			Kind:     channel.OutKindMarkdown,
			Text:     formatQuestion(q, true),
			Keyboard: kb,
		}
		if err := m.sender.Deliver(ctx, req.ChannelID, out); err == nil {
			return nil
		} else {
			m.log.Warn("question keyboard send failed, falling back to text", "qid", q.ID, "err", err)
			if ctx.Err() != nil {
				return ErrQuestionUnavailable
			}
		}
	}
	out := channel.Outbound{
		Scope:  req.Scope,
		PeerID: req.PeerID,
		Kind:   channel.OutKindMarkdown,
		Text:   formatQuestion(q, false),
	}
	if err := m.sender.Deliver(ctx, req.ChannelID, out); err != nil {
		return ErrQuestionUnavailable
	}
	return nil
}

// HandleText consumes a pending question's free-text answer. Returns true
// when the event was consumed (answered, or ignored while an approval is
// pending). Slash commands and empty text are never consumed so /stop can
// still cancel a blocked turn through the command pipeline.
func (m *Manager) HandleText(ev channel.Event) bool {
	if ev.Kind != channel.KindMessage {
		return false
	}
	text := strings.TrimSpace(ev.Text)
	if text == "" || strings.HasPrefix(text, "/") {
		return false
	}
	key := promptKey(ev.ChannelID, ev.Scope, ev.PeerID)

	m.mu.Lock()
	p := m.pending[key]
	if p == nil {
		m.mu.Unlock()
		return false
	}
	if p.kind == kindApproval {
		m.mu.Unlock()
		return true
	}
	if p.kind != kindQuestion || p.current == nil || p.answered {
		m.mu.Unlock()
		return false
	}
	q := *p.current
	p.answered = true
	m.mu.Unlock()

	ans := parseAnswer(q, text)
	p.resolve(pendingResult{answers: []Answer{ans}})
	return true
}

// HandleInteraction consumes a question button click or owner approval click.
// Stale question buttons, wrong approval nonces and non-owner approval clicks
// are ignored without clearing the pending prompt.
func (m *Manager) HandleInteraction(ev channel.Event, isOwner bool) bool {
	if ev.Kind != channel.KindInteraction || ev.Interaction == nil {
		return false
	}
	bd, ok := decodeButtonData(ev.Interaction.ButtonData)
	if !ok {
		return false
	}
	key := promptKey(ev.ChannelID, ev.Scope, ev.PeerID)

	m.mu.Lock()
	p := m.pending[key]
	if p == nil {
		m.mu.Unlock()
		return false
	}
	switch bd.T {
	case "question":
		if p.kind != kindQuestion || p.current == nil || p.answered || bd.Q == "" || bd.Q != p.current.ID || bd.I == nil {
			m.mu.Unlock()
			return false
		}
		q := *p.current
		idx := *bd.I
		if q.MultiSelect || idx < 0 || idx >= len(q.Options) {
			m.mu.Unlock()
			return false
		}
		p.answered = true
		m.mu.Unlock()
		p.resolve(pendingResult{answers: []Answer{{ID: q.ID, Selected: []string{q.Options[idx].Label}}}})
		return true

	case "approval":
		if p.kind != kindApproval || p.nonce == "" || bd.N != p.nonce {
			m.mu.Unlock()
			return false
		}
		if !isOwner {
			m.mu.Unlock()
			m.log.Warn("non-owner approval click ignored", "channel", ev.ChannelID, "sender", ev.SenderID)
			return false
		}
		if bd.D != "allow" && bd.D != "deny" {
			m.mu.Unlock()
			return false
		}
		delete(m.pending, key)
		m.mu.Unlock()
		outcome := ApprovalRejected
		if bd.D == "allow" {
			outcome = ApprovalAllowed
		}
		p.resolve(pendingResult{outcome: outcome})
		return true
	}
	m.mu.Unlock()
	return false
}

// Approve posts a one-shot owner approval card and waits for a button click.
// Unsupported channels or send failures are fail-closed: the outcome is
// ApprovalUnavailable and no text fallback is sent.
func (m *Manager) Approve(ctx context.Context, req ApprovalRequest) (ApprovalOutcome, error) {
	if strings.TrimSpace(req.Tool) == "" {
		return ApprovalUnavailable, errors.New("interaction: approval tool is required")
	}
	if m.sender == nil || strings.TrimSpace(req.ChannelID) == "" || strings.TrimSpace(req.PeerID) == "" {
		return ApprovalUnavailable, nil
	}
	if !m.sender.SupportsButtons(req.ChannelID) {
		return ApprovalUnavailable, nil
	}
	nonceFn := m.nonce
	if nonceFn == nil {
		nonceFn = randomNonce
	}
	nonce, err := nonceFn()
	if err != nil || nonce == "" {
		m.log.Warn("approval nonce generation failed", "err", err)
		return ApprovalUnavailable, nil
	}

	key := promptKey(req.ChannelID, req.Scope, req.PeerID)
	p := &pending{kind: kindApproval, ch: make(chan pendingResult, 1), nonce: nonce}
	m.install(key, p)
	defer m.remove(key, p)

	out := channel.Outbound{
		Scope:    req.Scope,
		PeerID:   req.PeerID,
		Kind:     channel.OutKindMarkdown,
		Text:     formatApproval(req),
		Keyboard: buildApprovalKeyboard(nonce),
	}
	if err := m.sender.Deliver(ctx, req.ChannelID, out); err != nil {
		m.remove(key, p)
		if ctx.Err() != nil {
			return ApprovalCancelled, nil
		}
		m.log.Warn("approval card send failed", "tool", req.Tool, "err", err)
		return ApprovalUnavailable, nil
	}

	timer := time.NewTimer(m.approvalTTL)
	defer timer.Stop()
	select {
	case res := <-p.ch:
		if res.err != nil {
			return ApprovalCancelled, nil
		}
		if res.outcome == "" {
			return ApprovalUnavailable, nil
		}
		return res.outcome, nil
	case <-timer.C:
		m.remove(key, p)
		m.notify(ctx, req.ChannelID, req.Scope, req.PeerID, "⌛ 审批请求已超时，已自动拒绝。")
		return ApprovalTimeout, nil
	case <-ctx.Done():
		m.remove(key, p)
		return ApprovalCancelled, nil
	}
}

func (m *Manager) notify(ctx context.Context, channelID string, scope channel.Scope, peerID, text string) {
	if m.sender == nil {
		return
	}
	nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	out := channel.Outbound{Scope: scope, PeerID: peerID, Kind: channel.OutKindText, Text: text}
	if err := m.sender.Deliver(nctx, channelID, out); err != nil {
		m.log.Warn("interaction notice failed", "channel", channelID, "err", err)
	}
}

func randomNonce() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
