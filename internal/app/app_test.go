package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/config"
	"peanuts/internal/media"
	"peanuts/internal/session"
)

// ---------- fake LLM (OpenAI-compatible) ----------

type llmMsg struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Name       string          `json:"name,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
}

func (m llmMsg) text() string {
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return s
	}
	return string(m.Content)
}

type llmCall struct {
	Model    string          `json:"model"`
	Stream   bool            `json:"stream"`
	Messages []llmMsg        `json:"messages"`
	Tools    json.RawMessage `json:"tools"`
}

type fakeToolCall struct {
	Name string
	Args string
}

type ttsCall struct {
	Model          string  `json:"model"`
	Input          string  `json:"input"`
	Voice          string  `json:"voice"`
	ResponseFormat string  `json:"response_format"`
	Speed          float64 `json:"speed"`
}

type fakeLLM struct {
	srv             *httptest.Server
	mu              sync.Mutex
	calls           []llmCall
	status          int
	toolHook        func(call llmCall) (fakeToolCall, bool)
	streamChunks    []string
	reasoningChunks []string
	ttsCalls        []ttsCall
	ttsStatus       int
	ttsAudio        []byte
}

func newFakeLLM(t *testing.T) *fakeLLM {
	t.Helper()
	f := &fakeLLM{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeLLM) URL() string { return f.srv.URL }

func (f *fakeLLM) setStatus(code int) {
	f.mu.Lock()
	f.status = code
	f.mu.Unlock()
}

func (f *fakeLLM) setStreamChunks(chunks []string) {
	f.mu.Lock()
	f.streamChunks = append([]string(nil), chunks...)
	f.mu.Unlock()
}

func (f *fakeLLM) setReasoningChunks(chunks []string) {
	f.mu.Lock()
	f.reasoningChunks = append([]string(nil), chunks...)
	f.mu.Unlock()
}

func (f *fakeLLM) callsCopy() []llmCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llmCall(nil), f.calls...)
}

func (f *fakeLLM) ttsCallsCopy() []ttsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ttsCall(nil), f.ttsCalls...)
}

func (f *fakeLLM) serveTTS(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer test-key" {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"unauthorized"}}`)
		return
	}
	var call ttsCall
	if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.ttsCalls = append(f.ttsCalls, call)
	status := f.ttsStatus
	audio := append([]byte(nil), f.ttsAudio...)
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		fmt.Fprint(w, `{"error":{"message":"tts failed"}}`)
		return
	}
	if len(audio) == 0 {
		audio = []byte("ID3fake-tts-audio")
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(audio)
}

func lastUserText(msgs []llmMsg) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].text()
		}
	}
	return ""
}

func (f *fakeLLM) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/models" {
		f.mu.Lock()
		status := f.status
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":{"message":"bad model"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"fake-model"},{"id":"fake-model-2"}]}`)
		return
	}
	if r.URL.Path == "/v1/audio/speech" {
		f.serveTTS(w, r)
		return
	}
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	var call llmCall
	if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	status := f.status
	hook := f.toolHook
	chunks := append([]string(nil), f.streamChunks...)
	reasoningChunks := append([]string(nil), f.reasoningChunks...)
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		fmt.Fprint(w, `{"error":{"message":"bad model"}}`)
		return
	}
	if hook != nil {
		if tc, ok := hook(call); ok {
			w.Header().Set("Content-Type", "text/event-stream")
			chunk := map[string]any{
				"choices": []any{map[string]any{
					"index": 0,
					"delta": map[string]any{"tool_calls": []any{map[string]any{
						"index": 0, "id": "call_1", "type": "function",
						"function": map[string]any{"name": tc.Name, "arguments": tc.Args},
					}}},
					"finish_reason": "tool_calls",
				}},
				"usage": map[string]any{"prompt_tokens": 8, "completion_tokens": 3},
			}
			b, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
			return
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	for _, part := range reasoningChunks {
		chunk := map[string]any{
			"choices": []any{map[string]any{
				"index": 0,
				"delta": map[string]any{"reasoning_content": part},
			}},
		}
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	if len(chunks) == 0 {
		chunks = []string{"回复:" + lastUserText(call.Messages)}
	}
	for i, part := range chunks {
		delta := map[string]any{"content": part}
		var finish any
		if i == len(chunks)-1 {
			finish = "stop"
		}
		chunk := map[string]any{
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finish,
			}},
		}
		if i == len(chunks)-1 {
			chunk["usage"] = map[string]any{"prompt_tokens": 10, "completion_tokens": 4}
		}
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// ---------- fake channel adapter ----------

type fakeAdapter struct {
	id        string
	events    chan channel.Event
	sent      chan channel.Outbound
	started   chan struct{}
	startOnce sync.Once
	startErr  error
	probeErr  error
	streaming bool

	mu    sync.Mutex
	sends []channel.Outbound

	groupInfo       channel.GroupInfo
	groupBot        channel.GroupBotState
	groupErr        error
	restrictState   channel.GroupRestrictState
	lastGroupID     string
	groupInfoCalls  int
	groupBotCalls   int
	restrictCalls   int
	setMuteCalls    int
	recallCalls     int
	muteOps         []channel.GroupMuteOp
	recallIDs       []string
	groupMemberHits int
	groupMemberPage channel.GroupMemberPage
}

func newFakeAdapter(id string) *fakeAdapter {
	return &fakeAdapter{
		id:      id,
		events:  make(chan channel.Event, 64),
		sent:    make(chan channel.Outbound, 64),
		started: make(chan struct{}),
	}
}

func (f *fakeAdapter) ID() string { return f.id }

func (f *fakeAdapter) Start(ctx context.Context) error {
	f.startOnce.Do(func() { close(f.started) })
	if f.startErr != nil {
		return f.startErr
	}
	<-ctx.Done()
	return nil
}

func (f *fakeAdapter) Events() <-chan channel.Event { return f.events }

func (f *fakeAdapter) Send(ctx context.Context, msg channel.Outbound) (channel.Receipt, error) {
	f.mu.Lock()
	f.sends = append(f.sends, msg)
	id := fmt.Sprintf("pm-out-%d", len(f.sends))
	f.mu.Unlock()
	select {
	case f.sent <- msg:
	default:
	}
	return channel.Receipt{PlatformMsgID: id, SentAt: time.Now()}, nil
}

func (f *fakeAdapter) Capabilities() channel.Capabilities {
	return channel.Capabilities{Markdown: true, Streaming: f.streaming, Card: true, Buttons: true, MaxTextLen: 4500}
}

func (f *fakeAdapter) Health() channel.Health {
	return channel.Health{State: "connected"}
}

func (f *fakeAdapter) Probe(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.probeErr
}

func (f *fakeAdapter) sendsCopy() []channel.Outbound {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]channel.Outbound(nil), f.sends...)
}

// ---------- test environment ----------

func baseConfigYAML(llmURL string) string {
	return fmt.Sprintf(`server:
  listen: 127.0.0.1:0
log:
  level: warn
  format: text
llm:
  default_provider: fake
  default_model: fake-model
  providers:
    fake:
      type: openai-compatible
      base_url: %s/v1
      api_key: test-key
      models: [fake-model, fake-model-2]
agent:
  max_queue: 4
  history_limit: 10
  processing_timeout: 1m
channels:
  - id: qq-main
    kind: qqofficial
    enabled: true
    app_id: "1001"
    app_secret: "secret"
    owners: ["owner-1"]
    access:
      c2c_mode: allowlist
      c2c_allow: ["u1", "u2", "owner-1"]
      group_mode: allowlist
      group_allow: ["g1"]
      group_deny: ["g-denied"]
rules:
  quiet_window:
    idle_ms: 0
`, llmURL)
}

type testEnv struct {
	t              *testing.T
	dir            string
	app            *App
	adapter        *fakeAdapter
	llm            *fakeLLM
	mediaFetcher   media.Fetcher
	adapterFactory func(config.ChannelConfig) *fakeAdapter
}

func newTestEnv(t *testing.T, customize func(llmURL string) string) *testEnv {
	t.Helper()
	return newTestEnvWithMediaFetcher(t, customize, nil)
}

func newTestEnvWithMediaFetcher(t *testing.T, customize func(llmURL string) string, fetcher media.Fetcher) *testEnv {
	t.Helper()
	return newTestEnvFull(t, customize, fetcher, nil)
}

func newTestEnvFull(t *testing.T, customize func(llmURL string) string, fetcher media.Fetcher, factory func(config.ChannelConfig) *fakeAdapter) *testEnv {
	t.Helper()
	llm := newFakeLLM(t)
	dir := t.TempDir()
	cfgYAML := baseConfigYAML(llm.URL())
	if customize != nil {
		cfgYAML = customize(llm.URL())
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfgYAML), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	env := &testEnv{t: t, dir: dir, llm: llm, mediaFetcher: fetcher, adapterFactory: factory}
	env.open()
	return env
}

func (e *testEnv) open() {
	e.t.Helper()
	a, err := New(context.Background(), Options{
		DataDir:      e.dir,
		Version:      "test",
		MediaFetcher: e.mediaFetcher,
		AdapterFactory: func(cc config.ChannelConfig, log *slog.Logger) (channel.Adapter, error) {
			if e.adapterFactory != nil {
				e.adapter = e.adapterFactory(cc)
			} else {
				e.adapter = newFakeAdapter(cc.ID)
			}
			return e.adapter, nil
		},
	})
	if err != nil {
		e.t.Fatalf("app.New: %v", err)
	}
	e.app = a
}

func (e *testEnv) start() (context.CancelFunc, <-chan error) {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- e.app.Run(ctx) }()
	select {
	case <-e.adapter.started:
	case <-time.After(3 * time.Second):
		cancel()
		e.t.Fatal("adapter did not start")
	}
	return cancel, errc
}

func (e *testEnv) stop(cancel context.CancelFunc, errc <-chan error) {
	e.t.Helper()
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			e.t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		e.t.Fatal("Run did not stop")
	}
	if err := e.app.Close(); err != nil {
		e.t.Fatalf("Close: %v", err)
	}
}

func c2cEvent(id, peer, sender, senderName, text, msgID string) channel.Event {
	return channel.Event{
		ID: id, Kind: channel.KindMessage, ChannelID: "qq-main",
		Scope: channel.ScopeC2C, PeerID: peer, SenderID: sender, SenderName: senderName,
		Text: text, AtBot: true, ReplyRef: &channel.ReplyRef{MsgID: msgID}, ReceivedAt: time.Now(),
	}
}

func groupEvent(id, group, sender, senderName, text string, atBot bool, msgID string) channel.Event {
	return channel.Event{
		ID: id, Kind: channel.KindMessage, ChannelID: "qq-main",
		Scope: channel.ScopeGroup, PeerID: group, SenderID: sender, SenderName: senderName,
		Text: text, AtBot: atBot, ReplyRef: &channel.ReplyRef{MsgID: msgID}, ReceivedAt: time.Now(),
	}
}

func waitOutbound(t *testing.T, f *fakeAdapter) channel.Outbound {
	t.Helper()
	select {
	case out := <-f.sent:
		return out
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for outbound message")
		return channel.Outbound{}
	}
}

func expectNoOutbound(t *testing.T, f *fakeAdapter, d time.Duration) {
	t.Helper()
	select {
	case out := <-f.sent:
		t.Fatalf("unexpected outbound: %+v", out)
	case <-time.After(d):
	}
}

// ---------- tests ----------

func TestInboundAllowedFlowAndGroupContext(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := context.Background()

	// 1. C2C message triggers a reply via passive anchor.
	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "你好", "m1")
	out := waitOutbound(t, env.adapter)
	if out.Text != "回复:你好" || out.Scope != channel.ScopeC2C || out.PeerID != "u1" || out.Kind != channel.OutKindMarkdown {
		t.Fatalf("c2c outbound = %+v", out)
	}
	if out.ReplyTo == nil || out.ReplyTo.MsgID != "m1" || out.ReplyTo.Seq != 1 {
		t.Fatalf("c2c reply ref = %+v", out.ReplyTo)
	}

	c2cKey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1"}
	sess, err := env.app.sessions.Get(ctx, c2cKey)
	if err != nil {
		t.Fatalf("c2c session: %v", err)
	}
	msgs, err := env.app.db.RecentMessages(ctx, sess.ID, sess.Epoch, 20)
	if err != nil {
		t.Fatalf("c2c messages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[0].Content != "你好" || msgs[1].Role != "assistant" || msgs[1].Content != "回复:你好" {
		t.Fatalf("c2c transcript = %+v", msgs)
	}
	if calls := env.llm.callsCopy(); len(calls) != 1 {
		t.Fatalf("llm calls = %d", len(calls))
	} else {
		for _, m := range calls[0].Messages {
			if m.Role == "assistant" && m.text() != "" {
				t.Fatalf("first turn should have no assistant history, got %+v", calls[0].Messages)
			}
		}
	}

	// 2. Untriggered group message: no reply, stored as context only.
	env.adapter.events <- groupEvent("e2", "g1", "u2", "member-u2", "今天天气不错", false, "m2")
	// 3. @ message in the same group triggers; sentinel ensures e2 was processed.
	env.adapter.events <- groupEvent("e3", "g1", "u1", "member-u1", "在吗", true, "m3")
	out = waitOutbound(t, env.adapter)
	if out.Text != "回复:在吗" || out.Scope != channel.ScopeGroup || out.PeerID != "g1" {
		t.Fatalf("group outbound = %+v", out)
	}
	if out.ReplyTo == nil || out.ReplyTo.MsgID != "m3" || out.ReplyTo.Seq != 1 {
		t.Fatalf("group reply ref = %+v", out.ReplyTo)
	}

	groupKey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}
	gsess, err := env.app.sessions.Get(ctx, groupKey)
	if err != nil {
		t.Fatalf("group session: %v", err)
	}
	gmsgs, err := env.app.db.RecentMessages(ctx, gsess.ID, gsess.Epoch, 20)
	if err != nil {
		t.Fatalf("group messages: %v", err)
	}
	if len(gmsgs) != 3 {
		t.Fatalf("group transcript len = %d: %+v", len(gmsgs), gmsgs)
	}
	if gmsgs[0].Role != "context" || gmsgs[0].Content != "今天天气不错" || gmsgs[0].SenderName != "member-u2" {
		t.Fatalf("context row = %+v", gmsgs[0])
	}
	if gmsgs[1].Role != "user" || gmsgs[1].Content != "在吗" {
		t.Fatalf("user row = %+v", gmsgs[1])
	}
	if gmsgs[2].Role != "assistant" || gmsgs[2].Content != "回复:在吗" {
		t.Fatalf("assistant row = %+v", gmsgs[2])
	}

	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	var contextSeen, duplicateTrigger bool
	for _, m := range calls[1].Messages {
		txt := m.text()
		if m.Role == "user" && strings.Contains(txt, "[群聊背景] member-u2：今天天气不错") {
			contextSeen = true
		}
		if m.Role == "user" && txt == "member-u1：在吗" {
			duplicateTrigger = true
		}
	}
	if !contextSeen {
		t.Fatalf("group turn missing context message: %+v", calls[1].Messages)
	}
	if duplicateTrigger {
		t.Fatalf("trigger message must not be duplicated as context: %+v", calls[1].Messages)
	}

	// 4. Unknown slash command falls through as a normal message; /ping is a
	// command and must not touch the transcript or call the LLM.
	env.adapter.events <- c2cEvent("e4", "u1", "u1", "小明", "/ping", "m4")
	out = waitOutbound(t, env.adapter)
	if !strings.HasPrefix(out.Text, "pong") || !strings.Contains(out.Text, "通道 connected") {
		t.Fatalf("ping reply = %q", out.Text)
	}
	if out.ReplyTo == nil || out.ReplyTo.MsgID != "m4" || out.ReplyTo.Seq != 1 {
		t.Fatalf("ping reply ref = %+v", out.ReplyTo)
	}
	if got := len(env.llm.callsCopy()); got != 2 {
		t.Fatalf("command triggered llm: calls = %d", got)
	}
	msgs, _ = env.app.db.RecentMessages(ctx, sess.ID, sess.Epoch, 20)
	if len(msgs) != 2 {
		t.Fatalf("command persisted messages: %+v", msgs)
	}

	// 5. /new resets the epoch; subsequent turns no longer see old history.
	env.adapter.events <- c2cEvent("e5", "u1", "u1", "小明", "/new", "m5")
	out = waitOutbound(t, env.adapter)
	if !strings.Contains(out.Text, "已开始新对话（epoch 1）") {
		t.Fatalf("/new reply = %q", out.Text)
	}
	env.adapter.events <- c2cEvent("e6", "u1", "u1", "小明", "第二轮", "m6")
	out = waitOutbound(t, env.adapter)
	if out.Text != "回复:第二轮" {
		t.Fatalf("post-reset reply = %q", out.Text)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 3 {
		t.Fatalf("llm calls after reset = %d", len(calls))
	}
	for _, m := range calls[2].Messages {
		if strings.Contains(m.text(), "你好") {
			t.Fatalf("old epoch leaked into context: %+v", calls[2].Messages)
		}
	}
	msgs, _ = env.app.db.RecentMessages(ctx, sess.ID, 1, 20)
	if len(msgs) != 2 || msgs[0].Content != "第二轮" {
		t.Fatalf("new epoch transcript = %+v", msgs)
	}
}

func TestInboundSilentDrop(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := context.Background()

	// Unauthorized and blacklisted events (c2c stranger, blacklisted group,
	// unauthorized group).
	env.adapter.events <- c2cEvent("e1", "u-stranger", "u-stranger", "路人", "hi", "m1")
	env.adapter.events <- groupEvent("e2", "g-denied", "u1", "member-u1", "@bot 你好", true, "m2")
	env.adapter.events <- groupEvent("e3", "g-other", "u1", "member-u1", "@bot 你好", true, "m3")

	// Sentinel: an allowed message processed after the dropped ones.
	env.adapter.events <- c2cEvent("e4", "u1", "u1", "小明", "哨兵", "m4")
	out := waitOutbound(t, env.adapter)
	if out.Text != "回复:哨兵" {
		t.Fatalf("sentinel reply = %q", out.Text)
	}
	expectNoOutbound(t, env.adapter, 100*time.Millisecond)

	if calls := env.llm.callsCopy(); len(calls) != 1 {
		t.Fatalf("dropped events reached the LLM: calls = %d", len(calls))
	}
	sessions, err := env.app.sessions.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(sessions) != 1 || sessions[0].PeerID != "u1" || sessions[0].Scope != channel.ScopeC2C {
		t.Fatalf("sessions = %+v", sessions)
	}
	msgs, _ := env.app.db.RecentMessages(ctx, sessions[0].ID, sessions[0].Epoch, 20)
	if len(msgs) != 2 || msgs[0].Content != "哨兵" {
		t.Fatalf("transcript = %+v", msgs)
	}
}

func TestDebugChatAndRestartPersistence(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()

	res, err := env.app.DebugChat(ctx, "你好")
	if err != nil {
		t.Fatalf("DebugChat: %v", err)
	}
	if res.Reply != "回复:你好" || res.Model != "fake-model" || res.Provider != "fake" || res.Iterations != 1 {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage.InputTokens != 10 || res.Usage.OutputTokens != 4 {
		t.Fatalf("usage = %+v", res.Usage)
	}

	// Data dir layout and admin token.
	for _, sub := range []string{"persona/lessons", "media", "stickers", "logs", "backups"} {
		if fi, err := os.Stat(filepath.Join(env.dir, filepath.FromSlash(sub))); err != nil || !fi.IsDir() {
			t.Fatalf("data dir missing %s: %v", sub, err)
		}
	}
	tokenPath := filepath.Join(env.dir, "admin.token")
	tokenBytes, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read admin.token: %v", err)
	}
	token := strings.TrimSpace(string(tokenBytes))
	if len(token) != 48 {
		t.Fatalf("admin token len = %d (%q)", len(token), token)
	}

	if err := env.app.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Restart against the same data dir.
	env.open()
	defer env.app.Close()
	res2, err := env.app.DebugChat(ctx, "继续")
	if err != nil {
		t.Fatalf("DebugChat after restart: %v", err)
	}
	if res2.Reply != "回复:继续" {
		t.Fatalf("result2 = %+v", res2)
	}
	tokenBytes2, _ := os.ReadFile(tokenPath)
	if strings.TrimSpace(string(tokenBytes2)) != token {
		t.Fatalf("admin token changed across restart")
	}
	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	var sawUser, sawAssistant bool
	for _, m := range calls[1].Messages {
		if m.Role == "user" && m.text() == "你好" {
			sawUser = true
		}
		if m.Role == "assistant" && m.text() == "回复:你好" {
			sawAssistant = true
		}
	}
	if !sawUser || !sawAssistant {
		t.Fatalf("history not restored after restart: %+v", calls[1].Messages)
	}
	sessions, err := env.app.sessions.List(ctx)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
	msgs, _ := env.app.db.RecentMessages(ctx, sessions[0].ID, sessions[0].Epoch, 20)
	if len(msgs) != 4 {
		t.Fatalf("persisted messages = %d: %+v", len(msgs), msgs)
	}
}

func TestDebugChatProviderError(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	env.llm.setStatus(http.StatusBadRequest)
	_, err := env.app.DebugChat(context.Background(), "你好")
	if err == nil || err.Error() != "模型服务暂时不可用，稍后再试。" {
		t.Fatalf("err = %v", err)
	}
}

func TestRunLifecycleAndFatalChannel(t *testing.T) {
	t.Run("graceful shutdown", func(t *testing.T) {
		env := newTestEnv(t, func(u string) string {
			return strings.Replace(baseConfigYAML(u), "  level: warn", "  level: info", 1)
		})
		cancel, errc := env.start()
		deadline := time.Now().Add(3 * time.Second)
		listening := false
		for time.Now().Before(deadline) {
			for _, e := range env.app.ring.Snapshot("", 0) {
				if strings.Contains(e.Message, "admin server listening") {
					listening = true
				}
			}
			if listening {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !listening {
			cancel()
			<-errc
			_ = env.app.Close()
			t.Fatal("admin server did not start")
		}
		env.stop(cancel, errc)
	})

	t.Run("fatal channel error stops app", func(t *testing.T) {
		env := newTestEnv(t, nil)
		if err := env.app.Close(); err != nil {
			t.Fatalf("close first app: %v", err)
		}
		a, err := New(context.Background(), Options{
			DataDir: env.dir,
			Version: "test",
			AdapterFactory: func(cc config.ChannelConfig, log *slog.Logger) (channel.Adapter, error) {
				fa := newFakeAdapter(cc.ID)
				fa.startErr = errors.New("boom")
				env.adapter = fa
				return fa, nil
			},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		env.app = a
		defer a.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = a.Run(ctx)
		if err == nil || !strings.Contains(err.Error(), "qq-main") || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("Run err = %v", err)
		}
	})
}

func TestProbes(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return strings.Replace(baseConfigYAML(u), `owners: ["owner-1"]`, "owners: []", 1)
	})
	defer env.app.Close()
	ctx := context.Background()

	n, err := env.app.ProbeLLM(ctx)
	if err != nil || n != 2 {
		t.Fatalf("ProbeLLM = %d, %v", n, err)
	}
	env.llm.setStatus(http.StatusBadRequest)
	if _, err := env.app.ProbeLLM(ctx); err == nil {
		t.Fatal("ProbeLLM should fail on upstream HTTP error")
	}
	env.llm.setStatus(0)

	probes := env.app.ProbeChannels(ctx)
	if len(probes) != 1 || probes[0].ID != "qq-main" || probes[0].Skipped || probes[0].Err != nil {
		t.Fatalf("probes = %+v", probes)
	}
	env.adapter.mu.Lock()
	env.adapter.probeErr = errors.New("bad creds")
	env.adapter.mu.Unlock()
	probes = env.app.ProbeChannels(ctx)
	if len(probes) != 1 || probes[0].Err == nil || !strings.Contains(probes[0].Err.Error(), "bad creds") {
		t.Fatalf("probes with error = %+v", probes)
	}

	warnings := env.app.Warnings()
	if len(warnings) == 0 || !strings.Contains(warnings[0], "owners is empty") {
		t.Fatalf("warnings = %v", warnings)
	}
}

func TestAdminTokenFromConfig(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return strings.Replace(baseConfigYAML(u),
			"server:\n  listen: 127.0.0.1:0",
			"server:\n  listen: 127.0.0.1:0\n  admin_token: file-token", 1)
	})
	defer env.app.Close()
	h := env.app.server.Handler()
	do := func(token string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := do("file-token"); code != http.StatusOK {
		t.Fatalf("configured admin token status = %d", code)
	}
	if code := do("wrong"); code != http.StatusUnauthorized {
		t.Fatalf("wrong admin token status = %d", code)
	}
	if _, err := os.Stat(filepath.Join(env.dir, "admin.token")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("admin.token should not be generated when configured: %v", err)
	}
}

func TestConfigErrorsAndWarnings(t *testing.T) {
	t.Run("explicit config missing", func(t *testing.T) {
		_, err := New(context.Background(), Options{
			DataDir:    t.TempDir(),
			ConfigPath: filepath.Join(t.TempDir(), "nope.yaml"),
		})
		if err == nil || !strings.Contains(err.Error(), "read config") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("missing default config", func(t *testing.T) {
		_, err := New(context.Background(), Options{DataDir: t.TempDir()})
		if err == nil || !strings.Contains(err.Error(), "load config") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("invalid yaml", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "bad.yaml")
		_ = os.WriteFile(cfgPath, []byte("llm: [not-an-object"), 0o644)
		_, err := New(context.Background(), Options{DataDir: dir, ConfigPath: cfgPath})
		if err == nil || !strings.Contains(err.Error(), "load config") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("owners empty warning surfaces", func(t *testing.T) {
		llm := newFakeLLM(t)
		cfg := fmt.Sprintf(`server:
  listen: 127.0.0.1:0
llm:
  default_provider: fake
  default_model: fake-model
  providers:
    fake:
      type: openai-compatible
      base_url: %s/v1
      api_key: k
channels:
  - id: qq-main
    kind: qqofficial
    app_id: "1001"
    app_secret: "s"
`, llm.URL())
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o644)
		a, err := New(context.Background(), Options{DataDir: dir, Version: "test"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer a.Close()
		found := false
		for _, w := range a.Warnings() {
			if strings.Contains(w, "owners is empty") {
				found = true
			}
		}
		if !found {
			t.Fatalf("warnings = %v", a.Warnings())
		}
	})
}
