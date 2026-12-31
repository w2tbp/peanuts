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
	"peanuts/internal/memory"
	"peanuts/internal/persona"
	"peanuts/internal/session"
	"peanuts/internal/tool"
	"peanuts/internal/usage"
)

var (
	ErrProvider      = errors.New("agent: provider error")
	ErrNotConfigured = errors.New("agent: not configured")
)

// ToolLimitNotice is the user-facing fallback shown when a turn hits MaxToolIterations.
const ToolLimitNotice = "（工具调用次数已达上限，未能完成请求）"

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
	// MsgIdx is the inbound quote index (REFIDX_...) forwarded to tools so
	// qq_send can quote the current message.
	MsgIdx string
	// Attachments are the current message attachments, enriched by the
	// pipeline attachment stage with cached LocalPath values.
	Attachments []channel.Attachment
	// Stream enables incremental sink callbacks; RunResult.Text is complete
	// either way.
	Stream bool
	// Proactive marks a scheduler-initiated turn: the synthetic user prompt is
	// not persisted, only qq_send is exposed, plain text is not persisted as a
	// reply, and successfully sent texts are collected in RunResult.Delivered.
	Proactive bool
	// RequireTool marks qq_send tool-only mode: plain assistant text is not
	// sent by the channel, and qq_send deliveries become the persisted
	// assistant transcript instead of the final plain text.
	RequireTool   bool
	ProactiveHint string
}

// RunResult is the outcome of a completed turn.
type RunResult struct {
	Text       string
	Model      string
	Provider   string
	Usage      Usage
	Iterations int
	Stopped    bool
	// Reasoning is the accumulated reasoning_content streamed by reasoning
	// models during the turn; it is never persisted to the transcript.
	Reasoning string
	// Delivered summarizes messages actually sent through qq_send during the
	// turn: text content, or a short marker for cards and media (proactive
	// mode uses it to decide whether the model spoke).
	Delivered []string
	// ToolLimitReached reports that the turn stopped because toolRounds
	// reached MaxToolIterations before the model finished.
	ToolLimitReached bool
}

// Deliverer sends outbound messages produced by tools (e.g. qq_send).
type Deliverer interface {
	Deliver(ctx context.Context, channelID string, out channel.Outbound) error
}

// StickerCatalog supplies the sticker gallery usage hint and category
// overview appended to the system prompt.
type StickerCatalog interface {
	Overview() string
}

// MemoryRecaller is implemented by memory.Service; recalled snippets are
// injected into the system prompt each turn.
type MemoryRecaller interface {
	Recall(ctx context.Context, q memory.Query) (memory.Result, error)
}

type RuntimeOptions struct {
	Provider Provider
	// ProviderFn, when set, supplies the current Provider on each use so
	// admin changes to llm.providers apply without a restart.
	ProviderFn   func() Provider
	DefaultModel string
	Models       []string
	Sessions     session.Store
	Tools        tool.Registry
	Persona      persona.Loader
	// PersonaFor, when set, resolves the persona loader by channel ID so each
	// bot can have its own persona/worldbook/lessons files.
	PersonaFor func(channelID string) persona.Loader
	Stickers   StickerCatalog
	Memory     MemoryRecaller
	// StickerLevel returns the current rules.sticker_level (off|quiet|normal|
	// active); it is read per turn so admin changes apply without restart.
	StickerLevel func() string
	// StickerLevelFor resolves the level per bot, falling back to
	// StickerLevel when it returns an empty string.
	StickerLevelFor func(channelID string) string
	Deliverer       Deliverer
	Usage           usage.Store
	// Presets maps preset names to prompt snippets and tool whitelists; an
	// empty session preset follows DefaultPreset when one is set.
	Presets           map[string]Preset
	DefaultPreset     string
	Context           ContextOptions
	HistoryLimit      int
	MaxToolIterations int
	MaxToolFiles      int
	ProcessingTimeout time.Duration
	// Tuning, when set, supplies live values for hot-reloadable knobs and is
	// consulted per turn so admin settings changes apply without a restart.
	Tuning func() RuntimeTuning
	// OnEpochChanged, when set, is called after compaction advances a
	// session's epoch (the persisted row is already updated) so caches refresh.
	OnEpochChanged func(sessionID string, epoch int)
	Logger         *slog.Logger
	Now            func() time.Time
}

// ContextOptions controls context-window budgeting and automatic compaction.
type ContextOptions struct {
	WindowTokens    int
	CompressAtRatio float64
	KeepRecent      int
}

// RuntimeTuning is the hot-reloadable subset of runtime knobs. Zero values
// mean "keep the startup value".
type RuntimeTuning struct {
	DefaultModel      string
	Models            []string
	HistoryLimit      int
	MaxToolIterations int
	MaxToolFiles      int
	ProcessingTimeout time.Duration
	Context           ContextOptions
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
	provider        Provider
	providerFn      func() Provider
	defaultModel    string
	models          []string
	sessions        session.Store
	tools           tool.Registry
	persona         persona.Loader
	personaFor      func(channelID string) persona.Loader
	stickers        StickerCatalog
	memory          MemoryRecaller
	stickerLevel    func() string
	stickerLevelFor func(channelID string) string
	tuning          func() RuntimeTuning
	onEpochChanged  func(sessionID string, epoch int)
	presets         map[string]Preset
	defaultPreset   string
	deliverer       Deliverer
	usage           usage.Store
	historyLimit    int
	maxToolIter     int
	maxToolFiles    int
	timeout         time.Duration
	contextWindow   int
	compressRatio   float64
	keepRecent      int
	log             *slog.Logger
	now             func() time.Time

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
	if opts.MaxToolFiles <= 0 {
		opts.MaxToolFiles = 4
	}
	ctxOpts := opts.Context
	if ctxOpts.WindowTokens <= 0 {
		ctxOpts.WindowTokens = 64000
	}
	if ctxOpts.CompressAtRatio <= 0 || ctxOpts.CompressAtRatio > 1 {
		ctxOpts.CompressAtRatio = 0.75
	}
	if ctxOpts.KeepRecent <= 0 {
		ctxOpts.KeepRecent = 20
	}
	models := append([]string(nil), opts.Models...)
	if len(models) == 0 && opts.DefaultModel != "" {
		models = []string{opts.DefaultModel}
	}
	return &Runtime{
		provider:        opts.Provider,
		providerFn:      opts.ProviderFn,
		defaultModel:    opts.DefaultModel,
		models:          models,
		sessions:        opts.Sessions,
		tools:           opts.Tools,
		persona:         opts.Persona,
		personaFor:      opts.PersonaFor,
		stickers:        opts.Stickers,
		memory:          opts.Memory,
		stickerLevel:    opts.StickerLevel,
		stickerLevelFor: opts.StickerLevelFor,
		tuning:          opts.Tuning,
		onEpochChanged:  opts.OnEpochChanged,
		presets:         opts.Presets,
		defaultPreset:   opts.DefaultPreset,
		deliverer:       opts.Deliverer,
		usage:           opts.Usage,
		historyLimit:    opts.HistoryLimit,
		maxToolIter:     opts.MaxToolIterations,
		maxToolFiles:    opts.MaxToolFiles,
		timeout:         opts.ProcessingTimeout,
		contextWindow:   ctxOpts.WindowTokens,
		compressRatio:   ctxOpts.CompressAtRatio,
		keepRecent:      ctxOpts.KeepRecent,
		log:             opts.Logger,
		now:             opts.Now,
		active:          make(map[string]*runHandle),
	}
}

var _ interface {
	Stop(sessionID string) bool
	Busy(sessionID string) bool
} = (*Runtime)(nil)

func (r *Runtime) providerFor() Provider {
	if r.providerFn != nil {
		if p := r.providerFn(); p != nil {
			return p
		}
	}
	return r.provider
}

func (r *Runtime) currentTuning() RuntimeTuning {
	t := RuntimeTuning{
		DefaultModel:      r.defaultModel,
		Models:            append([]string(nil), r.models...),
		HistoryLimit:      r.historyLimit,
		MaxToolIterations: r.maxToolIter,
		MaxToolFiles:      r.maxToolFiles,
		ProcessingTimeout: r.timeout,
		Context: ContextOptions{
			WindowTokens:    r.contextWindow,
			CompressAtRatio: r.compressRatio,
			KeepRecent:      r.keepRecent,
		},
	}
	if r.tuning == nil {
		return t
	}
	lt := r.tuning()
	if lt.DefaultModel != "" {
		t.DefaultModel = lt.DefaultModel
	}
	if len(lt.Models) > 0 {
		t.Models = append([]string(nil), lt.Models...)
	}
	if lt.HistoryLimit > 0 {
		t.HistoryLimit = lt.HistoryLimit
	}
	if lt.MaxToolIterations > 0 {
		t.MaxToolIterations = lt.MaxToolIterations
	}
	if lt.MaxToolFiles > 0 {
		t.MaxToolFiles = lt.MaxToolFiles
	}
	if lt.ProcessingTimeout > 0 {
		t.ProcessingTimeout = lt.ProcessingTimeout
	}
	if lt.Context.WindowTokens > 0 {
		t.Context.WindowTokens = lt.Context.WindowTokens
	}
	if lt.Context.CompressAtRatio > 0 && lt.Context.CompressAtRatio <= 1 {
		t.Context.CompressAtRatio = lt.Context.CompressAtRatio
	}
	if lt.Context.KeepRecent > 0 {
		t.Context.KeepRecent = lt.Context.KeepRecent
	}
	return t
}

func (r *Runtime) DefaultModel() string { return r.currentTuning().DefaultModel }

func (r *Runtime) Models() []string { return append([]string(nil), r.currentTuning().Models...) }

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
	prov := r.providerFor()
	if prov == nil {
		return res, ErrNotConfigured
	}
	model := r.modelFor(sess)
	if model == "" {
		return res, ErrNotConfigured
	}
	res.Model = model
	res.Provider = prov.Name()
	start := r.now()

	timeout := r.currentTuning().ProcessingTimeout
	runCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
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
	if r.sessions != nil && r.shouldCompact(messages) {
		updated, n, cerr := r.compact(runCtx, sess)
		if cerr != nil {
			r.log.Warn("auto compact failed", "session", sess.ID, "err", cerr)
		} else if n > 0 {
			sess = updated
			req.Session = updated
			messages = []Message{{Role: "system", Content: system}}
			r.loadHistory(runCtx, req, &messages)
			messages = append(messages, Message{Role: "user", Content: req.Text})
		}
	}

	if r.sessions != nil && !req.Proactive {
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
			if req.Proactive {
				if t.Name() != "qq_send" {
					continue
				}
			} else if hasPreset && !preset.AllowsTool(t.Name()) {
				continue
			}
			specs = append(specs, ToolSpec{Name: t.Name(), Description: t.Description(), Schema: t.Schema()})
		}
	}

	var (
		total        Usage
		runErr       error
		finalText    string
		iterations   int
		toolRounds   int
		stopped      bool
		mediaSent    int
		delivered    []string
		reasoningBuf strings.Builder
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
		stream, err := prov.Chat(runCtx, Request{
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
			if chunk.Reasoning != "" {
				reasoningBuf.WriteString(chunk.Reasoning)
				if req.Stream {
					sink.Reasoning(chunk.Reasoning)
				}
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
			if toolRounds >= r.currentTuning().MaxToolIterations {
				res.ToolLimitReached = true
				finalText = textBuf.String()
				if strings.TrimSpace(finalText) == "" {
					finalText = ToolLimitNotice
				}
				break
			}
			toolRounds++
			messages = append(messages, Message{Role: "assistant", Content: textBuf.String(), ToolCalls: ordered})
			for _, call := range ordered {
				if runCtx.Err() != nil {
					break
				}
				result := r.execTool(runCtx, req, call, preset, hasPreset, &mediaSent, &delivered)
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
	res.Reasoning = reasoningBuf.String()
	res.Delivered = delivered

	persisted := finalText
	if req.RequireTool {
		persisted = strings.Join(delivered, "\n")
	}
	if !stopped && runErr == nil && persisted != "" && r.sessions != nil && !req.Proactive {
		if _, err := r.sessions.AppendMessage(ctx, session.Message{
			ChannelID:  sess.ChannelID,
			SessionID:  sess.ID,
			Epoch:      sess.Epoch,
			Role:       "assistant",
			SenderID:   "assistant",
			SenderName: "peanuts",
			Content:    persisted,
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

func (r *Runtime) execTool(ctx context.Context, req RunRequest, call ToolCall, preset Preset, hasPreset bool, mediaSent *int, delivered *[]string) string {
	if r.tools == nil {
		return "tool error: no tools are available"
	}
	if req.Proactive && call.Name != "qq_send" {
		return fmt.Sprintf("tool error: tool %s is not available in proactive mode", call.Name)
	}
	if !req.Proactive && hasPreset && !preset.AllowsTool(call.Name) {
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
		MsgIdx:    req.MsgIdx,
		MsgID:     req.MsgID,
		Args:      json.RawMessage(args),
	})
	if err != nil {
		r.log.Warn("tool call failed", "tool", call.Name, "err", err)
		return fmt.Sprintf("tool error: %v", err)
	}
	if r.deliverer != nil {
		mediaCount := 0
		for _, out := range res.Deliver {
			if out.Kind == channel.OutKindMedia && out.Media != nil {
				mediaCount++
			}
		}
		maxFiles := r.currentTuning().MaxToolFiles
		if mediaCount > 0 && maxFiles > 0 && mediaSent != nil && *mediaSent+mediaCount > maxFiles {
			r.log.Warn("tool media delivery limit reached", "tool", call.Name, "limit", maxFiles)
			return fmt.Sprintf("tool error: 单轮最多发送 %d 个文件，已达上限", maxFiles)
		}
		for _, out := range res.Deliver {
			if err := r.deliverer.Deliver(ctx, sess.ChannelID, out); err != nil {
				r.log.Warn("tool deliver failed", "tool", call.Name, "err", err)
				return fmt.Sprintf("tool deliver failed: %v", err)
			}
			if out.Kind == channel.OutKindMedia && out.Media != nil && mediaSent != nil {
				*mediaSent++
			}
			if (req.Proactive || req.RequireTool) && delivered != nil {
				if summary := deliveredSummary(out); summary != "" {
					*delivered = append(*delivered, summary)
				}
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
	limit := r.currentTuning().HistoryLimit
	if r.sessions == nil || limit <= 0 {
		return
	}
	sess := req.Session
	all, err := r.sessions.EpochMessages(ctx, sess.ID, sess.Epoch)
	if err != nil {
		r.log.Warn("load history failed", "session", sess.ID, "err", err)
		return
	}
	summary, regular := splitHistory(all)
	if summary != nil && strings.TrimSpace(summary.Content) != "" {
		*messages = append(*messages, Message{Role: "user", Content: "[早前对话摘要]\n" + summary.Content})
	}
	if len(regular) > limit {
		regular = regular[len(regular)-limit:]
	}
	for _, m := range regular {
		if role, content, ok := renderHistoryMessage(m, sess.Scope); ok {
			*messages = append(*messages, Message{Role: role, Content: content})
		}
	}
}

func splitHistory(msgs []session.Message) (*session.Message, []session.Message) {
	var summary *session.Message
	regular := make([]session.Message, 0, len(msgs))
	for i := range msgs {
		m := msgs[i]
		if m.Role == "summary" {
			if strings.TrimSpace(m.Content) != "" {
				mm := m
				summary = &mm
			}
			continue
		}
		regular = append(regular, m)
	}
	return summary, regular
}

func renderHistoryMessage(m session.Message, scope channel.Scope) (string, string, bool) {
	switch m.Role {
	case "user":
		if strings.TrimSpace(m.Content) == "" {
			return "", "", false
		}
		content := m.Content
		if scope == channel.ScopeGroup {
			if m.SenderName != "" {
				content = m.SenderName + "：" + content
			}
			if m.MsgID != "" {
				content += "（msg_id=" + m.MsgID + "）"
			}
		}
		return "user", content, true
	case "assistant":
		if strings.TrimSpace(m.Content) == "" {
			return "", "", false
		}
		return "assistant", m.Content, true
	case "context":
		if strings.TrimSpace(m.Content) == "" {
			return "", "", false
		}
		label := m.SenderName
		if label == "" {
			label = m.SenderID
		}
		content := fmt.Sprintf("[群聊背景] %s：%s", label, m.Content)
		if scope == channel.ScopeGroup && m.MsgID != "" {
			content += "（msg_id=" + m.MsgID + "）"
		}
		return "user", content, true
	}
	return "", "", false
}

func (r *Runtime) modelFor(sess session.Session) string {
	if sess.Model != "" {
		return sess.Model
	}
	return r.currentTuning().DefaultModel
}

const summarizeSystemPrompt = "你是对话摘要器。请把提供的对话历史压缩成简洁、准确的中文摘要，保留重要事实、约定、用户偏好、关键结论与未完成事项；不要编造信息，不要输出寒暄或额外格式包装，只输出摘要正文。"

// Compact replaces the oldest regular messages (beyond KeepRecent) and any
// existing active summary with a fresh summary generated by the session's
// model, opening a new epoch with the summary and the kept messages. It
// returns the number of regular messages that were compacted.
func (r *Runtime) Compact(ctx context.Context, sess session.Session) (int, error) {
	_, n, err := r.compact(ctx, sess)
	return n, err
}

func (r *Runtime) compact(ctx context.Context, sess session.Session) (session.Session, int, error) {
	if r.sessions == nil {
		return sess, 0, errors.New("agent: session store unavailable")
	}
	prov := r.providerFor()
	if prov == nil {
		return sess, 0, ErrNotConfigured
	}
	model := r.modelFor(sess)
	if model == "" {
		return sess, 0, ErrNotConfigured
	}
	all, err := r.sessions.EpochMessages(ctx, sess.ID, sess.Epoch)
	if err != nil {
		return sess, 0, err
	}
	keepRecent := r.currentTuning().Context.KeepRecent
	summary, regular := splitHistory(all)
	if len(regular) <= keepRecent {
		return sess, 0, nil
	}
	older := regular[:len(regular)-keepRecent]
	transcript := buildCompactTranscript(summary, older)
	start := r.now()
	text, u, err := r.summarize(ctx, model, transcript)
	if err != nil {
		return sess, 0, err
	}
	ids := make([]int64, 0, len(older)+1)
	for _, m := range older {
		ids = append(ids, m.ID)
	}
	if summary != nil {
		ids = append(ids, summary.ID)
	}
	updated, err := r.sessions.CompactToNewEpoch(ctx, sess.ChannelID, sess.ID, sess.Epoch, ids, text)
	if err != nil {
		return sess, 0, err
	}
	if r.usage != nil {
		rec := usage.Record{
			SessionID:    sess.ID,
			ChannelID:    sess.ChannelID,
			Provider:     prov.Name(),
			Model:        model,
			InputTokens:  u.InputTokens,
			OutputTokens: u.OutputTokens,
			CachedTokens: u.CachedTokens,
			DurationMS:   int(r.now().Sub(start).Milliseconds()),
			CreatedAt:    r.now(),
		}
		if err := r.usage.RecordUsage(ctx, rec); err != nil {
			r.log.Warn("record compact usage failed", "session", sess.ID, "err", err)
		}
	}
	if r.onEpochChanged != nil {
		r.onEpochChanged(updated.ID, updated.Epoch)
	}
	r.log.Info("session compacted", "session", updated.ID, "compacted", len(older), "kept", keepRecent, "epoch", updated.Epoch)
	return updated, len(older), nil
}

func (r *Runtime) summarize(ctx context.Context, model, transcript string) (string, Usage, error) {
	prov := r.providerFor()
	if prov == nil {
		return "", Usage{}, ErrNotConfigured
	}
	stream, err := prov.Chat(ctx, Request{
		Model: model,
		Messages: []Message{
			{Role: "system", Content: summarizeSystemPrompt},
			{Role: "user", Content: transcript},
		},
		Stream: true,
	})
	if err != nil {
		return "", Usage{}, fmt.Errorf("%w: compact: %v", ErrProvider, err)
	}
	var b strings.Builder
	var u Usage
	for chunk := range stream {
		if chunk.Err != nil {
			return "", Usage{}, fmt.Errorf("%w: compact: %v", ErrProvider, chunk.Err)
		}
		b.WriteString(chunk.DeltaText)
		if chunk.Done && chunk.Usage != nil {
			u.Add(*chunk.Usage)
		}
	}
	text := strings.TrimSpace(b.String())
	if text == "" {
		return "", Usage{}, fmt.Errorf("%w: compact returned empty summary", ErrProvider)
	}
	return text, u, nil
}

func buildCompactTranscript(summary *session.Message, msgs []session.Message) string {
	var b strings.Builder
	if summary != nil && strings.TrimSpace(summary.Content) != "" {
		b.WriteString("[已有摘要]\n")
		b.WriteString(strings.TrimSpace(summary.Content))
		b.WriteString("\n\n")
	}
	b.WriteString("[待压缩对话]\n")
	for _, m := range msgs {
		if line := compactMessageLine(m); line != "" {
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	return strings.TrimSpace(b.String())
}

func compactMessageLine(m session.Message) string {
	switch m.Role {
	case "user":
		if strings.TrimSpace(m.Content) == "" {
			return ""
		}
		label := m.SenderName
		if label == "" {
			label = m.SenderID
		}
		if label == "" {
			label = "用户"
		}
		return label + "：" + m.Content
	case "assistant":
		if strings.TrimSpace(m.Content) == "" {
			return ""
		}
		return "助手：" + m.Content
	case "context":
		if strings.TrimSpace(m.Content) == "" {
			return ""
		}
		label := m.SenderName
		if label == "" {
			label = m.SenderID
		}
		if label == "" {
			label = "成员"
		}
		return "[群聊背景] " + label + "：" + m.Content
	}
	return ""
}

func (r *Runtime) shouldCompact(messages []Message) bool {
	ctxOpts := r.currentTuning().Context
	if ctxOpts.WindowTokens <= 0 || ctxOpts.CompressAtRatio <= 0 {
		return false
	}
	limit := int(float64(ctxOpts.WindowTokens) * ctxOpts.CompressAtRatio)
	if limit <= 0 {
		limit = 1
	}
	return estimateMessagesTokens(messages) > limit
}

func estimateTokens(text string) int {
	ascii, wide := 0, 0
	for _, ch := range text {
		if ch < 128 {
			ascii++
		} else {
			wide++
		}
	}
	return (ascii+3)/4 + wide
}

func estimateMessagesTokens(msgs []Message) int {
	total := 0
	for _, m := range msgs {
		total += 4 + estimateTokens(m.Content)
		for _, tc := range m.ToolCalls {
			total += 4 + estimateTokens(tc.Name) + estimateTokens(tc.Arguments)
		}
	}
	return total
}

// ContextUsage estimates the active history tokens and the configured window.
func (r *Runtime) ContextUsage(ctx context.Context, sess session.Session) (int, int) {
	tn := r.currentTuning()
	limit := tn.Context.WindowTokens
	if r.sessions == nil || tn.HistoryLimit <= 0 {
		return 0, limit
	}
	all, err := r.sessions.EpochMessages(ctx, sess.ID, sess.Epoch)
	if err != nil {
		r.log.Warn("context usage load failed", "session", sess.ID, "err", err)
		return 0, limit
	}
	summary, regular := splitHistory(all)
	if len(regular) > tn.HistoryLimit {
		regular = regular[len(regular)-tn.HistoryLimit:]
	}
	used := 0
	if summary != nil {
		used += 4 + estimateTokens("[早前对话摘要]\n"+summary.Content)
	}
	for _, m := range regular {
		if _, content, ok := renderHistoryMessage(m, sess.Scope); ok {
			used += 4 + estimateTokens(content)
		}
	}
	return used, limit
}

func (r *Runtime) buildSystem(ctx context.Context, req RunRequest, now time.Time) string {
	base := persona.BaseRules
	level := persona.StickerNormal
	if r.stickerLevelFor != nil {
		if l := r.stickerLevelFor(req.Session.ChannelID); l != "" {
			level = l
		} else if r.stickerLevel != nil {
			level = r.stickerLevel()
		}
	} else if r.stickerLevel != nil {
		level = r.stickerLevel()
	}
	loader := r.persona
	if r.personaFor != nil {
		if p := r.personaFor(req.Session.ChannelID); p != nil {
			loader = p
		}
	}
	if loader != nil {
		var (
			p   persona.Prompt
			err error
		)
		personaText := req.Text
		if req.Proactive && strings.TrimSpace(req.ProactiveHint) != "" {
			personaText = req.ProactiveHint
		}
		if tl, ok := loader.(persona.TextLoader); ok {
			p, err = tl.LoadWithLevelText(ctx, req.Session.Scope, level, personaText)
		} else if sl, ok := loader.(persona.StickerLoader); ok {
			p, err = sl.LoadWithLevel(ctx, req.Session.Scope, level)
		} else {
			p, err = loader.Load(ctx, req.Session.Scope)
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
	if r.stickers != nil && level != persona.StickerOff {
		if ov := strings.TrimSpace(r.stickers.Overview()); ov != "" {
			b.WriteString("\n\n[梗图库]\n")
			b.WriteString(ov)
		}
	}
	if r.memory != nil {
		recallText := req.Text
		if req.Proactive && strings.TrimSpace(req.ProactiveHint) != "" {
			recallText = req.ProactiveHint
		}
		mctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := r.memory.Recall(mctx, memory.Query{
			ChannelID: req.Session.ChannelID,
			Scope:     req.Session.Scope,
			PeerID:    req.Session.PeerID,
			Text:      recallText,
		})
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				r.log.Warn("memory recall failed", "session", req.Session.ID, "err", err)
			}
		} else if block := memory.PromptBlock(res); block != "" {
			b.WriteString("\n\n")
			b.WriteString(block)
		}
	}
	b.WriteString("\n\n[当前会话]\n")
	fmt.Fprintf(&b, "范围：%s\n", scopeLabel)
	fmt.Fprintf(&b, "发送者：%s（身份：%s）\n", sender, tierLabel(req.Tier))
	fmt.Fprintf(&b, "时间：%s\n", now.Format("2006-01-02 15:04:05"))
	if block := buildAttachmentsBlock(req.Attachments); block != "" {
		b.WriteString("\n")
		b.WriteString(block)
		b.WriteString("\n")
	}
	if req.Proactive {
		b.WriteString("\n[主动搭话]\n")
		if hint := strings.TrimSpace(req.ProactiveHint); hint != "" {
			b.WriteString(hint)
			b.WriteString("\n")
		}
		b.WriteString("这是一次主动搭话机会：如果你想开口，请调用 qq_send 发送消息（一次调用一条，可发文本、媒体或图文卡片）；如果不想打扰对方，就保持沉默。\n")
		b.WriteString("当前只有 qq_send 可用；直接输出的普通文本不会发送给用户。")
	} else if req.RequireTool {
		b.WriteString("\n[发言方式]\n")
		b.WriteString("本轮必须通过 qq_send 工具发送回复：直接输出的普通文本不会发送给用户。可以先调用其他工具查询，再用 qq_send 发言，一次调用发送一条消息。")
	}
	return b.String()
}

// deliveredSummary condenses a delivered outbound into one persisted line for
// proactive transcript backfill.
func deliveredSummary(out channel.Outbound) string {
	switch out.Kind {
	case "", channel.OutKindText, channel.OutKindMarkdown:
		return strings.TrimSpace(out.Text)
	case channel.OutKindCard:
		if out.Card != nil {
			if title := strings.TrimSpace(out.Card.Title); title != "" {
				return "[图文卡片] " + title
			}
		}
		return "[图文卡片]"
	case channel.OutKindMedia:
		label := "[文件]"
		name := ""
		if out.Media != nil {
			switch out.Media.Kind {
			case "image":
				label = "[图片]"
			case "video":
				label = "[视频]"
			case "voice":
				label = "[语音]"
			}
			name = strings.TrimSpace(out.Media.Filename)
		}
		if name != "" {
			return label + " " + name
		}
		return label
	}
	return ""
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
