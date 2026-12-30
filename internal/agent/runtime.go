package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/persona"
	"peanuts/internal/session"
	"peanuts/internal/tool"
	"peanuts/internal/usage"
)

var (
	ErrProvider      = errors.New("agent: provider error")
	ErrNotConfigured = errors.New("agent: not configured")
)

// FriendlyError maps runtime failures to a user-facing sentence without
// leaking internals.
func FriendlyError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "处理超时了，请稍后再试。"
	case errors.Is(err, context.Canceled):
		return "已停止生成。"
	case errors.Is(err, ErrNotConfigured):
		return "模型服务尚未配置，请联系管理员。"
	case errors.Is(err, ErrProvider):
		return "模型服务暂时不可用，稍后再试。"
	default:
		return "出了点小问题，请稍后再试。"
	}
}

// RunRequest describes one agent turn for a session.
type RunRequest struct {
	Session    session.Session
	SenderID   string
	SenderName string
	Tier       auth.Tier
	Text       string
	MsgID      string
	// Stream enables incremental sink callbacks; RunResult.Text is complete
	// either way.
	Stream bool
}

// RunResult is the outcome of a completed turn.
type RunResult struct {
	Text       string
	Model      string
	Provider   string
	Usage      Usage
	Iterations int
	Stopped    bool
}

// Deliverer sends outbound messages produced by tools (e.g. qq_send).
type Deliverer interface {
	Deliver(ctx context.Context, channelID string, out channel.Outbound) error
}

type RuntimeOptions struct {
	Provider     Provider
	DefaultModel string
	Models       []string
	Sessions     session.Store
	Tools        tool.Registry
	Persona      persona.Loader
	// StickerLevel returns the current rules.sticker_level (off|quiet|normal|
	// active); it is read per turn so admin changes apply without restart.
	StickerLevel func() string
	Deliverer    Deliverer
	Usage        usage.Store
	// Presets maps preset names to prompt snippets and tool whitelists; an
	// empty session preset follows DefaultPreset when one is set.
	Presets           map[string]Preset
	DefaultPreset     string
	HistoryLimit      int
	MaxToolIterations int
	ProcessingTimeout time.Duration
	Logger            *slog.Logger
	Now               func() time.Time
}

type runHandle struct {
	cancel  context.CancelFunc
	stopped atomic.Bool
}

type callAcc struct {
	id   string
	name string
	args strings.Builder
}

// Runtime assembles context, runs the streaming tool loop, persists messages
// and records usage. It also implements command's Runtime and ModelCatalog.
type Runtime struct {
	provider      Provider
	defaultModel  string
	models        []string
	sessions      session.Store
	tools         tool.Registry
	persona       persona.Loader
	stickerLevel  func() string
	presets       map[string]Preset
	defaultPreset string
	deliverer     Deliverer
	usage         usage.Store
	historyLimit  int
	maxToolIter   int
	timeout       time.Duration
	log           *slog.Logger
	now           func() time.Time

	mu     sync.Mutex
	active map[string]*runHandle
}

func NewRuntime(opts RuntimeOptions) *Runtime {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.HistoryLimit <= 0 {
		opts.HistoryLimit = 10
	}
	if opts.MaxToolIterations <= 0 {
		opts.MaxToolIterations = 8
	}
	models := append([]string(nil), opts.Models...)
	if len(models) == 0 && opts.DefaultModel != "" {
		models = []string{opts.DefaultModel}
	}
	return &Runtime{
		provider:      opts.Provider,
		defaultModel:  opts.DefaultModel,
		models:        models,
		sessions:      opts.Sessions,
		tools:         opts.Tools,
		persona:       opts.Persona,
		stickerLevel:  opts.StickerLevel,
		presets:       opts.Presets,
		defaultPreset: opts.DefaultPreset,
		deliverer:     opts.Deliverer,
		usage:         opts.Usage,
		historyLimit:  opts.HistoryLimit,
		maxToolIter:   opts.MaxToolIterations,
		timeout:       opts.ProcessingTimeout,
		log:           opts.Logger,
		now:           opts.Now,
		active:        make(map[string]*runHandle),
	}
}

var _ interface {
	Stop(sessionID string) bool
	Busy(sessionID string) bool
} = (*Runtime)(nil)

func (r *Runtime) DefaultModel() string { return r.defaultModel }

func (r *Runtime) Models() []string { return append([]string(nil), r.models...) }

// Stop cancels the in-flight run for sessionID, reporting whether one existed.
func (r *Runtime) Stop(sessionID string) bool {
	r.mu.Lock()
	h := r.active[sessionID]
	r.mu.Unlock()
	if h == nil {
		return false
	}
	h.stopped.Store(true)
	h.cancel()
	return true
}

func (r *Runtime) Busy(sessionID string) bool {
	r.mu.Lock()
	_, ok := r.active[sessionID]
	r.mu.Unlock()
	return ok
}

func (r *Runtime) Run(ctx context.Context, req RunRequest, sink StreamSink) (RunResult, error) {
	if sink == nil {
		sink = NopSink{}
	}
	var res RunResult
	sess := req.Session
	if sess.ID == "" {
		return res, errors.New("agent: run request missing session id")
	}
	if r.provider == nil {
		return res, ErrNotConfigured
	}
	model := sess.Model
	if model == "" {
		model = r.defaultModel
	}
	if model == "" {
		return res, ErrNotConfigured
	}
	res.Model = model
	res.Provider = r.provider.Name()
	start := r.now()

	runCtx := ctx
	var cancel context.CancelFunc
	if r.timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, r.timeout)
	} else {
		runCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	h := &runHandle{cancel: cancel}
	r.mu.Lock()
	if old := r.active[sess.ID]; old != nil {
		old.stopped.Store(true)
		old.cancel()
	}
	r.active[sess.ID] = h
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		if r.active[sess.ID] == h {
			delete(r.active, sess.ID)
		}
		r.mu.Unlock()
	}()

	presetName, preset, hasPreset := r.resolvePreset(sess.Preset)
	system := r.buildSystem(runCtx, req, r.now())
	if hasPreset && strings.TrimSpace(preset.Prompt) != "" {
		system = strings.TrimRight(system, "\n") + "\n\n[预设：" + presetName + "]\n" + strings.TrimSpace(preset.Prompt)
	}
	messages := []Message{{Role: "system", Content: system}}
	r.loadHistory(runCtx, req, &messages)
	messages = append(messages, Message{Role: "user", Content: req.Text})

	if r.sessions != nil {
		if _, err := r.sessions.AppendMessage(ctx, session.Message{
			ChannelID:  sess.ChannelID,
			SessionID:  sess.ID,
			Epoch:      sess.Epoch,
			Role:       "user",
			SenderID:   req.SenderID,
			SenderName: req.SenderName,
			Content:    req.Text,
			MsgID:      req.MsgID,
		}); err != nil {
			r.log.Warn("persist user message failed", "session", sess.ID, "err", err)
		}
	}

	var specs []ToolSpec
	if r.tools != nil {
		for _, t := range r.tools.ForTier(req.Tier, sess.Scope) {
			if hasPreset && !preset.AllowsTool(t.Name()) {
				continue
			}
			specs = append(specs, ToolSpec{Name: t.Name(), Description: t.Description(), Schema: t.Schema()})
		}
	}

	var (
		total      Usage
		runErr     error
		finalText  string
		iterations int
		toolRounds int
		stopped    bool
	)

	for {
		if err := runCtx.Err(); err != nil {
			if h.stopped.Load() {
				stopped = true
			} else {
				runErr = err
			}
			break
		}
		iterations++
		stream, err := r.provider.Chat(runCtx, Request{
			Model:    model,
			Messages: messages,
			Tools:    specs,
			Stream:   true,
		})
		if err != nil {
			if h.stopped.Load() {
				stopped = true
			} else if runCtx.Err() != nil {
				runErr = runCtx.Err()
			} else {
				runErr = fmt.Errorf("%w: %v", ErrProvider, err)
			}
			break
		}

		var textBuf strings.Builder
		calls := make(map[int]*callAcc)
		aborted := false
		for chunk := range stream {
			if chunk.Err != nil {
				if h.stopped.Load() || runCtx.Err() != nil {
					aborted = true
					break
				}
				runErr = fmt.Errorf("%w: %v", ErrProvider, chunk.Err)
				aborted = true
				break
			}
			if chunk.DeltaText != "" {
				textBuf.WriteString(chunk.DeltaText)
				if req.Stream {
					sink.Text(chunk.DeltaText)
				}
			}
			if chunk.Reasoning != "" && req.Stream {
				sink.Reasoning(chunk.Reasoning)
			}
			if tc := chunk.ToolCall; tc != nil {
				acc := calls[tc.Index]
				if acc == nil {
					acc = &callAcc{}
					calls[tc.Index] = acc
				}
				if tc.ID != "" {
					acc.id = tc.ID
				}
				if tc.Name != "" && acc.name == "" {
					acc.name = tc.Name
				}
				acc.args.WriteString(tc.Arguments)
			}
			if chunk.Done && chunk.Usage != nil {
				total.Add(*chunk.Usage)
			}
		}
		if aborted {
			if h.stopped.Load() {
				stopped = true
				runErr = nil
			} else if runErr == nil && runCtx.Err() != nil {
				runErr = runCtx.Err()
			}
			break
		}
		if h.stopped.Load() {
			stopped = true
			break
		}
		if runCtx.Err() != nil {
			if h.stopped.Load() {
				stopped = true
			} else {
				runErr = runCtx.Err()
			}
			break
		}

		ordered := orderedToolCalls(calls)
		if len(ordered) > 0 {
			if toolRounds >= r.maxToolIter {
				finalText = textBuf.String()
				if strings.TrimSpace(finalText) == "" {
					finalText = "（工具调用次数已达上限，未能完成请求）"
				}
				break
			}
			toolRounds++
			messages = append(messages, Message{Role: "assistant", Content: textBuf.String(), ToolCalls: ordered})
			for _, call := range ordered {
				if runCtx.Err() != nil {
					break
				}
				result := r.execTool(runCtx, req, call, preset, hasPreset)
				messages = append(messages, Message{
					Role:       "tool",
					ToolCallID: call.ID,
					Name:       call.Name,
					Content:    result,
				})
			}
			if h.stopped.Load() {
				stopped = true
				break
			}
			if runCtx.Err() != nil {
				if h.stopped.Load() {
					stopped = true
				} else {
					runErr = runCtx.Err()
				}
				break
			}
			continue
		}
		finalText = textBuf.String()
		break
	}

	if h.stopped.Load() {
		stopped = true
		runErr = nil
	}
	if stopped {
		finalText = ""
	}
	res.Stopped = stopped
	res.Iterations = iterations
	res.Usage = total
	res.Text = finalText

	if !stopped && runErr == nil && finalText != "" && r.sessions != nil {
		if _, err := r.sessions.AppendMessage(ctx, session.Message{
			ChannelID:  sess.ChannelID,
			SessionID:  sess.ID,
			Epoch:      sess.Epoch,
			Role:       "assistant",
			SenderID:   "assistant",
			SenderName: "peanuts",
			Content:    finalText,
		}); err != nil {
			r.log.Warn("persist assistant message failed", "session", sess.ID, "err", err)
		}
	}

	if r.usage != nil {
		rec := usage.Record{
			SessionID:    sess.ID,
			ChannelID:    sess.ChannelID,
			Provider:     res.Provider,
			Model:        model,
			InputTokens:  total.InputTokens,
			OutputTokens: total.OutputTokens,
			CachedTokens: total.CachedTokens,
			DurationMS:   int(r.now().Sub(start).Milliseconds()),
			IsError:      runErr != nil,
			CreatedAt:    r.now(),
		}
		if err := r.usage.RecordUsage(ctx, rec); err != nil {
			r.log.Warn("record usage failed", "session", sess.ID, "err", err)
		}
	}
	if runErr != nil {
		r.log.Warn("agent run failed", "session", sess.ID, "model", model, "err", runErr)
		return res, runErr
	}
	return res, nil
}

func orderedToolCalls(calls map[int]*callAcc) []ToolCall {
	if len(calls) == 0 {
		return nil
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	out := make([]ToolCall, 0, len(idx))
	for n, i := range idx {
		acc := calls[i]
		id := acc.id
		if id == "" {
			id = fmt.Sprintf("call_%d", n)
		}
		out = append(out, ToolCall{ID: id, Name: acc.name, Arguments: acc.args.String()})
	}
	return out
}

func (r *Runtime) execTool(ctx context.Context, req RunRequest, call ToolCall, preset Preset, hasPreset bool) string {
	if r.tools == nil {
		return "tool error: no tools are available"
	}
	if hasPreset && !preset.AllowsTool(call.Name) {
		return fmt.Sprintf("tool error: tool %s is not available in the current preset", call.Name)
	}
	sess := req.Session
	args := strings.TrimSpace(call.Arguments)
	if args == "" {
		args = "{}"
	}
	res, err := r.tools.Execute(ctx, call.Name, tool.Call{
		SessionID: sess.ID,
		ChannelID: sess.ChannelID,
		Scope:     sess.Scope,
		PeerID:    sess.PeerID,
		SenderID:  req.SenderID,
		Tier:      req.Tier,
		Args:      json.RawMessage(args),
	})
	if err != nil {
		r.log.Warn("tool call failed", "tool", call.Name, "err", err)
		return fmt.Sprintf("tool error: %v", err)
	}
	if r.deliverer != nil {
		for _, out := range res.Deliver {
			if err := r.deliverer.Deliver(ctx, sess.ChannelID, out); err != nil {
				r.log.Warn("tool deliver failed", "tool", call.Name, "err", err)
				return fmt.Sprintf("tool deliver failed: %v", err)
			}
		}
	}
	text := res.Text
	if text == "" {
		if res.IsError {
			text = "tool failed"
		} else {
			text = "ok"
		}
	}
	return text
}

func (r *Runtime) loadHistory(ctx context.Context, req RunRequest, messages *[]Message) {
	if r.sessions == nil || r.historyLimit <= 0 {
		return
	}
	sess := req.Session
	hist, err := r.sessions.RecentMessages(ctx, sess.ID, sess.Epoch, r.historyLimit)
	if err != nil {
		r.log.Warn("load history failed", "session", sess.ID, "err", err)
		return
	}
	for _, m := range hist {
		switch m.Role {
		case "user":
			if strings.TrimSpace(m.Content) == "" {
				continue
			}
			content := m.Content
			if sess.Scope == channel.ScopeGroup && m.SenderName != "" {
				content = m.SenderName + "：" + content
			}
			*messages = append(*messages, Message{Role: "user", Content: content})
		case "assistant":
			if strings.TrimSpace(m.Content) == "" {
				continue
			}
			*messages = append(*messages, Message{Role: "assistant", Content: m.Content})
		case "context":
			if strings.TrimSpace(m.Content) == "" {
				continue
			}
			label := m.SenderName
			if label == "" {
				label = m.SenderID
			}
			*messages = append(*messages, Message{Role: "user", Content: fmt.Sprintf("[群聊背景] %s：%s", label, m.Content)})
		case "summary":
			if strings.TrimSpace(m.Content) != "" {
				*messages = append(*messages, Message{Role: "user", Content: "[早前对话摘要]\n" + m.Content})
			}
		}
	}
}

func (r *Runtime) buildSystem(ctx context.Context, req RunRequest, now time.Time) string {
	base := persona.BaseRules
	if r.persona != nil {
		var (
			p   persona.Prompt
			err error
		)
		if sl, ok := r.persona.(persona.StickerLoader); ok {
			level := persona.StickerNormal
			if r.stickerLevel != nil {
				level = r.stickerLevel()
			}
			p, err = sl.LoadWithLevel(ctx, req.Session.Scope, level)
		} else {
			p, err = r.persona.Load(ctx, req.Session.Scope)
		}
		if err != nil {
			r.log.Warn("persona load failed", "err", err)
		} else if strings.TrimSpace(p.System) != "" {
			base = p.System
		}
	}
	scopeLabel := "私聊"
	if req.Session.Scope == channel.ScopeGroup {
		scopeLabel = "群聊"
	}
	sender := req.SenderName
	if sender == "" {
		sender = req.SenderID
	}
	if sender == "" {
		sender = "未知"
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(base, "\n"))
	b.WriteString("\n\n[当前会话]\n")
	fmt.Fprintf(&b, "范围：%s\n", scopeLabel)
	fmt.Fprintf(&b, "发送者：%s（身份：%s）\n", sender, tierLabel(req.Tier))
	fmt.Fprintf(&b, "时间：%s\n", now.Format("2006-01-02 15:04:05"))
	return b.String()
}

func tierLabel(t auth.Tier) string {
	switch t {
	case auth.TierOwner:
		return "主人"
	case auth.TierAdmin:
		return "管理员"
	case auth.TierMember:
		return "成员"
	default:
		return "陌生人"
	}
}

// Preset configures a session preset: an optional prompt snippet appended to
// the system prompt and an optional tool whitelist (empty = all available tools).
type Preset struct {
	Prompt string
	Tools  []string
}

// AllowsTool reports whether name is visible under the preset.
func (p Preset) AllowsTool(name string) bool {
	if len(p.Tools) == 0 {
		return true
	}
	for _, t := range p.Tools {
		if t == name {
			return true
		}
	}
	return false
}

func (r *Runtime) resolvePreset(sessionPreset string) (string, Preset, bool) {
	name := strings.TrimSpace(sessionPreset)
	if name == "" {
		name = r.defaultPreset
	}
	if name == "" {
		return "", Preset{}, false
	}
	p, ok := r.presets[name]
	if !ok {
		return "", Preset{}, false
	}
	return name, p, true
}
