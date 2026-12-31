package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"peanuts/internal/agent"
	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/memory"
	"peanuts/internal/persona"
	"peanuts/internal/session"
	"peanuts/internal/storage"
	"peanuts/internal/tool"
	"peanuts/internal/usage"
)

type chatFunc func(ctx context.Context, req agent.Request) (<-chan agent.Chunk, error)

type fakeProvider struct {
	name   string
	mu     sync.Mutex
	reqs   []agent.Request
	script []chatFunc
}

func (p *fakeProvider) Name() string { return p.name }

func (p *fakeProvider) ListModels(ctx context.Context) ([]agent.ModelInfo, error) { return nil, nil }

func (p *fakeProvider) Chat(ctx context.Context, req agent.Request) (<-chan agent.Chunk, error) {
	p.mu.Lock()
	i := len(p.reqs)
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	if i >= len(p.script) {
		return nil, errors.New("no scripted step")
	}
	return p.script[i](ctx, req)
}

func (p *fakeProvider) requests() []agent.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]agent.Request(nil), p.reqs...)
}

func reply(chunks ...agent.Chunk) chatFunc {
	return func(ctx context.Context, req agent.Request) (<-chan agent.Chunk, error) {
		ch := make(chan agent.Chunk, len(chunks))
		for _, c := range chunks {
			ch <- c
		}
		close(ch)
		return ch, nil
	}
}

func failChat(err error) chatFunc {
	return func(ctx context.Context, req agent.Request) (<-chan agent.Chunk, error) {
		return nil, err
	}
}

// hang blocks the stream until the request context is canceled, mimicking a
// provider interrupted by /stop or shutdown.
func hang() chatFunc {
	return func(ctx context.Context, req agent.Request) (<-chan agent.Chunk, error) {
		ch := make(chan agent.Chunk)
		go func() {
			defer close(ch)
			<-ctx.Done()
		}()
		return ch, nil
	}
}

type sinkRec struct {
	mu        sync.Mutex
	text      strings.Builder
	reasoning strings.Builder
}

func (s *sinkRec) Text(d string) {
	s.mu.Lock()
	s.text.WriteString(d)
	s.mu.Unlock()
}

func (s *sinkRec) Reasoning(d string) {
	s.mu.Lock()
	s.reasoning.WriteString(d)
	s.mu.Unlock()
}

type fakePersona struct {
	prompt persona.Prompt
	err    error
}

func (f fakePersona) Load(ctx context.Context, scope channel.Scope) (persona.Prompt, error) {
	return f.prompt, f.err
}

type fakeUsage struct {
	mu      sync.Mutex
	records []usage.Record
}

func (f *fakeUsage) RecordUsage(ctx context.Context, r usage.Record) error {
	f.mu.Lock()
	f.records = append(f.records, r)
	f.mu.Unlock()
	return nil
}

func (f *fakeUsage) all() []usage.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]usage.Record(nil), f.records...)
}

type fakeDeliverer struct {
	mu        sync.Mutex
	channelID string
	sent      []channel.Outbound
}

func (f *fakeDeliverer) Deliver(ctx context.Context, channelID string, out channel.Outbound) error {
	f.mu.Lock()
	f.channelID = channelID
	f.sent = append(f.sent, out)
	f.mu.Unlock()
	return nil
}

type fakeTool struct {
	name    string
	minTier auth.Tier
	scopes  []string
	res     tool.Result
	mu      sync.Mutex
	calls   []tool.Call
}

func (f *fakeTool) Name() string            { return f.name }
func (f *fakeTool) Description() string     { return "desc " + f.name }
func (f *fakeTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (f *fakeTool) MinTier() auth.Tier      { return f.minTier }
func (f *fakeTool) Scopes() []string        { return f.scopes }
func (f *fakeTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	return f.res, nil
}

func (f *fakeTool) callList() []tool.Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]tool.Call(nil), f.calls...)
}

func openDB(t *testing.T) *storage.DB {
	t.Helper()
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestRuntimeTextTurnPersistsAndRecordsUsage(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	p := &fakeProvider{name: "fake", script: []chatFunc{reply(
		agent.Chunk{DeltaText: "你好"},
		agent.Chunk{DeltaText: "，世界"},
		agent.Chunk{Reasoning: "先想想"},
		agent.Chunk{Done: true, Finish: "stop", Usage: &agent.Usage{InputTokens: 10, OutputTokens: 4, CachedTokens: 2}},
	)}}
	reg := tool.NewRegistry()
	reg.Register(&fakeTool{name: "lookup", minTier: auth.TierMember, scopes: []string{"both"}, res: tool.Result{Text: "结果"}})
	u := &fakeUsage{}
	sink := &sinkRec{}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "deepseek-chat", Models: []string{"deepseek-chat", "deepseek-reasoner"},
		Sessions: db, Tools: reg, Persona: fakePersona{prompt: persona.Prompt{System: "你是测试人格"}},
		Usage: u, HistoryLimit: 10, MaxToolIterations: 3, ProcessingTimeout: time.Minute, Logger: discard(),
	})

	res, err := rt.Run(ctx, agent.RunRequest{
		Session: sess, SenderID: "u1", SenderName: "小明", Tier: auth.TierMember, Text: "你好", Stream: true,
	}, sink)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "你好，世界" || res.Model != "deepseek-chat" || res.Provider != "fake" || res.Iterations != 1 || res.Stopped || res.Reasoning != "先想想" {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage != (agent.Usage{InputTokens: 10, OutputTokens: 4, CachedTokens: 2}) {
		t.Fatalf("usage = %+v", res.Usage)
	}
	if sink.text.String() != "你好，世界" || sink.reasoning.String() != "先想想" {
		t.Fatalf("sink text=%q reasoning=%q", sink.text.String(), sink.reasoning.String())
	}

	reqs := p.requests()
	if len(reqs) != 1 {
		t.Fatalf("chat calls = %d", len(reqs))
	}
	req := reqs[0]
	if req.Model != "deepseek-chat" || !req.Stream {
		t.Fatalf("req model/stream = %q/%v", req.Model, req.Stream)
	}
	if len(req.Tools) != 1 || req.Tools[0].Name != "lookup" {
		t.Fatalf("req tools = %+v", req.Tools)
	}
	if len(req.Messages) != 2 || req.Messages[0].Role != "system" || req.Messages[1].Content != "你好" {
		t.Fatalf("req messages = %+v", req.Messages)
	}
	sys := req.Messages[0].Content
	for _, want := range []string{"你是测试人格", "范围：私聊", "小明（身份：成员）"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing %q: %q", want, sys)
		}
	}

	msgs, err := db.RecentMessages(ctx, sess.ID, sess.Epoch, 10)
	if err != nil {
		t.Fatalf("recent: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[0].Content != "你好" || msgs[0].SenderName != "小明" ||
		msgs[1].Role != "assistant" || msgs[1].Content != "你好，世界" {
		t.Fatalf("transcript = %+v", msgs)
	}

	recs := u.all()
	if len(recs) != 1 {
		t.Fatalf("usage records = %d", len(recs))
	}
	rec := recs[0]
	if rec.SessionID != sess.ID || rec.ChannelID != "qq-main" || rec.Provider != "fake" || rec.Model != "deepseek-chat" ||
		rec.InputTokens != 10 || rec.OutputTokens != 4 || rec.CachedTokens != 2 || rec.IsError {
		t.Fatalf("usage record = %+v", rec)
	}
	if rt.DefaultModel() != "deepseek-chat" || len(rt.Models()) != 2 {
		t.Fatalf("catalog = %q %v", rt.DefaultModel(), rt.Models())
	}
}

func TestRuntimeStreamDisabledSkipsSink(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	p := &fakeProvider{name: "fake", script: []chatFunc{reply(
		agent.Chunk{DeltaText: "你好"},
		agent.Chunk{Done: true, Finish: "stop"},
	)}}
	sink := &sinkRec{}
	rt := agent.NewRuntime(agent.RuntimeOptions{Provider: p, DefaultModel: "m", Sessions: db, Logger: discard()})
	res, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "hi"}, sink)
	if err != nil || res.Text != "你好" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if sink.text.Len() != 0 {
		t.Fatalf("sink got %q with Stream=false", sink.text.String())
	}
}

func TestRuntimeToolLoopAndDeliver(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeGroup, "g1")
	reg := tool.NewRegistry()
	reg.Register(tool.QQSend{})
	weather := &fakeTool{name: "weather", minTier: auth.TierMember, scopes: []string{"group"}, res: tool.Result{Text: "晴 25度"}}
	reg.Register(weather)

	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(
			agent.Chunk{DeltaText: "稍等"},
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "call_send", Name: "qq_send", Arguments: `{"content":`}},
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, Arguments: `"马上来"}`}},
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 1, ID: "call_w", Name: "weather", Arguments: `{"city":"上海"}`}},
			agent.Chunk{Done: true, Finish: "tool_calls", Usage: &agent.Usage{InputTokens: 5, OutputTokens: 2}},
		),
		reply(
			agent.Chunk{DeltaText: "上海今天晴，25度。"},
			agent.Chunk{Done: true, Finish: "stop", Usage: &agent.Usage{InputTokens: 20, OutputTokens: 8}},
		),
	}}
	deliv := &fakeDeliverer{}
	u := &fakeUsage{}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, Deliverer: deliv, Usage: u,
		HistoryLimit: 10, MaxToolIterations: 3, ProcessingTimeout: time.Minute, Logger: discard(),
	})

	res, err := rt.Run(ctx, agent.RunRequest{
		Session: sess, SenderID: "u1", SenderName: "张三", Tier: auth.TierMember, Text: "上海天气？", MsgIdx: "REFIDX_9", MsgID: "msg-1",
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "上海今天晴，25度。" || res.Iterations != 2 {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage != (agent.Usage{InputTokens: 25, OutputTokens: 10}) {
		t.Fatalf("total usage = %+v", res.Usage)
	}

	if len(deliv.sent) != 1 {
		t.Fatalf("delivered = %+v", deliv.sent)
	}
	if deliv.channelID != "qq-main" {
		t.Fatalf("deliver channel = %q", deliv.channelID)
	}
	out := deliv.sent[0]
	if out.Text != "马上来" || out.Scope != channel.ScopeGroup || out.PeerID != "g1" || out.Kind != channel.OutKindText {
		t.Fatalf("outbound = %+v", out)
	}

	calls := weather.callList()
	if len(calls) != 1 || string(calls[0].Args) != `{"city":"上海"}` || calls[0].Tier != auth.TierMember ||
		calls[0].Scope != channel.ScopeGroup || calls[0].PeerID != "g1" || calls[0].SessionID != sess.ID || calls[0].SenderID != "u1" ||
		calls[0].MsgIdx != "REFIDX_9" || calls[0].MsgID != "msg-1" {
		t.Fatalf("weather calls = %+v", calls)
	}

	reqs := p.requests()
	if len(reqs) != 2 {
		t.Fatalf("chat calls = %d", len(reqs))
	}
	if len(reqs[1].Tools) != 2 || reqs[1].Tools[0].Name != "qq_send" || reqs[1].Tools[1].Name != "weather" {
		t.Fatalf("second req tools = %+v", reqs[1].Tools)
	}
	var asst *agent.Message
	toolResults := map[string]string{}
	for i := range reqs[1].Messages {
		m := &reqs[1].Messages[i]
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			asst = m
		}
		if m.Role == "tool" {
			toolResults[m.ToolCallID] = m.Content
		}
	}
	if asst == nil || len(asst.ToolCalls) != 2 || asst.ToolCalls[0].ID != "call_send" || asst.ToolCalls[0].Arguments != `{"content":"马上来"}` ||
		asst.ToolCalls[1].Name != "weather" {
		t.Fatalf("assistant tool call message = %+v", asst)
	}
	if toolResults["call_send"] != "已发送" || toolResults["call_w"] != "晴 25度" {
		t.Fatalf("tool results = %+v", toolResults)
	}

	msgs, _ := db.RecentMessages(ctx, sess.ID, sess.Epoch, 10)
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[1].Role != "assistant" || msgs[1].Content != "上海今天晴，25度。" {
		t.Fatalf("transcript = %+v", msgs)
	}
}

func TestRuntimeStrangerHasNoTools(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	reg := tool.NewRegistry()
	reg.Register(&fakeTool{name: "secret", minTier: auth.TierMember, scopes: []string{"both"}, res: tool.Result{Text: "x"}})
	p := &fakeProvider{name: "fake", script: []chatFunc{reply(
		agent.Chunk{DeltaText: "你好呀"},
		agent.Chunk{Done: true, Finish: "stop"},
	)}}
	rt := agent.NewRuntime(agent.RuntimeOptions{Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, Logger: discard()})
	res, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierStranger, Text: "hi"}, nil)
	if err != nil || res.Text != "你好呀" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if reqs := p.requests(); len(reqs[0].Tools) != 0 {
		t.Fatalf("stranger offered tools: %+v", reqs[0].Tools)
	}
}

func TestRuntimePresetPromptAndToolFilter(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	sess.Preset = "cat"
	reg := tool.NewRegistry()
	lookup := &fakeTool{name: "lookup", minTier: auth.TierMember, scopes: []string{"both"}, res: tool.Result{Text: "结果"}}
	secret := &fakeTool{name: "secret", minTier: auth.TierMember, scopes: []string{"both"}, res: tool.Result{Text: "x"}}
	reg.Register(lookup)
	reg.Register(secret)
	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "c1", Name: "secret", Arguments: `{}`}},
			agent.Chunk{Done: true, Finish: "tool_calls"},
		),
		reply(agent.Chunk{DeltaText: "完成"}, agent.Chunk{Done: true, Finish: "stop"}),
	}}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, Logger: discard(),
		Presets: map[string]agent.Preset{"cat": {Prompt: "用猫娘口吻回答", Tools: []string{"lookup"}}},
	})
	res, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "在吗"}, nil)
	if err != nil || res.Text != "完成" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	reqs := p.requests()
	if len(reqs) != 2 {
		t.Fatalf("chat calls = %d, want 2", len(reqs))
	}
	if sys := reqs[0].Messages[0].Content; !strings.Contains(sys, "[预设：cat]") || !strings.Contains(sys, "用猫娘口吻回答") {
		t.Fatalf("system missing preset prompt: %q", sys)
	}
	if len(reqs[0].Tools) != 1 || reqs[0].Tools[0].Name != "lookup" {
		t.Fatalf("preset tool filter = %+v", reqs[0].Tools)
	}
	if len(secret.callList()) != 0 {
		t.Fatalf("disallowed preset tool executed: %+v", secret.callList())
	}
	var toolResult string
	for _, m := range reqs[1].Messages {
		if m.Role == "tool" {
			toolResult = m.Content
		}
	}
	if !strings.Contains(toolResult, "not available in the current preset") {
		t.Fatalf("disallowed tool result = %q", toolResult)
	}

	// Empty session preset follows DefaultPreset.
	sess2, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u2")
	p2 := &fakeProvider{name: "fake", script: []chatFunc{
		reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}),
	}}
	rt2 := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p2, DefaultModel: "m", Sessions: db, Logger: discard(),
		Presets: map[string]agent.Preset{"default": {Prompt: "默认预设片段"}}, DefaultPreset: "default",
	})
	if _, err := rt2.Run(ctx, agent.RunRequest{Session: sess2, SenderID: "u2", Tier: auth.TierMember, Text: "hi"}, nil); err != nil {
		t.Fatalf("Run default preset: %v", err)
	}
	if sys := p2.requests()[0].Messages[0].Content; !strings.Contains(sys, "[预设：default]") || !strings.Contains(sys, "默认预设片段") {
		t.Fatalf("default preset not applied: %q", sys)
	}
}

func TestRuntimeStopCancelsInFlight(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	p := &fakeProvider{name: "fake", script: []chatFunc{hang()}}
	u := &fakeUsage{}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Usage: u, ProcessingTimeout: time.Minute, Logger: discard(),
	})

	type outcome struct {
		res agent.RunResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "长任务", Stream: true}, nil)
		done <- outcome{res, err}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !rt.Busy(sess.ID) {
		if time.Now().After(deadline) {
			t.Fatal("run never became busy")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !rt.Stop(sess.ID) {
		t.Fatal("Stop returned false for an active run")
	}
	var out outcome
	select {
	case out = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after Stop")
	}
	if out.err != nil || !out.res.Stopped || out.res.Text != "" {
		t.Fatalf("outcome = %+v", out)
	}
	if rt.Busy(sess.ID) || rt.Stop(sess.ID) {
		t.Fatal("runtime still busy after stop")
	}
	recs := u.all()
	if len(recs) != 1 || recs[0].IsError {
		t.Fatalf("usage records = %+v", recs)
	}
	msgs, _ := db.RecentMessages(ctx, sess.ID, sess.Epoch, 10)
	if len(msgs) != 1 || msgs[0].Role != "user" {
		t.Fatalf("transcript = %+v", msgs)
	}
}

func TestRuntimeProviderErrorAndTimeout(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")

	t.Run("provider error", func(t *testing.T) {
		p := &fakeProvider{name: "fake", script: []chatFunc{failChat(errors.New("dial tcp refused"))}}
		u := &fakeUsage{}
		rt := agent.NewRuntime(agent.RuntimeOptions{Provider: p, DefaultModel: "m", Sessions: db, Usage: u, Logger: discard()})
		res, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "hi"}, nil)
		if !errors.Is(err, agent.ErrProvider) {
			t.Fatalf("err = %v, want ErrProvider", err)
		}
		if res.Text != "" || res.Stopped {
			t.Fatalf("res = %+v", res)
		}
		if got := agent.FriendlyError(err); got != "模型服务暂时不可用，稍后再试。" {
			t.Fatalf("friendly = %q", got)
		}
		recs := u.all()
		if len(recs) != 1 || !recs[0].IsError {
			t.Fatalf("usage records = %+v", recs)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		p := &fakeProvider{name: "fake", script: []chatFunc{hang()}}
		rt := agent.NewRuntime(agent.RuntimeOptions{
			Provider: p, DefaultModel: "m", Sessions: db, ProcessingTimeout: 30 * time.Millisecond, Logger: discard(),
		})
		_, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "hi"}, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want DeadlineExceeded", err)
		}
		if !strings.Contains(agent.FriendlyError(err), "超时") {
			t.Fatalf("friendly = %q", agent.FriendlyError(err))
		}
	})

	t.Run("not configured", func(t *testing.T) {
		rt := agent.NewRuntime(agent.RuntimeOptions{Sessions: db, Logger: discard()})
		_, err := rt.Run(ctx, agent.RunRequest{Session: sess, Tier: auth.TierMember, Text: "hi"}, nil)
		if !errors.Is(err, agent.ErrNotConfigured) {
			t.Fatalf("err = %v, want ErrNotConfigured", err)
		}
		if !strings.Contains(agent.FriendlyError(err), "未配置") {
			t.Fatalf("friendly = %q", agent.FriendlyError(err))
		}
	})

	t.Run("friendly mapping", func(t *testing.T) {
		if got := agent.FriendlyError(context.Canceled); got != "已停止生成。" {
			t.Fatalf("canceled friendly = %q", got)
		}
		if got := agent.FriendlyError(errors.New("boom")); got != "出了点小问题，请稍后再试。" {
			t.Fatalf("generic friendly = %q", got)
		}
		if agent.FriendlyError(nil) != "" {
			t.Fatal("nil friendly should be empty")
		}
	})
}

func TestRuntimeHistoryEpochAndSummary(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeGroup, "g1")
	sess.Epoch = 1
	appendMsg := func(epoch int, role, senderID, senderName, content string) {
		t.Helper()
		if _, err := db.AppendMessage(ctx, session.Message{
			ChannelID: "qq-main", SessionID: sess.ID, Epoch: epoch, Role: role,
			SenderID: senderID, SenderName: senderName, Content: content,
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	appendMsg(0, "user", "u0", "旧人", "旧问题")
	appendMsg(0, "assistant", "assistant", "peanuts", "旧回答")
	appendMsg(1, "user", "u1", "小明", "上一句")
	appendMsg(1, "context", "u2", "阿强", "大家聊啥")
	appendMsg(1, "assistant", "assistant", "peanuts", "上句回答")
	appendMsg(1, "summary", "system", "", "摘要内容")

	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}),
	}}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, HistoryLimit: 10, Logger: discard(),
	})
	if _, err := rt.Run(ctx, agent.RunRequest{
		Session: sess, SenderID: "u9", SenderName: "小红", Tier: auth.TierMember, Text: "现在问",
	}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	msgs := p.requests()[0].Messages
	if len(msgs) != 6 {
		t.Fatalf("messages len = %d: %+v", len(msgs), msgs)
	}
	wantContents := []struct {
		role string
		text string
	}{
		{"system", ""},
		{"user", "[早前对话摘要]\n摘要内容"},
		{"user", "小明：上一句"},
		{"user", "[群聊背景] 阿强：大家聊啥"},
		{"assistant", "上句回答"},
		{"user", "现在问"},
	}
	for i, want := range wantContents {
		if msgs[i].Role != want.role {
			t.Errorf("msg[%d] role = %q, want %q", i, msgs[i].Role, want.role)
		}
		if want.text != "" && msgs[i].Content != want.text {
			t.Errorf("msg[%d] content = %q, want %q", i, msgs[i].Content, want.text)
		}
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, "旧问题") || strings.Contains(m.Content, "旧回答") {
			t.Fatalf("old epoch leaked into context: %+v", m)
		}
	}

	// HistoryLimit caps the number of loaded transcript messages.
	p2 := &fakeProvider{name: "fake", script: []chatFunc{
		reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}),
	}}
	rt2 := agent.NewRuntime(agent.RuntimeOptions{Provider: p2, DefaultModel: "m", Sessions: db, HistoryLimit: 2, Logger: discard()})
	if _, err := rt2.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u9", Tier: auth.TierMember, Text: "再问"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// system + active summary + last 2 regular messages + current user
	limited := p2.requests()[0].Messages
	if got := len(limited); got != 5 {
		t.Fatalf("limited messages len = %d: %+v", got, limited)
	}
	if limited[1].Content != "[早前对话摘要]\n摘要内容" || limited[2].Content != "小红：现在问" || limited[3].Content != "好" {
		t.Fatalf("limited messages order = %+v", limited)
	}
}

func TestRuntimeGroupHistoryMessageIDs(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	gsess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeGroup, "g1")
	appendMsg := func(sess session.Session, role, senderID, senderName, content, msgID string) {
		t.Helper()
		if _, err := db.AppendMessage(ctx, session.Message{
			ChannelID: "qq-main", SessionID: sess.ID, Epoch: sess.Epoch, Role: role,
			SenderID: senderID, SenderName: senderName, Content: content, MsgID: msgID,
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	appendMsg(gsess, "user", "u1", "小明", "上一句", "gm-1")
	appendMsg(gsess, "context", "u2", "阿强", "大家聊啥", "gm-2")
	appendMsg(gsess, "user", "u3", "小红", "没有ID", "")
	appendMsg(gsess, "assistant", "assistant", "peanuts", "上句回答", "am-1")

	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}),
	}}
	rt := agent.NewRuntime(agent.RuntimeOptions{Provider: p, DefaultModel: "m", Sessions: db, HistoryLimit: 10, Logger: discard()})
	if _, err := rt.Run(ctx, agent.RunRequest{
		Session: gsess, SenderID: "u9", SenderName: "小刚", Tier: auth.TierMember, Text: "现在问", MsgID: "gm-now",
	}, nil); err != nil {
		t.Fatalf("group Run: %v", err)
	}
	msgs := p.requests()[0].Messages
	want := []string{
		"小明：上一句（msg_id=gm-1）",
		"[群聊背景] 阿强：大家聊啥（msg_id=gm-2）",
		"小红：没有ID",
		"上句回答",
		"现在问",
	}
	if len(msgs) != 1+len(want) {
		t.Fatalf("group messages len = %d: %+v", len(msgs), msgs)
	}
	for i, w := range want {
		if msgs[i+1].Content != w {
			t.Errorf("group msg[%d] = %q, want %q", i+1, msgs[i+1].Content, w)
		}
	}

	csess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	appendMsg(csess, "user", "u1", "小明", "私聊消息", "cm-1")
	p2 := &fakeProvider{name: "fake", script: []chatFunc{
		reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}),
	}}
	rt2 := agent.NewRuntime(agent.RuntimeOptions{Provider: p2, DefaultModel: "m", Sessions: db, HistoryLimit: 10, Logger: discard()})
	if _, err := rt2.Run(ctx, agent.RunRequest{
		Session: csess, SenderID: "u1", SenderName: "小明", Tier: auth.TierMember, Text: "再问", MsgID: "cm-now",
	}, nil); err != nil {
		t.Fatalf("c2c Run: %v", err)
	}
	cmsgs := p2.requests()[0].Messages
	if len(cmsgs) != 3 || cmsgs[1].Content != "私聊消息" {
		t.Fatalf("c2c history should not include msg_id marker: %+v", cmsgs)
	}
}

func TestRuntimeModelOverrideAndToolIterationLimit(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")

	t.Run("session model override", func(t *testing.T) {
		s := sess
		s.Model = "deepseek-reasoner"
		p := &fakeProvider{name: "fake", script: []chatFunc{reply(agent.Chunk{DeltaText: "ok"}, agent.Chunk{Done: true})}}
		rt := agent.NewRuntime(agent.RuntimeOptions{Provider: p, DefaultModel: "deepseek-chat", Sessions: db, Logger: discard()})
		if _, err := rt.Run(ctx, agent.RunRequest{Session: s, SenderID: "u1", Tier: auth.TierMember, Text: "hi"}, nil); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if p.requests()[0].Model != "deepseek-reasoner" {
			t.Fatalf("model = %q", p.requests()[0].Model)
		}
	})

	t.Run("max tool iterations", func(t *testing.T) {
		reg := tool.NewRegistry()
		echo := &fakeTool{name: "echo", minTier: auth.TierMember, scopes: []string{"both"}, res: tool.Result{Text: "ok"}}
		reg.Register(echo)
		p := &fakeProvider{name: "fake", script: []chatFunc{
			reply(
				agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "c1", Name: "echo", Arguments: `{}`}},
				agent.Chunk{Done: true, Finish: "tool_calls"},
			),
			reply(
				agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "c2", Name: "echo", Arguments: `{}`}},
				agent.Chunk{Done: true, Finish: "tool_calls"},
			),
		}}
		rt := agent.NewRuntime(agent.RuntimeOptions{
			Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, MaxToolIterations: 1, Logger: discard(),
		})
		res, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "loop"}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Text != "（工具调用次数已达上限，未能完成请求）" || res.Iterations != 2 {
			t.Fatalf("res = %+v", res)
		}
		if calls := echo.callList(); len(calls) != 1 {
			t.Fatalf("echo calls = %d, want 1", len(calls))
		}
	})
}

func TestRuntimeTuningLive(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	live := agent.RuntimeTuning{}
	tuning := func() agent.RuntimeTuning { return live }

	t.Run("default model and models", func(t *testing.T) {
		live = agent.RuntimeTuning{}
		defer func() { live = agent.RuntimeTuning{} }()
		p := &fakeProvider{name: "fake", script: []chatFunc{
			reply(agent.Chunk{DeltaText: "ok"}, agent.Chunk{Done: true, Finish: "stop"}),
		}}
		rt := agent.NewRuntime(agent.RuntimeOptions{
			Provider: p, DefaultModel: "base", Models: []string{"base"}, Sessions: db, Tuning: tuning, Logger: discard(),
		})
		live = agent.RuntimeTuning{DefaultModel: "live-model", Models: []string{"live-model", "other"}}
		if got := rt.DefaultModel(); got != "live-model" {
			t.Fatalf("DefaultModel = %q", got)
		}
		if models := rt.Models(); len(models) != 2 || models[0] != "live-model" || models[1] != "other" {
			t.Fatalf("Models = %v", models)
		}
		if _, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "hi"}, nil); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := p.requests()[0].Model; got != "live-model" {
			t.Fatalf("request model = %q", got)
		}
		// Zero live values fall back to the startup baseline.
		live = agent.RuntimeTuning{}
		if got := rt.DefaultModel(); got != "base" {
			t.Fatalf("DefaultModel fallback = %q", got)
		}
		if models := rt.Models(); len(models) != 1 || models[0] != "base" {
			t.Fatalf("Models fallback = %v", models)
		}
	})

	t.Run("max tool iterations", func(t *testing.T) {
		live = agent.RuntimeTuning{MaxToolIterations: 1}
		defer func() { live = agent.RuntimeTuning{} }()
		reg := tool.NewRegistry()
		echo := &fakeTool{name: "echo", minTier: auth.TierMember, scopes: []string{"both"}, res: tool.Result{Text: "ok"}}
		reg.Register(echo)
		p := &fakeProvider{name: "fake", script: []chatFunc{
			reply(
				agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "c1", Name: "echo", Arguments: `{}`}},
				agent.Chunk{Done: true, Finish: "tool_calls"},
			),
			reply(
				agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "c2", Name: "echo", Arguments: `{}`}},
				agent.Chunk{Done: true, Finish: "tool_calls"},
			),
		}}
		rt := agent.NewRuntime(agent.RuntimeOptions{
			Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, MaxToolIterations: 8, Tuning: tuning, Logger: discard(),
		})
		res, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "loop"}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Text != "（工具调用次数已达上限，未能完成请求）" || res.Iterations != 2 {
			t.Fatalf("res = %+v", res)
		}
		if calls := echo.callList(); len(calls) != 1 {
			t.Fatalf("echo calls = %d, want 1", len(calls))
		}
	})

	t.Run("processing timeout", func(t *testing.T) {
		live = agent.RuntimeTuning{ProcessingTimeout: 30 * time.Millisecond}
		defer func() { live = agent.RuntimeTuning{} }()
		p := &fakeProvider{name: "fake", script: []chatFunc{hang()}}
		rt := agent.NewRuntime(agent.RuntimeOptions{
			Provider: p, DefaultModel: "m", Sessions: db, ProcessingTimeout: time.Minute, Tuning: tuning, Logger: discard(),
		})
		start := time.Now()
		_, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "hi"}, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("live timeout took %v", elapsed)
		}
	})

	t.Run("history limit", func(t *testing.T) {
		hs, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u-hist")
		for _, m := range []session.Message{
			{Role: "user", SenderID: "u-hist", SenderName: "小明", Content: "第一句"},
			{Role: "assistant", SenderID: "assistant", SenderName: "peanuts", Content: "第一答"},
			{Role: "user", SenderID: "u-hist", SenderName: "小明", Content: "第二句"},
			{Role: "assistant", SenderID: "assistant", SenderName: "peanuts", Content: "第二答"},
		} {
			m.ChannelID, m.SessionID = "qq-main", hs.ID
			if _, err := db.AppendMessage(ctx, m); err != nil {
				t.Fatalf("append: %v", err)
			}
		}
		live = agent.RuntimeTuning{HistoryLimit: 2}
		defer func() { live = agent.RuntimeTuning{} }()
		p := &fakeProvider{name: "fake", script: []chatFunc{
			reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}),
		}}
		rt := agent.NewRuntime(agent.RuntimeOptions{
			Provider: p, DefaultModel: "m", Sessions: db, HistoryLimit: 10, Tuning: tuning, Logger: discard(),
		})
		if _, err := rt.Run(ctx, agent.RunRequest{Session: hs, SenderID: "u-hist", Tier: auth.TierMember, Text: "现在问"}, nil); err != nil {
			t.Fatalf("Run: %v", err)
		}
		// system + last 2 loaded messages + current user
		msgs := p.requests()[0].Messages
		if len(msgs) != 4 {
			t.Fatalf("messages len = %d: %+v", len(msgs), msgs)
		}
		if msgs[1].Content != "第二句" || msgs[2].Content != "第二答" || msgs[3].Content != "现在问" {
			t.Fatalf("messages = %+v", msgs)
		}
	})
}

type stickerPersona struct {
	level string
	scope channel.Scope
}

func (p *stickerPersona) Load(ctx context.Context, scope channel.Scope) (persona.Prompt, error) {
	return p.LoadWithLevel(ctx, scope, persona.StickerNormal)
}

func (p *stickerPersona) LoadWithLevel(ctx context.Context, scope channel.Scope, level string) (persona.Prompt, error) {
	p.level = level
	p.scope = scope
	return persona.Prompt{System: "人格档位=" + level}, nil
}

func TestRuntimePassesStickerLevelToPersona(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeGroup, "g1")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	p := &fakeProvider{name: "fake", script: []chatFunc{reply(
		agent.Chunk{DeltaText: "好"},
		agent.Chunk{Done: true, Finish: "stop"},
	)}}
	pp := &stickerPersona{}
	level := persona.StickerQuiet
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "deepseek-chat", Sessions: db, Persona: pp,
		StickerLevel: func() string { return level },
		HistoryLimit: 10, MaxToolIterations: 3, ProcessingTimeout: time.Minute, Logger: discard(),
	})
	if _, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Text: "在吗"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if pp.level != persona.StickerQuiet || pp.scope != channel.ScopeGroup {
		t.Fatalf("persona call = level %q scope %q", pp.level, pp.scope)
	}
	reqs := p.requests()
	if len(reqs) != 1 || !strings.Contains(reqs[0].Messages[0].Content, "人格档位=quiet") {
		t.Fatalf("system prompt not rewritten: %+v", reqs)
	}

	// The level getter is consulted per turn, so changes apply immediately.
	level = persona.StickerActive
	p.script = append(p.script, reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}))
	if _, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Text: "再来"}, nil); err != nil {
		t.Fatalf("Run 2: %v", err)
	}
	if pp.level != persona.StickerActive {
		t.Fatalf("level after change = %q, want active", pp.level)
	}
	reqs = p.requests()
	if len(reqs) != 2 || !strings.Contains(reqs[1].Messages[0].Content, "人格档位=active") {
		t.Fatalf("second turn system prompt not updated: %+v", reqs)
	}
}

func TestRuntimeCompact(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	appendMsg := func(content string) {
		t.Helper()
		role := "user"
		if strings.HasPrefix(content, "m") {
			if n := int(content[1] - '0'); n%2 == 0 {
				role = "assistant"
			}
		}
		if _, err := db.AppendMessage(ctx, session.Message{
			ChannelID: "qq-main", SessionID: sess.ID, Epoch: sess.Epoch, Role: role, Content: content,
		}); err != nil {
			t.Fatalf("append %s: %v", content, err)
		}
	}
	for i := 1; i <= 6; i++ {
		appendMsg(fmt.Sprintf("m%d", i))
	}
	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(agent.Chunk{DeltaText: "压缩"}, agent.Chunk{DeltaText: "摘要"}, agent.Chunk{Done: true, Usage: &agent.Usage{InputTokens: 30, OutputTokens: 8}}),
		reply(agent.Chunk{DeltaText: "新摘要"}, agent.Chunk{Done: true}),
		reply(agent.Chunk{DeltaText: "ok"}, agent.Chunk{Done: true}),
	}}
	u := &fakeUsage{}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Usage: u,
		HistoryLimit: 10, Context: agent.ContextOptions{WindowTokens: 64000, CompressAtRatio: 0.75, KeepRecent: 2},
		Logger: discard(),
	})

	n, err := rt.Compact(ctx, sess)
	if err != nil || n != 4 {
		t.Fatalf("Compact = %d, %v", n, err)
	}
	if fresh, err := db.GetSession(ctx, sess.ID); err != nil || fresh.Epoch != 1 {
		t.Fatalf("session after compact = %+v, %v", fresh, err)
	} else {
		sess = fresh
	}
	reqs := p.requests()
	if len(reqs) != 1 || !reqs[0].Stream || reqs[0].Model != "m" || len(reqs[0].Messages) != 2 {
		t.Fatalf("compact request = %+v", reqs)
	}
	if !strings.Contains(reqs[0].Messages[0].Content, "摘要器") {
		t.Fatalf("compact system prompt = %q", reqs[0].Messages[0].Content)
	}
	transcript := reqs[0].Messages[1].Content
	for _, want := range []string{"m1", "m2", "m3", "m4"} {
		if !strings.Contains(transcript, want) {
			t.Errorf("transcript missing %q: %q", want, transcript)
		}
	}
	for _, notWant := range []string{"m5", "m6"} {
		if strings.Contains(transcript, notWant) {
			t.Errorf("transcript unexpectedly includes kept %q", notWant)
		}
	}
	if recs := u.all(); len(recs) != 1 || recs[0].InputTokens != 30 || recs[0].OutputTokens != 8 {
		t.Fatalf("compact usage records = %+v", recs)
	}
	active, err := db.EpochMessages(ctx, sess.ID, sess.Epoch)
	if err != nil {
		t.Fatalf("EpochMessages: %v", err)
	}
	if len(active) != 3 || active[0].Content != "m5" || active[1].Content != "m6" || active[2].Role != "summary" || active[2].Content != "压缩摘要" {
		t.Fatalf("active after first compact = %+v", active)
	}
	if old, _ := db.EpochMessages(ctx, sess.ID, 0); len(old) != 0 {
		t.Fatalf("old epoch after compact = %+v", old)
	}

	// Nothing older than KeepRecent: no provider call and no epoch change.
	if n2, err := rt.Compact(ctx, sess); err != nil || n2 != 0 {
		t.Fatalf("noop Compact = %d, %v", n2, err)
	}
	if len(p.requests()) != 1 {
		t.Fatalf("noop compact called provider: %d", len(p.requests()))
	}
	if fresh, _ := db.GetSession(ctx, sess.ID); fresh.Epoch != 1 {
		t.Fatalf("noop compact advanced epoch to %d", fresh.Epoch)
	}

	// Second compaction folds the existing summary plus newly old messages.
	appendMsg("m7")
	appendMsg("m8")
	if n3, err := rt.Compact(ctx, sess); err != nil || n3 != 2 {
		t.Fatalf("second Compact = %d, %v", n3, err)
	}
	if fresh, err := db.GetSession(ctx, sess.ID); err != nil || fresh.Epoch != 2 {
		t.Fatalf("session after second compact = %+v, %v", fresh, err)
	} else {
		sess = fresh
	}
	reqs = p.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests after second compact = %d", len(reqs))
	}
	transcript = reqs[1].Messages[1].Content
	if !strings.Contains(transcript, "[已有摘要]\n压缩摘要") || !strings.Contains(transcript, "m5") || !strings.Contains(transcript, "m6") {
		t.Fatalf("second transcript = %q", transcript)
	}
	if strings.Contains(transcript, "m7") || strings.Contains(transcript, "m8") {
		t.Fatalf("second transcript leaked kept messages: %q", transcript)
	}
	active, _ = db.EpochMessages(ctx, sess.ID, sess.Epoch)
	if len(active) != 3 || active[0].Content != "m7" || active[1].Content != "m8" || active[2].Content != "新摘要" {
		t.Fatalf("active after second compact = %+v", active)
	}
	if old, _ := db.EpochMessages(ctx, sess.ID, 1); len(old) != 0 {
		t.Fatalf("epoch 1 after second compact = %+v", old)
	}
	if recs := u.all(); len(recs) != 2 {
		t.Fatalf("usage records = %d, want 2", len(recs))
	}

	// Next Run renders the active summary before recent messages.
	if _, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "继续"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	reqs = p.requests()
	if len(reqs) != 3 {
		t.Fatalf("requests after run = %d", len(reqs))
	}
	runMsgs := reqs[2].Messages
	want := []struct{ role, content string }{
		{"system", ""},
		{"user", "[早前对话摘要]\n新摘要"},
		{"user", "m7"},
		{"assistant", "m8"},
		{"user", "继续"},
	}
	if len(runMsgs) != len(want) {
		t.Fatalf("run messages len = %d: %+v", len(runMsgs), runMsgs)
	}
	for i, w := range want {
		if runMsgs[i].Role != w.role || (w.content != "" && runMsgs[i].Content != w.content) {
			t.Errorf("run msg[%d] = %+v, want %+v", i, runMsgs[i], w)
		}
	}
}

func TestRuntimeAutoCompact(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	long := strings.Repeat("历史内容", 80)
	for i := 0; i < 4; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		if _, err := db.AppendMessage(ctx, session.Message{
			ChannelID: "qq-main", SessionID: sess.ID, Epoch: sess.Epoch, Role: role,
			Content: fmt.Sprintf("%s-%d", long, i),
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(agent.Chunk{DeltaText: "自动摘要"}, agent.Chunk{Done: true}),
		reply(agent.Chunk{DeltaText: "最终回复"}, agent.Chunk{Done: true}),
	}}
	var epochChanges []string
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, HistoryLimit: 10, Logger: discard(),
		Context:        agent.ContextOptions{WindowTokens: 200, CompressAtRatio: 0.5, KeepRecent: 1},
		OnEpochChanged: func(id string, epoch int) { epochChanges = append(epochChanges, fmt.Sprintf("%s:%d", id, epoch)) },
	})
	res, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "现在"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "最终回复" {
		t.Fatalf("result text = %q", res.Text)
	}
	if len(epochChanges) != 1 || epochChanges[0] != fmt.Sprintf("%s:1", sess.ID) {
		t.Fatalf("epoch changes = %v", epochChanges)
	}
	updated, err := db.GetSession(ctx, sess.ID)
	if err != nil || updated.Epoch != 1 {
		t.Fatalf("session after auto compact = %+v, %v", updated, err)
	}
	reqs := p.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want summary + chat", len(reqs))
	}
	if !strings.Contains(reqs[0].Messages[0].Content, "摘要器") {
		t.Fatalf("first request must be summary: %+v", reqs[0].Messages[0])
	}
	compactedInput := reqs[0].Messages[1].Content
	for _, want := range []string{"-0", "-1", "-2"} {
		if !strings.Contains(compactedInput, want) {
			t.Errorf("compacted input missing %q", want)
		}
	}
	if strings.Contains(compactedInput, "-3") {
		t.Errorf("compacted input included kept message -3")
	}
	runMsgs := reqs[1].Messages
	if len(runMsgs) != 4 {
		t.Fatalf("chat messages len = %d: %+v", len(runMsgs), runMsgs)
	}
	if !strings.Contains(runMsgs[1].Content, "[早前对话摘要]\n自动摘要") || !strings.Contains(runMsgs[2].Content, "-3") || runMsgs[3].Content != "现在" {
		t.Fatalf("chat messages after auto compact = %+v", runMsgs)
	}
	active, _ := db.EpochMessages(ctx, sess.ID, updated.Epoch)
	summaries := 0
	persistedNow := false
	for _, m := range active {
		if m.Role == "summary" {
			summaries++
		}
		if m.Role == "user" && m.Content == "现在" {
			persistedNow = true
		}
		if m.Epoch != 1 {
			t.Fatalf("active message epoch = %d: %+v", m.Epoch, m)
		}
	}
	if summaries != 1 || !persistedNow {
		t.Fatalf("active messages = %+v", active)
	}
	if old, _ := db.EpochMessages(ctx, sess.ID, 0); len(old) != 0 {
		t.Fatalf("old epoch active = %+v", old)
	}
}

func TestRuntimeContextUsage(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	appendMsg := func(role, content string) {
		t.Helper()
		if _, err := db.AppendMessage(ctx, session.Message{
			ChannelID: "qq-main", SessionID: sess.ID, Epoch: sess.Epoch, Role: role, Content: content,
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	appendMsg("user", "aaaa")
	appendMsg("user", "bbbb")
	appendMsg("user", "cccc")
	appendMsg("summary", "xy")
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: &fakeProvider{name: "fake"}, DefaultModel: "m", Sessions: db, HistoryLimit: 2, Logger: discard(),
		Context: agent.ContextOptions{WindowTokens: 1000, CompressAtRatio: 0.75, KeepRecent: 20},
	})
	used, limit := rt.ContextUsage(ctx, sess)
	if limit != 1000 {
		t.Fatalf("limit = %d, want 1000", limit)
	}
	if used != 22 {
		t.Fatalf("used = %d, want 22 (summary 12 + two 5-token messages)", used)
	}
	reset, err := db.ResetEpoch(ctx, sess.ID)
	if err != nil {
		t.Fatalf("ResetEpoch: %v", err)
	}
	if used, _ := rt.ContextUsage(ctx, reset); used != 0 {
		t.Fatalf("empty epoch used = %d, want 0", used)
	}
}

func TestRuntimeToolMediaFileLimit(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	reg := tool.NewRegistry()
	reg.Register(&fakeTool{
		name: "send_media", minTier: auth.TierMember, scopes: []string{"both"},
		res: tool.Result{
			Text: "sent",
			Deliver: []channel.Outbound{{
				Scope: channel.ScopeC2C, PeerID: "u1", Kind: channel.OutKindMedia,
				Media: &channel.OutMedia{Kind: "file", Path: "f.txt", Filename: "f.txt"},
			}},
		},
	})
	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "c1", Name: "send_media", Arguments: `{}`}},
			agent.Chunk{Done: true, Finish: "tool_calls"},
		),
		reply(
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "c2", Name: "send_media", Arguments: `{}`}},
			agent.Chunk{Done: true, Finish: "tool_calls"},
		),
		reply(agent.Chunk{DeltaText: "done"}, agent.Chunk{Done: true}),
	}}
	d := &fakeDeliverer{}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, Deliverer: d,
		MaxToolFiles: 1, MaxToolIterations: 5, Logger: discard(),
	})
	if _, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Tier: auth.TierMember, Text: "发两个"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(d.sent) != 1 {
		t.Fatalf("delivered media = %d, want 1 (limit MaxToolFiles=1): %+v", len(d.sent), d.sent)
	}
	reqs := p.requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(reqs))
	}
	var limitMsg string
	for _, m := range reqs[2].Messages {
		if m.Role == "tool" && m.ToolCallID == "c2" {
			limitMsg = m.Content
		}
	}
	if !strings.Contains(limitMsg, "单轮最多发送 1 个文件") {
		t.Fatalf("second tool result = %q", limitMsg)
	}
}

type fakeStickerCatalog struct {
	overview string
}

func (f fakeStickerCatalog) Overview() string { return f.overview }

func TestRuntimeStickerOverviewFollowsLevel(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeGroup, "g1")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}),
		reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}),
		reply(agent.Chunk{DeltaText: "好"}, agent.Chunk{Done: true, Finish: "stop"}),
	}}
	level := persona.StickerNormal
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "deepseek-chat", Sessions: db,
		Stickers:     fakeStickerCatalog{overview: "分类概览：开心（2 张）\n选图方式：用 sticker_send"},
		StickerLevel: func() string { return level },
		HistoryLimit: 10, MaxToolIterations: 3, ProcessingTimeout: time.Minute, Logger: discard(),
	})
	runTurn := func(sess session.Session) string {
		t.Helper()
		if _, err := rt.Run(ctx, agent.RunRequest{Session: sess, SenderID: "u1", Text: "在吗"}, nil); err != nil {
			t.Fatalf("Run: %v", err)
		}
		reqs := p.requests()
		return reqs[len(reqs)-1].Messages[0].Content
	}

	sys := runTurn(sess)
	if !strings.Contains(sys, "[梗图库]\n分类概览：开心（2 张）") {
		t.Fatalf("normal system prompt missing sticker overview: %q", sys)
	}
	if strings.Index(sys, "[梗图库]") > strings.Index(sys, "[当前会话]") {
		t.Fatalf("sticker overview must precede current-session block: %q", sys)
	}

	// off suppresses the overview and the persona rewrite still receives off.
	level = persona.StickerOff
	sys = runTurn(sess)
	if strings.Contains(sys, "[梗图库]") || strings.Contains(sys, "分类概览") {
		t.Fatalf("off must hide sticker overview: %q", sys)
	}

	// active brings it back on the next turn without restart.
	level = persona.StickerActive
	sys = runTurn(sess)
	if !strings.Contains(sys, "[梗图库]\n分类概览：开心（2 张）") {
		t.Fatalf("active system prompt missing sticker overview: %q", sys)
	}
}

type fakeMemory struct {
	mu      sync.Mutex
	queries []memory.Query
	res     memory.Result
	err     error
}

func (f *fakeMemory) Recall(ctx context.Context, q memory.Query) (memory.Result, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	res, err := f.res, f.err
	f.mu.Unlock()
	return res, err
}

func (f *fakeMemory) queryList() []memory.Query {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]memory.Query(nil), f.queries...)
}

func TestRuntimeMemoryPromptInjection(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	at := time.Date(2026, 4, 5, 6, 7, 0, 0, time.UTC)
	fm := &fakeMemory{res: memory.Result{
		Mode: memory.ModeKeyword,
		Hits: []memory.Hit{{
			Chunk:   memory.Chunk{ID: 1, Text: "小明：我喜欢吃草莓蛋糕\n助手：记住啦", CreatedAt: at},
			Sources: []string{memory.SourceKeyword},
		}},
	}}
	p := &fakeProvider{name: "fake", script: []chatFunc{reply(
		agent.Chunk{DeltaText: "草莓蛋糕"},
		agent.Chunk{Done: true, Finish: "stop"},
	)}}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "deepseek-chat", Models: []string{"deepseek-chat"},
		Sessions: db, Persona: fakePersona{prompt: persona.Prompt{System: "你是测试人格"}},
		Memory: fm, HistoryLimit: 10, MaxToolIterations: 3, ProcessingTimeout: time.Minute, Logger: discard(),
	})
	res, err := rt.Run(ctx, agent.RunRequest{
		Session: sess, SenderID: "u1", SenderName: "小明", Tier: auth.TierMember, Text: "我喜欢吃什么？", Stream: true,
	}, &sinkRec{})
	if err != nil || res.Text != "草莓蛋糕" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	qs := fm.queryList()
	if len(qs) != 1 {
		t.Fatalf("recall calls = %d", len(qs))
	}
	want := memory.Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "我喜欢吃什么？"}
	if qs[0] != want {
		t.Errorf("recall query = %+v, want %+v", qs[0], want)
	}
	reqs := p.requests()
	if len(reqs) != 1 {
		t.Fatalf("provider calls = %d", len(reqs))
	}
	sys := reqs[0].Messages[0].Content
	mi := strings.Index(sys, "<memory>")
	ci := strings.Index(sys, "[当前会话]")
	if mi < 0 || ci < 0 || mi > ci {
		t.Fatalf("memory block should appear before [当前会话]: %q", sys)
	}
	if !strings.Contains(sys, "</memory>") || !strings.Contains(sys, "我喜欢吃草莓蛋糕 / 助手：记住啦") {
		t.Errorf("memory block content = %q", sys)
	}
	if !strings.HasPrefix(sys, "你是测试人格") {
		t.Errorf("memory block should not replace persona: %q", sys)
	}
	if len(reqs[0].Messages) != 2 || reqs[0].Messages[1].Role != "user" || reqs[0].Messages[1].Content != "我喜欢吃什么？" {
		t.Errorf("messages = %+v", reqs[0].Messages)
	}
}

func TestRuntimeMemoryErrorAndEmptyOmitted(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, err := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeGroup, "g1")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	var logBuf strings.Builder
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	run := func(fm *fakeMemory) (string, error) {
		p := &fakeProvider{name: "fake", script: []chatFunc{reply(agent.Chunk{DeltaText: "ok"}, agent.Chunk{Done: true})}}
		rt := agent.NewRuntime(agent.RuntimeOptions{
			Provider: p, DefaultModel: "m", Models: []string{"m"}, Sessions: db,
			Persona: fakePersona{prompt: persona.Prompt{System: "人格"}},
			Memory:  fm, HistoryLimit: 10, MaxToolIterations: 2, ProcessingTimeout: time.Minute, Logger: logger,
		})
		if _, err := rt.Run(ctx, agent.RunRequest{
			Session: sess, SenderID: "u1", SenderName: "小明", Tier: auth.TierMember, Text: "在吗",
		}, &sinkRec{}); err != nil {
			return "", err
		}
		reqs := p.requests()
		if len(reqs) == 0 {
			return "", nil
		}
		return reqs[0].Messages[0].Content, nil
	}

	// recall error is tolerated and does not inject a block
	sys, err := run(&fakeMemory{err: errors.New("store exploded")})
	if err != nil {
		t.Fatalf("Run with failing memory: %v", err)
	}
	if strings.Contains(sys, "<memory>") {
		t.Errorf("failed recall should not inject memory: %q", sys)
	}
	if !strings.Contains(logBuf.String(), "memory recall failed") {
		t.Errorf("expected warning log, got %q", logBuf.String())
	}
	// empty hits, disabled and no-peer results inject nothing either
	for _, res := range []memory.Result{
		{},
		{Disabled: true, Hits: []memory.Hit{{Chunk: memory.Chunk{Text: "x"}}}},
		{NoPeer: true, Hits: []memory.Hit{{Chunk: memory.Chunk{Text: "x"}}}},
	} {
		logBuf.Reset()
		sys, err := run(&fakeMemory{res: res})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if strings.Contains(sys, "<memory>") {
			t.Errorf("result %+v should not inject memory: %q", res, sys)
		}
	}
	// group scope is forwarded to recall as-is
	fm := &fakeMemory{}
	if _, err := run(fm); err != nil {
		t.Fatalf("Run: %v", err)
	}
	qs := fm.queryList()
	if len(qs) != 1 || qs[0].Scope != channel.ScopeGroup || qs[0].PeerID != "g1" {
		t.Errorf("group recall query = %+v", qs)
	}
}

func TestRuntimeProactiveUsesOnlyQQSendAndSkipsPersistence(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	reg := tool.NewRegistry()
	reg.Register(tool.QQSend{})
	weather := &fakeTool{name: "weather", minTier: auth.TierMember, scopes: []string{"both"}, res: tool.Result{Text: "晴 25度"}}
	reg.Register(weather)

	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "call_send", Name: "qq_send", Arguments: `{"content":"在吗？想你了"}`}},
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 1, ID: "call_w", Name: "weather", Arguments: `{"city":"上海"}`}},
			agent.Chunk{Done: true, Finish: "tool_calls", Usage: &agent.Usage{InputTokens: 5, OutputTokens: 2}},
		),
		reply(
			agent.Chunk{DeltaText: "我不想发送这句"},
			agent.Chunk{Done: true, Finish: "stop", Usage: &agent.Usage{InputTokens: 20, OutputTokens: 8}},
		),
	}}
	deliv := &fakeDeliverer{}
	u := &fakeUsage{}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, Deliverer: deliv, Usage: u,
		Persona:      fakePersona{prompt: persona.Prompt{System: "你是测试人格"}},
		HistoryLimit: 10, MaxToolIterations: 3, ProcessingTimeout: time.Minute, Logger: discard(),
	})

	hint := "机会类型：随性（70 分）\n判定原因：随性冒出\n当前时间：2026-01-01 12:00"
	res, err := rt.Run(ctx, agent.RunRequest{
		Session: sess, SenderID: "system", SenderName: "peanuts", Tier: auth.TierOwner,
		Text: "请根据当前机会决定是否主动说点什么。", Proactive: true, ProactiveHint: hint,
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Delivered) != 1 || res.Delivered[0] != "在吗？想你了" {
		t.Fatalf("delivered = %+v", res.Delivered)
	}
	if res.Text != "我不想发送这句" {
		t.Fatalf("raw text = %q", res.Text)
	}
	if len(deliv.sent) != 1 {
		t.Fatalf("outbound = %+v", deliv.sent)
	}
	out := deliv.sent[0]
	if deliv.channelID != "qq-main" || out.Scope != channel.ScopeC2C || out.PeerID != "u1" || out.Text != "在吗？想你了" {
		t.Fatalf("outbound = %+v channel=%q", out, deliv.channelID)
	}
	if len(weather.callList()) != 0 {
		t.Fatalf("non qq_send tool executed: %+v", weather.callList())
	}

	reqs := p.requests()
	if len(reqs) != 2 {
		t.Fatalf("chat calls = %d", len(reqs))
	}
	if len(reqs[0].Tools) != 1 || reqs[0].Tools[0].Name != "qq_send" {
		t.Fatalf("proactive tool specs = %+v", reqs[0].Tools)
	}
	if len(reqs[1].Tools) != 1 || reqs[1].Tools[0].Name != "qq_send" {
		t.Fatalf("second request tool specs = %+v", reqs[1].Tools)
	}
	sys := reqs[0].Messages[0]
	if sys.Role != "system" || !strings.Contains(sys.Content, "你是测试人格") ||
		!strings.Contains(sys.Content, "[主动搭话]") || !strings.Contains(sys.Content, hint) ||
		!strings.Contains(sys.Content, "当前只有 qq_send 可用") {
		t.Fatalf("system prompt missing proactive block: %q", sys.Content)
	}
	last := reqs[0].Messages[len(reqs[0].Messages)-1]
	if last.Role != "user" || last.Content != "请根据当前机会决定是否主动说点什么。" {
		t.Fatalf("synthetic user message = %+v", last)
	}
	results := map[string]string{}
	for _, m := range reqs[1].Messages {
		if m.Role == "tool" {
			results[m.ToolCallID] = m.Content
		}
	}
	if results["call_send"] != "已发送" || !strings.Contains(results["call_w"], "not available in proactive mode") {
		t.Fatalf("tool results = %+v", results)
	}

	msgs, err := db.RecentMessages(ctx, sess.ID, sess.Epoch, 10)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("proactive turn persisted transcript rows: %+v err=%v", msgs, err)
	}
}

func TestRuntimeProactiveDeliversCardAndMedia(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	mediaDir := t.TempDir()
	pic := filepath.Join(mediaDir, "pic.png")
	if err := os.WriteFile(pic, []byte("PNG"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := tool.NewRegistry()
	reg.Register(tool.QQSend{MediaRoot: mediaDir})
	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "call_card", Name: "qq_send", Arguments: `{"card":{"title":"标题","description":"描述","url":"https://example.com/a","pic_url":"https://example.com/p.png"}}`}},
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 1, ID: "call_media", Name: "qq_send", Arguments: `{"content":"看图","media":{"path":"pic.png"}}`}},
			agent.Chunk{Done: true, Finish: "tool_calls"},
		),
		reply(
			agent.Chunk{DeltaText: "好的"},
			agent.Chunk{Done: true, Finish: "stop"},
		),
	}}
	deliv := &fakeDeliverer{}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, Deliverer: deliv,
		HistoryLimit: 10, MaxToolIterations: 3, ProcessingTimeout: time.Minute, Logger: discard(),
	})
	res, err := rt.Run(ctx, agent.RunRequest{
		Session: sess, SenderID: "system", SenderName: "peanuts", Tier: auth.TierOwner,
		Text: "请根据当前机会决定是否主动说点什么。", Proactive: true, ProactiveHint: "机会类型：随性（70 分）",
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	wantDelivered := []string{"[图文卡片] 标题", "[图片] pic.png"}
	if len(res.Delivered) != len(wantDelivered) || res.Delivered[0] != wantDelivered[0] || res.Delivered[1] != wantDelivered[1] {
		t.Fatalf("delivered = %+v, want %+v", res.Delivered, wantDelivered)
	}
	if len(deliv.sent) != 2 {
		t.Fatalf("outbound = %+v", deliv.sent)
	}
	cardOut := deliv.sent[0]
	if cardOut.Kind != channel.OutKindCard || cardOut.Card == nil || cardOut.Card.Title != "标题" || cardOut.Card.URL != "https://example.com/a" ||
		cardOut.Scope != channel.ScopeC2C || cardOut.PeerID != "u1" {
		t.Fatalf("card outbound = %+v", cardOut)
	}
	mediaOut := deliv.sent[1]
	if mediaOut.Kind != channel.OutKindMedia || mediaOut.Media == nil || mediaOut.Media.Kind != "image" ||
		mediaOut.Media.Path != pic || mediaOut.Media.Filename != "pic.png" || mediaOut.Text != "看图" {
		t.Fatalf("media outbound = %+v", mediaOut)
	}
	if msgs, _ := db.RecentMessages(ctx, sess.ID, sess.Epoch, 10); len(msgs) != 0 {
		t.Fatalf("transcript rows = %+v", msgs)
	}
}

func TestRuntimeProactiveSilenceSkipsDelivery(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	reg := tool.NewRegistry()
	reg.Register(tool.QQSend{})
	p := &fakeProvider{name: "fake", script: []chatFunc{reply(
		agent.Chunk{DeltaText: "今天不想说话"},
		agent.Chunk{Done: true, Finish: "stop"},
	)}}
	deliv := &fakeDeliverer{}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, Deliverer: deliv,
		HistoryLimit: 10, MaxToolIterations: 3, ProcessingTimeout: time.Minute, Logger: discard(),
	})
	res, err := rt.Run(ctx, agent.RunRequest{
		Session: sess, SenderID: "system", SenderName: "peanuts", Tier: auth.TierOwner,
		Text: "请根据当前机会决定是否主动说点什么。", Proactive: true, ProactiveHint: "机会类型：想你（70 分）",
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Delivered) != 0 || len(deliv.sent) != 0 {
		t.Fatalf("proactive silence delivered: %+v / %+v", res.Delivered, deliv.sent)
	}
	if msgs, _ := db.RecentMessages(ctx, sess.ID, sess.Epoch, 10); len(msgs) != 0 {
		t.Fatalf("transcript rows = %+v", msgs)
	}
}

func TestRuntimeRequireToolPersistsDeliveredAndDropsPlainText(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	sess, _ := db.GetOrCreateSession(ctx, "qq-main", channel.ScopeC2C, "u1")
	reg := tool.NewRegistry()
	reg.Register(tool.QQSend{})

	p := &fakeProvider{name: "fake", script: []chatFunc{
		reply(
			agent.Chunk{ToolCall: &agent.ToolCallDelta{Index: 0, ID: "call_send", Name: "qq_send", Arguments: `{"content":"工具回复"}`}},
			agent.Chunk{Done: true, Finish: "tool_calls", Usage: &agent.Usage{InputTokens: 5, OutputTokens: 2}},
		),
		reply(
			agent.Chunk{DeltaText: "这段普通文本不该被持久化"},
			agent.Chunk{Done: true, Finish: "stop", Usage: &agent.Usage{InputTokens: 20, OutputTokens: 8}},
		),
	}}
	deliv := &fakeDeliverer{}
	rt := agent.NewRuntime(agent.RuntimeOptions{
		Provider: p, DefaultModel: "m", Sessions: db, Tools: reg, Deliverer: deliv,
		Persona:      fakePersona{prompt: persona.Prompt{System: "你是测试人格"}},
		HistoryLimit: 10, MaxToolIterations: 3, ProcessingTimeout: time.Minute, Logger: discard(),
	})

	res, err := rt.Run(ctx, agent.RunRequest{
		Session: sess, SenderID: "u1", SenderName: "小明", Tier: auth.TierMember,
		Text: "必须用工具", RequireTool: true,
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Delivered) != 1 || res.Delivered[0] != "工具回复" {
		t.Fatalf("delivered = %+v", res.Delivered)
	}
	if len(deliv.sent) != 1 || deliv.sent[0].Text != "工具回复" {
		t.Fatalf("outbound = %+v", deliv.sent)
	}
	reqs := p.requests()
	if len(reqs) != 2 {
		t.Fatalf("chat calls = %d", len(reqs))
	}
	sys := reqs[0].Messages[0].Content
	if !strings.Contains(sys, "[发言方式]") || !strings.Contains(sys, "必须通过 qq_send") {
		t.Fatalf("system prompt missing tool-only instruction: %q", sys)
	}
	msgs, err := db.RecentMessages(ctx, sess.ID, sess.Epoch, 10)
	if err != nil {
		t.Fatalf("transcript: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[0].Content != "必须用工具" ||
		msgs[1].Role != "assistant" || msgs[1].Content != "工具回复" {
		t.Fatalf("transcript = %+v", msgs)
	}
}
