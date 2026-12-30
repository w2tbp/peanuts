package command_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/command"
	"peanuts/internal/session"
)

type fakeSessions struct {
	sessions   map[string]session.Session
	next       int
	resetCalls int
	setModels  []string
	setPresets []string
	getCalls   int
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{sessions: map[string]session.Session{}}
}

func (f *fakeSessions) GetOrCreate(ctx context.Context, key session.Key) (session.Session, error) {
	f.getCalls++
	if s, ok := f.sessions[key.String()]; ok {
		return s, nil
	}
	f.next++
	s := session.Session{ID: fmt.Sprintf("sess-%d", f.next), ChannelID: key.ChannelID, Scope: key.Scope, PeerID: key.PeerID}
	f.sessions[key.String()] = s
	return s, nil
}

func (f *fakeSessions) ResetEpoch(ctx context.Context, key session.Key) (session.Session, error) {
	s, err := f.GetOrCreate(ctx, key)
	if err != nil {
		return s, err
	}
	s.Epoch++
	f.resetCalls++
	f.sessions[key.String()] = s
	return s, nil
}

func (f *fakeSessions) SetModel(ctx context.Context, key session.Key, model string) (session.Session, error) {
	s, err := f.GetOrCreate(ctx, key)
	if err != nil {
		return s, err
	}
	s.Model = model
	f.setModels = append(f.setModels, model)
	f.sessions[key.String()] = s
	return s, nil
}

func (f *fakeSessions) SetPreset(ctx context.Context, key session.Key, preset string) (session.Session, error) {
	s, err := f.GetOrCreate(ctx, key)
	if err != nil {
		return s, err
	}
	s.Preset = preset
	f.setPresets = append(f.setPresets, preset)
	f.sessions[key.String()] = s
	return s, nil
}

type fakeRuntime struct {
	stopResult bool
	busy       bool
	stopped    []string
}

func (f *fakeRuntime) Stop(sessionID string) bool {
	f.stopped = append(f.stopped, sessionID)
	return f.stopResult
}

func (f *fakeRuntime) Busy(sessionID string) bool { return f.busy }

type fakeCatalog struct {
	def    string
	models []string
}

func (f fakeCatalog) DefaultModel() string { return f.def }
func (f fakeCatalog) Models() []string     { return f.models }

type fakePresets struct {
	def   string
	items []command.PresetInfo
}

func (f fakePresets) DefaultPreset() string         { return f.def }
func (f fakePresets) Presets() []command.PresetInfo { return f.items }

type fixture struct {
	router    *command.Router
	sess      *fakeSessions
	rt        *fakeRuntime
	replies   []string
	replyReqs []command.Request
	replyErr  error
	now       time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		sess: newFakeSessions(),
		rt:   &fakeRuntime{},
		now:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	f.router = command.NewRouter(command.Options{
		Sessions: f.sess,
		Runtime:  f.rt,
		Models:   fakeCatalog{def: "deepseek-chat", models: []string{"deepseek-chat", "deepseek-reasoner"}},
		Presets: fakePresets{def: "default", items: []command.PresetInfo{
			{Name: "default", Description: "日常"},
			{Name: "code", Description: "写代码"},
		}},
		Reply: func(ctx context.Context, req command.Request, text string) error {
			f.replies = append(f.replies, text)
			f.replyReqs = append(f.replyReqs, req)
			return f.replyErr
		},
		Health: func(channelID string) channel.Health { return channel.Health{State: "connected"} },
		Now:    func() time.Time { return f.now },
		Logger: slog.New(slog.DiscardHandler),
	})
	command.RegisterBuiltins(f.router)
	return f
}

func (f *fixture) req(text string, tier auth.Tier) command.Request {
	return command.Request{
		Text:       text,
		ChannelID:  "qq-main",
		Scope:      channel.ScopeGroup,
		PeerID:     "g1",
		SenderID:   "u1",
		Tier:       tier,
		ReplyRef:   &channel.ReplyRef{MsgID: "m1"},
		ReceivedAt: f.now.Add(-100 * time.Millisecond),
	}
}

func (f *fixture) lastReply() string {
	if len(f.replies) == 0 {
		return ""
	}
	return f.replies[len(f.replies)-1]
}

func TestUnknownAndNonSlashFallThrough(t *testing.T) {
	f := newFixture(t)
	for _, text := range []string{"hello", "/", "/   ", "/unknown arg", " /foo"} {
		handled, err := f.router.Execute(context.Background(), f.req(text, auth.TierMember))
		if err != nil {
			t.Fatalf("%q: err = %v", text, err)
		}
		if handled {
			t.Errorf("%q should not be handled", text)
		}
	}
	if len(f.replies) != 0 {
		t.Fatalf("unexpected replies: %v", f.replies)
	}
}

func TestNewAliasesResetEpoch(t *testing.T) {
	f := newFixture(t)
	for i, alias := range []string{"/new", "/reset", "/clear", " /NEW "} {
		handled, err := f.router.Execute(context.Background(), f.req(alias, auth.TierMember))
		if err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", alias, handled, err)
		}
		if !strings.Contains(f.lastReply(), fmt.Sprintf("epoch %d", i+1)) {
			t.Fatalf("%s reply = %q", alias, f.lastReply())
		}
	}
	if f.sess.resetCalls != 4 {
		t.Fatalf("reset calls = %d, want 4", f.sess.resetCalls)
	}
	if len(f.replyReqs) == 0 || f.replyReqs[0].ReplyRef == nil || f.replyReqs[0].ReplyRef.MsgID != "m1" {
		t.Fatalf("reply request lost ReplyRef: %+v", f.replyReqs)
	}
}

func TestStopCommand(t *testing.T) {
	f := newFixture(t)
	f.rt.stopResult = true
	handled, err := f.router.Execute(context.Background(), f.req("/stop", auth.TierMember))
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if !strings.Contains(f.lastReply(), "已停止") {
		t.Fatalf("reply = %q", f.lastReply())
	}
	if len(f.rt.stopped) != 1 || f.rt.stopped[0] != "sess-1" {
		t.Fatalf("stopped = %v", f.rt.stopped)
	}

	f.rt.stopResult = false
	if handled, _ := f.router.Execute(context.Background(), f.req("/stop", auth.TierMember)); !handled {
		t.Fatal("stop should be handled")
	}
	if !strings.Contains(f.lastReply(), "没有正在生成") {
		t.Fatalf("reply = %q", f.lastReply())
	}
}

func TestModelViewAndSwitch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// Member can view.
	if handled, _ := f.router.Execute(ctx, f.req("/model", auth.TierMember)); !handled {
		t.Fatal("model view not handled")
	}
	view := f.lastReply()
	if !strings.Contains(view, "deepseek-chat（默认）") || !strings.Contains(view, "deepseek-reasoner") || !strings.Contains(view, "仅主人") {
		t.Fatalf("member view = %q", view)
	}

	// Member cannot switch.
	f.router.Execute(ctx, f.req("/model deepseek-reasoner", auth.TierMember))
	if !strings.Contains(f.lastReply(), "权限不足") || len(f.sess.setModels) != 0 {
		t.Fatalf("member switch reply=%q setModels=%v", f.lastReply(), f.sess.setModels)
	}

	// Owner switches.
	f.router.Execute(ctx, f.req("/model deepseek-reasoner", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "deepseek-reasoner") {
		t.Fatalf("owner switch reply = %q", f.lastReply())
	}
	if len(f.sess.setModels) != 1 || f.sess.setModels[0] != "deepseek-reasoner" {
		t.Fatalf("setModels = %v", f.sess.setModels)
	}

	// View now shows the override.
	f.router.Execute(ctx, f.req("/model", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "deepseek-reasoner（会话覆盖）") {
		t.Fatalf("override view = %q", f.lastReply())
	}

	// Unknown model is rejected without a write.
	f.router.Execute(ctx, f.req("/model bogus", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "未知模型") {
		t.Fatalf("unknown model reply = %q", f.lastReply())
	}
	if len(f.sess.setModels) != 1 {
		t.Fatalf("bogus model reached SetModel: %v", f.sess.setModels)
	}

	// "default" clears the override.
	f.router.Execute(ctx, f.req("/model default", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "默认模型") {
		t.Fatalf("reset reply = %q", f.lastReply())
	}
	if len(f.sess.setModels) != 2 || f.sess.setModels[1] != "" {
		t.Fatalf("setModels = %v", f.sess.setModels)
	}
}

func TestStatusPingHelp(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	f.router.Execute(ctx, f.req("/status", auth.TierMember))
	st := f.lastReply()
	for _, want := range []string{"会话：sess-1", "epoch 0", "deepseek-chat（默认）", "空闲", "member"} {
		if !strings.Contains(st, want) {
			t.Errorf("status missing %q: %q", want, st)
		}
	}
	f.rt.busy = true
	f.router.Execute(ctx, f.req("/bot-status", auth.TierMember))
	if !strings.Contains(f.lastReply(), "生成中") {
		t.Fatalf("busy status = %q", f.lastReply())
	}

	f.router.Execute(ctx, f.req("/ping", auth.TierMember))
	ping := f.lastReply()
	if !strings.Contains(ping, "pong") || !strings.Contains(ping, "100ms") || !strings.Contains(ping, "通道 connected") {
		t.Fatalf("ping = %q", ping)
	}

	f.router.Execute(ctx, f.req("/help", auth.TierMember))
	help := f.lastReply()
	for _, want := range []string{"/new", "/stop", "/model", "/preset", "/status", "/ping", "/help"} {
		if !strings.Contains(help, want) {
			t.Errorf("help missing %q: %q", want, help)
		}
	}
}

func TestPresetViewAndSwitch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// Member can view current + available presets.
	if handled, _ := f.router.Execute(ctx, f.req("/preset", auth.TierMember)); !handled {
		t.Fatal("preset view not handled")
	}
	view := f.lastReply()
	for _, want := range []string{"当前预设：default（默认）", "default（默认） — 日常", "code — 写代码", "仅主人"} {
		if !strings.Contains(view, want) {
			t.Errorf("member view missing %q: %q", want, view)
		}
	}

	// Member cannot switch.
	f.router.Execute(ctx, f.req("/preset code", auth.TierMember))
	if !strings.Contains(f.lastReply(), "权限不足") || len(f.sess.setPresets) != 0 {
		t.Fatalf("member switch reply=%q setPresets=%v", f.lastReply(), f.sess.setPresets)
	}

	// Owner switches to a known preset.
	f.router.Execute(ctx, f.req("/preset code", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "已切换当前会话预设为 code") {
		t.Fatalf("owner switch reply = %q", f.lastReply())
	}
	if len(f.sess.setPresets) != 1 || f.sess.setPresets[0] != "code" {
		t.Fatalf("setPresets = %v", f.sess.setPresets)
	}

	// View reflects the per-session override.
	f.router.Execute(ctx, f.req("/preset", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "当前预设：code（会话覆盖）") {
		t.Fatalf("override view = %q", f.lastReply())
	}

	// Unknown preset is rejected without a write.
	f.router.Execute(ctx, f.req("/preset bogus", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "未知预设") {
		t.Fatalf("unknown preset reply = %q", f.lastReply())
	}
	if len(f.sess.setPresets) != 1 {
		t.Fatalf("bogus preset reached SetPreset: %v", f.sess.setPresets)
	}

	// reset/default clears the override.
	f.router.Execute(ctx, f.req("/preset reset", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "已恢复默认预设（default）") {
		t.Fatalf("reset reply = %q", f.lastReply())
	}
	if len(f.sess.setPresets) != 2 || f.sess.setPresets[1] != "" {
		t.Fatalf("setPresets = %v", f.sess.setPresets)
	}
}

func TestStrangerDeniedAndHelpFiltered(t *testing.T) {
	f := newFixture(t)
	handled, err := f.router.Execute(context.Background(), f.req("/new", auth.TierStranger))
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if !strings.Contains(f.lastReply(), "权限不足") || f.sess.resetCalls != 0 {
		t.Fatalf("stranger reply=%q resetCalls=%d", f.lastReply(), f.sess.resetCalls)
	}
	if help := f.router.Help(auth.TierStranger); strings.Contains(help, "/new") {
		t.Fatalf("stranger help leaks commands: %q", help)
	}
}

func TestReplyErrorDoesNotFailCommand(t *testing.T) {
	f := newFixture(t)
	f.replyErr = errors.New("network down")
	handled, err := f.router.Execute(context.Background(), f.req("/ping", auth.TierMember))
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
}
