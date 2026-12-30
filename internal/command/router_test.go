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
	"peanuts/internal/usage"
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
	stopResult   bool
	busy         bool
	stopped      []string
	compactN     int
	compactErr   error
	compacts     []session.Session
	contextUsed  int
	contextLimit int
	contextCalls []session.Session
}

func (f *fakeRuntime) Stop(sessionID string) bool {
	f.stopped = append(f.stopped, sessionID)
	return f.stopResult
}

func (f *fakeRuntime) Busy(sessionID string) bool { return f.busy }

func (f *fakeRuntime) Compact(ctx context.Context, sess session.Session) (int, error) {
	f.compacts = append(f.compacts, sess)
	return f.compactN, f.compactErr
}

func (f *fakeRuntime) ContextUsage(ctx context.Context, sess session.Session) (int, int) {
	f.contextCalls = append(f.contextCalls, sess)
	return f.contextUsed, f.contextLimit
}

type fakeUsageStats struct {
	totals usage.Totals
	err    error
	calls  []string
}

func (f *fakeUsageStats) SessionTotals(ctx context.Context, sessionID string) (usage.Totals, error) {
	f.calls = append(f.calls, sessionID)
	return f.totals, f.err
}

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

type forgetCall struct {
	channelID string
	scope     channel.Scope
	peerID    string
	mode      string
}

type fakeForgetter struct {
	calls []forgetCall
	res   command.ForgetResult
	err   error
}

func (f *fakeForgetter) ForgetPeer(_ context.Context, channelID string, scope channel.Scope, peerID, mode string) (command.ForgetResult, error) {
	f.calls = append(f.calls, forgetCall{channelID: channelID, scope: scope, peerID: peerID, mode: mode})
	return f.res, f.err
}

type silentCall struct {
	channelID string
	scope     channel.Scope
	peerID    string
	until     time.Time
}

type rhythmCall struct {
	channelID string
	scope     channel.Scope
	peerID    string
	rhythm    string
}

type fakeGroupState struct {
	silentCalls []silentCall
	rhythmCalls []rhythmCall
	err         error
}

func (f *fakeGroupState) SetSilentUntil(_ context.Context, channelID string, scope channel.Scope, peerID string, until time.Time) error {
	if f.err != nil {
		return f.err
	}
	f.silentCalls = append(f.silentCalls, silentCall{channelID: channelID, scope: scope, peerID: peerID, until: until})
	return nil
}

func (f *fakeGroupState) SetRhythm(_ context.Context, channelID string, scope channel.Scope, peerID, rhythm string) error {
	if f.err != nil {
		return f.err
	}
	f.rhythmCalls = append(f.rhythmCalls, rhythmCall{channelID: channelID, scope: scope, peerID: peerID, rhythm: rhythm})
	return nil
}

type fixture struct {
	router    *command.Router
	sess      *fakeSessions
	rt        *fakeRuntime
	usage     *fakeUsageStats
	forget    *fakeForgetter
	groups    *fakeGroupState
	replies   []string
	replyReqs []command.Request
	replyErr  error
	now       time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		sess:   newFakeSessions(),
		rt:     &fakeRuntime{contextUsed: 1600, contextLimit: 64000},
		usage:  &fakeUsageStats{totals: usage.Totals{InputTokens: 100, OutputTokens: 20, CachedTokens: 5, Turns: 2}},
		forget: &fakeForgetter{res: command.ForgetResult{Chunks: 2, Facts: 1}},
		groups: &fakeGroupState{},
		now:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	f.router = command.NewRouter(command.Options{
		Sessions: f.sess,
		Runtime:  f.rt,
		Models:   fakeCatalog{def: "deepseek-chat", models: []string{"deepseek-chat", "deepseek-reasoner"}},
		Presets: fakePresets{def: "default", items: []command.PresetInfo{
			{Name: "default", Description: "日常"},
			{Name: "code", Description: "写代码"},
		}},
		Usage:  f.usage,
		Forget: f.forget,
		Groups: f.groups,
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

func (f *fixture) c2cReq(text string, tier auth.Tier) command.Request {
	req := f.req(text, tier)
	req.Scope = channel.ScopeC2C
	req.PeerID = "u1"
	return req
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
	for _, want := range []string{
		"会话：sess-1", "epoch 0", "deepseek-chat（默认）", "预设：default（默认）",
		"用量：累计输入 100 / 输出 20 / 缓存 5 tokens（2 轮）",
		"上下文：约 1600 / 64000 tokens（2.5%）",
		"空闲", "member",
	} {
		if !strings.Contains(st, want) {
			t.Errorf("status missing %q: %q", want, st)
		}
	}
	if len(f.usage.calls) != 1 || f.usage.calls[0] != "sess-1" {
		t.Fatalf("usage calls = %v", f.usage.calls)
	}
	if len(f.rt.contextCalls) != 1 || f.rt.contextCalls[0].ID != "sess-1" {
		t.Fatalf("context calls = %+v", f.rt.contextCalls)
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
	for _, want := range []string{"/new", "/compact", "/stop", "/model", "/preset", "/status", "/forget", "/ping", "/help"} {
		if !strings.Contains(help, want) {
			t.Errorf("help missing %q: %q", want, help)
		}
	}
}

func TestForgetCommandModesAndPermissions(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// Group members may not forget; admins/owners may.
	if _, err := f.router.Execute(ctx, f.req("/forget", auth.TierMember)); err != nil {
		t.Fatalf("group member forget err = %v", err)
	}
	if !strings.Contains(f.lastReply(), "权限不足") || len(f.forget.calls) != 0 {
		t.Fatalf("group member reply=%q calls=%v", f.lastReply(), f.forget.calls)
	}

	// Private chat member defaults to break mode.
	if _, err := f.router.Execute(ctx, f.c2cReq("/forget", auth.TierMember)); err != nil {
		t.Fatalf("c2c forget err = %v", err)
	}
	reply := f.lastReply()
	if !strings.Contains(reply, "已断链") || !strings.Contains(reply, "共处理 3 条") {
		t.Fatalf("break reply = %q", reply)
	}
	if len(f.forget.calls) != 1 {
		t.Fatalf("calls = %+v", f.forget.calls)
	}
	if got := f.forget.calls[0]; got != (forgetCall{channelID: "qq-main", scope: channel.ScopeC2C, peerID: "u1", mode: "break"}) {
		t.Errorf("break call = %+v", got)
	}

	// Group admin archive.
	f.router.Execute(ctx, f.req("/forget archive", auth.TierAdmin))
	if !strings.Contains(f.lastReply(), "已归档") || !strings.Contains(f.lastReply(), "共处理 3 条") {
		t.Fatalf("archive reply = %q", f.lastReply())
	}
	if got := f.forget.calls[len(f.forget.calls)-1]; got.mode != "archive" || got.scope != channel.ScopeGroup || got.peerID != "g1" {
		t.Errorf("archive call = %+v", got)
	}

	// delete requires explicit confirm and does not call Forgetter yet.
	calls := len(f.forget.calls)
	f.router.Execute(ctx, f.req("/forget delete", auth.TierAdmin))
	if !strings.Contains(f.lastReply(), "危险操作") || !strings.Contains(f.lastReply(), "/forget delete confirm") {
		t.Fatalf("delete warning = %q", f.lastReply())
	}
	if len(f.forget.calls) != calls {
		t.Errorf("unconfirmed delete reached forgetter")
	}
	f.router.Execute(ctx, f.req("/forget delete confirm", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "已彻底删除") || !strings.Contains(f.lastReply(), "共 3 条") {
		t.Fatalf("delete reply = %q", f.lastReply())
	}
	if got := f.forget.calls[len(f.forget.calls)-1]; got.mode != "delete" {
		t.Errorf("delete call = %+v", got)
	}

	// Unknown mode or stray args return usage without calling Forgetter.
	calls = len(f.forget.calls)
	for _, text := range []string{"/forget nuke", "/forget archive confirm", "/forget delete confirm extra"} {
		f.router.Execute(ctx, f.req(text, auth.TierOwner))
		if !strings.Contains(f.lastReply(), "用法") {
			t.Errorf("%q reply = %q", text, f.lastReply())
		}
	}
	if len(f.forget.calls) != calls {
		t.Errorf("usage errors reached forgetter")
	}

	// Errors surface through the router's failure reply.
	f.forget.err = errors.New("db down")
	f.router.Execute(ctx, f.req("/forget", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "命令 /forget 执行失败") {
		t.Errorf("error reply = %q", f.lastReply())
	}

	// Missing Forgetter is reported as unavailable.
	var got string
	r := command.NewRouter(command.Options{
		Reply: func(_ context.Context, _ command.Request, text string) error {
			got = text
			return nil
		},
		Logger: slog.New(slog.DiscardHandler),
	})
	command.RegisterBuiltins(r)
	handled, err := r.Execute(ctx, f.c2cReq("/forget", auth.TierMember))
	if err != nil || !handled || !strings.Contains(got, "不可用") {
		t.Errorf("nil forgetter handled=%v err=%v reply=%q", handled, err, got)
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

func TestCompactCommand(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	f.rt.compactN = 3
	handled, err := f.router.Execute(ctx, f.req("/compact", auth.TierMember))
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if !strings.Contains(f.lastReply(), "已压缩 3 条历史记录") {
		t.Fatalf("reply = %q", f.lastReply())
	}
	if len(f.rt.compacts) != 1 || f.rt.compacts[0].ID != "sess-1" {
		t.Fatalf("compacts = %+v", f.rt.compacts)
	}

	f.rt.busy = true
	f.router.Execute(ctx, f.req("/compact", auth.TierMember))
	if !strings.Contains(f.lastReply(), "正在生成中，无法压缩") {
		t.Fatalf("busy reply = %q", f.lastReply())
	}
	if len(f.rt.compacts) != 1 {
		t.Fatalf("busy compact should not invoke runtime: %+v", f.rt.compacts)
	}

	f.rt.busy = false
	f.rt.compactN = 0
	f.router.Execute(ctx, f.req("/compact", auth.TierMember))
	if !strings.Contains(f.lastReply(), "没有可压缩的历史") {
		t.Fatalf("noop reply = %q", f.lastReply())
	}

	f.rt.compactErr = errors.New("provider down")
	handled, err = f.router.Execute(ctx, f.req("/compact", auth.TierMember))
	if err != nil || !handled {
		t.Fatalf("error path handled=%v err=%v", handled, err)
	}
	if !strings.Contains(f.lastReply(), "命令 /compact 执行失败：provider down") {
		t.Fatalf("error reply = %q", f.lastReply())
	}

	f.rt.compactErr = nil
	before := len(f.rt.compacts)
	f.router.Execute(ctx, f.req("/compact", auth.TierStranger))
	if !strings.Contains(f.lastReply(), "权限不足") || len(f.rt.compacts) != before {
		t.Fatalf("stranger reply=%q compacts=%d", f.lastReply(), len(f.rt.compacts))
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

func TestSilentCommand(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// Members are rejected by MinTier.
	if _, err := f.router.Execute(ctx, f.req("/silent 30", auth.TierMember)); err != nil {
		t.Fatalf("member silent err = %v", err)
	}
	if !strings.Contains(f.lastReply(), "权限不足") || len(f.groups.silentCalls) != 0 {
		t.Fatalf("member reply=%q calls=%v", f.lastReply(), f.groups.silentCalls)
	}

	// Admin in a group sets the mute until now+N minutes.
	if _, err := f.router.Execute(ctx, f.req("/silent 30", auth.TierAdmin)); err != nil {
		t.Fatalf("admin silent err = %v", err)
	}
	reply := f.lastReply()
	wantUntil := f.now.Add(30 * time.Minute)
	if !strings.Contains(reply, "已开启群静音 30 分钟") || !strings.Contains(reply, wantUntil.Format("2006-01-02 15:04")) {
		t.Fatalf("silent reply = %q", reply)
	}
	if len(f.groups.silentCalls) != 1 {
		t.Fatalf("silent calls = %+v", f.groups.silentCalls)
	}
	if got := f.groups.silentCalls[0]; got.channelID != "qq-main" || got.scope != channel.ScopeGroup || got.peerID != "g1" || !got.until.Equal(wantUntil) {
		t.Fatalf("silent call = %+v", got)
	}

	// No args and 0 both lift the mute.
	if _, err := f.router.Execute(ctx, f.req("/silent", auth.TierOwner)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.lastReply(), "已解除群静音") || len(f.groups.silentCalls) != 2 || !f.groups.silentCalls[1].until.IsZero() {
		t.Fatalf("lift reply=%q calls=%+v", f.lastReply(), f.groups.silentCalls)
	}
	if _, err := f.router.Execute(ctx, f.req("/silent 0", auth.TierOwner)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.lastReply(), "已解除群静音") || len(f.groups.silentCalls) != 3 || !f.groups.silentCalls[2].until.IsZero() {
		t.Fatalf("zero lift reply=%q calls=%+v", f.lastReply(), f.groups.silentCalls)
	}

	// Invalid or oversized durations never reach GroupState.
	calls := len(f.groups.silentCalls)
	for _, text := range []string{"/silent abc", "/silent -5", "/silent 1.5"} {
		f.router.Execute(ctx, f.req(text, auth.TierOwner))
		if !strings.Contains(f.lastReply(), "用法") {
			t.Errorf("%q reply = %q", text, f.lastReply())
		}
	}
	f.router.Execute(ctx, f.req("/silent 10081", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "最多 7 天") || !strings.Contains(f.lastReply(), "10080") {
		t.Errorf("oversize reply = %q", f.lastReply())
	}
	if len(f.groups.silentCalls) != calls {
		t.Errorf("invalid durations reached GroupState: %+v", f.groups.silentCalls)
	}
	// 7 days exactly is accepted.
	if _, err := f.router.Execute(ctx, f.req("/silent 10080", auth.TierOwner)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.lastReply(), "已开启群静音 10080 分钟") {
		t.Errorf("max silent reply = %q", f.lastReply())
	}

	// C2C is rejected before touching GroupState.
	calls = len(f.groups.silentCalls)
	f.router.Execute(ctx, f.c2cReq("/silent 5", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "仅在群聊中可用") || len(f.groups.silentCalls) != calls {
		t.Fatalf("c2c reply=%q calls=%d", f.lastReply(), len(f.groups.silentCalls))
	}

	// A storage failure surfaces as a command failure reply.
	f.groups.err = errors.New("db down")
	if _, err := f.router.Execute(ctx, f.req("/silent 5", auth.TierOwner)); err != nil {
		t.Fatalf("storage error should be reported via reply, err=%v", err)
	}
	if !strings.Contains(f.lastReply(), "命令 /silent 执行失败：db down") {
		t.Fatalf("storage failure reply = %q", f.lastReply())
	}
}

func TestRhythmCommands(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// Members cannot change the rhythm.
	f.router.Execute(ctx, f.req("/quiet", auth.TierMember))
	if !strings.Contains(f.lastReply(), "权限不足") || len(f.groups.rhythmCalls) != 0 {
		t.Fatalf("member reply=%q calls=%+v", f.lastReply(), f.groups.rhythmCalls)
	}

	for _, tc := range []struct {
		text   string
		rhythm string
		want   string
	}{
		{"/quiet", "quiet", "安静"},
		{"/normal", "normal", "正常"},
		{"/chatty", "chatty", "活跃"},
	} {
		if _, err := f.router.Execute(ctx, f.req(tc.text, auth.TierAdmin)); err != nil {
			t.Fatalf("%s err = %v", tc.text, err)
		}
		if !strings.Contains(f.lastReply(), tc.want) {
			t.Errorf("%s reply = %q", tc.text, f.lastReply())
		}
		got := f.groups.rhythmCalls[len(f.groups.rhythmCalls)-1]
		if got.channelID != "qq-main" || got.scope != channel.ScopeGroup || got.peerID != "g1" || got.rhythm != tc.rhythm {
			t.Errorf("%s call = %+v", tc.text, got)
		}
	}

	// C2C rejected.
	calls := len(f.groups.rhythmCalls)
	f.router.Execute(ctx, f.c2cReq("/quiet", auth.TierOwner))
	if !strings.Contains(f.lastReply(), "仅在群聊中可用") || len(f.groups.rhythmCalls) != calls {
		t.Fatalf("c2c reply=%q calls=%d", f.lastReply(), len(f.groups.rhythmCalls))
	}

	// Missing GroupState replies gracefully.
	var replies []string
	router := command.NewRouter(command.Options{
		Reply: func(ctx context.Context, req command.Request, text string) error {
			replies = append(replies, text)
			return nil
		},
		Now:    func() time.Time { return f.now },
		Logger: slog.New(slog.DiscardHandler),
	})
	command.RegisterBuiltins(router)
	for _, text := range []string{"/silent 5", "/quiet"} {
		router.Execute(ctx, f.req(text, auth.TierOwner))
	}
	if len(replies) != 2 || !strings.Contains(replies[0], "群状态服务不可用") || !strings.Contains(replies[1], "群状态服务不可用") {
		t.Fatalf("nil groups replies = %v", replies)
	}
}
