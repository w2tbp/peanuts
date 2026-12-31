package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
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
	"peanuts/internal/channel/qqofficial"
	"peanuts/internal/config"
	"peanuts/internal/storage"
)

// ---------- fake QQ bind API ----------

type fakeQR struct {
	srv    *httptest.Server
	pollFn func(call int, taskID, key string) map[string]any

	mu      sync.Mutex
	taskKey map[string]string
	creates int
	polls   int
}

func newFakeQR(t *testing.T, pollFn func(call int, taskID, key string) map[string]any) *fakeQR {
	t.Helper()
	f := &fakeQR{pollFn: pollFn, taskKey: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lite/create_bind_task":
			var body struct {
				Key string `json:"key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			f.creates++
			taskID := fmt.Sprintf("task-%d", f.creates)
			f.taskKey[taskID] = body.Key
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"retcode": 0, "msg": "success",
				"data": map[string]any{"task_id": taskID},
			})
		case "/lite/poll_bind_result":
			var body struct {
				TaskID string `json:"task_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			key, ok := f.taskKey[body.TaskID]
			call := f.polls
			f.polls++
			f.mu.Unlock()
			if !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"retcode": 404, "msg": "unknown task"})
				return
			}
			data := f.pollFn(call, body.TaskID, key)
			_ = json.NewEncoder(w).Encode(map[string]any{"retcode": 0, "msg": "success", "data": data})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeQR) createCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.creates
}

func encryptBindSecretForTest(t *testing.T, keyB64, secret string) string {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil {
		t.Fatalf("decode key: %v", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("gcm: %v", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatalf("nonce: %v", err)
	}
	ct := gcm.Seal(nil, nonce, []byte(secret), nil)
	raw := append(append([]byte{}, nonce...), ct...)
	return base64.StdEncoding.EncodeToString(raw)
}

func pendingData() map[string]any {
	return map[string]any{"status": 1, "bot_appid": "0", "bot_encrypt_secret": "", "user_openid": ""}
}

func completedData(t *testing.T, key, appID, secret string) map[string]any {
	t.Helper()
	return map[string]any{
		"status":             2,
		"bot_appid":          appID,
		"bot_encrypt_secret": encryptBindSecretForTest(t, key, secret),
		"user_openid":        "owner-openid",
	}
}

// ---------- adapter recorder ----------

type testAdapter struct {
	*fakeAdapter
	stopped chan struct{}
}

func (a *testAdapter) Start(ctx context.Context) error {
	err := a.fakeAdapter.Start(ctx)
	close(a.stopped)
	return err
}

type adapterRec struct {
	cc      config.ChannelConfig
	adapter *testAdapter
}

type adapterRecorder struct {
	mu      sync.Mutex
	recs    []adapterRec
	created chan adapterRec
}

func newAdapterRecorder() *adapterRecorder {
	return &adapterRecorder{created: make(chan adapterRec, 16)}
}

func (r *adapterRecorder) make(cc config.ChannelConfig, log *slog.Logger) (channel.Adapter, error) {
	ta := &testAdapter{fakeAdapter: newFakeAdapter(cc.ID), stopped: make(chan struct{})}
	rec := adapterRec{cc: cc, adapter: ta}
	r.mu.Lock()
	r.recs = append(r.recs, rec)
	r.mu.Unlock()
	select {
	case r.created <- rec:
	default:
	}
	return ta, nil
}

func (r *adapterRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.recs)
}

func bindConfigYAML(llmURL string, lockedCreds bool) string {
	creds := ""
	if lockedCreds {
		creds = "    app_id: \"1001\"\n    app_secret: \"file-secret\"\n"
	}
	return fmt.Sprintf(`server:
  listen: 127.0.0.1:0
log:
  level: error
  format: text
llm:
  default_provider: fake
  default_model: fake-model
  providers:
    fake:
      type: openai-compatible
      base_url: %s/v1
      api_key: test-key
channels:
  - id: qq-main
    kind: qqofficial
    enabled: true
%s    owners: ["owner-1"]
    access:
      c2c_mode: allowlist
      c2c_allow: ["u1"]
      group_mode: allowlist
      group_allow: ["g1"]
rules:
  quiet_window:
    idle_ms: 0
`, llmURL, creds)
}

func writeBindConfig(t *testing.T, dir, yaml string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func openBindApp(t *testing.T, dir string, rec *adapterRecorder, qrURL string) *App {
	t.Helper()
	a, err := New(context.Background(), Options{
		DataDir:        dir,
		Version:        "test",
		AdapterFactory: rec.make,
		QRConnect:      &qqofficial.QRConnect{BaseURL: qrURL, PollInterval: 10 * time.Millisecond},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	return a
}

func stopBindApp(t *testing.T, a *App, cancel context.CancelFunc, errc <-chan error) {
	t.Helper()
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

type runningApp struct {
	t       *testing.T
	app     *App
	cancel  context.CancelFunc
	errc    <-chan error
	stopped bool
}

func startRunning(t *testing.T, a *App) *runningApp {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- a.Run(ctx) }()
	r := &runningApp{t: t, app: a, cancel: cancel, errc: errc}
	t.Cleanup(r.stop)
	return r
}

func (r *runningApp) stop() {
	if r.stopped {
		return
	}
	r.stopped = true
	stopBindApp(r.t, r.app, r.cancel, r.errc)
}

func waitFor(t *testing.T, timeout time.Duration, msg string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", msg)
}

func hasWarningContaining(warnings []string, sub string) bool {
	for _, w := range warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func waitAdapter(t *testing.T, rec *adapterRecorder) adapterRec {
	t.Helper()
	select {
	case r := <-rec.created:
		return r
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for adapter to be created")
		return adapterRec{}
	}
}

// ---------- tests ----------

func TestQRBindHotActivationAndPersistence(t *testing.T) {
	llm := newFakeLLM(t)
	qr := newFakeQR(t, func(call int, taskID, key string) map[string]any {
		if call == 0 {
			return pendingData()
		}
		return completedData(t, key, "200200", "sec-abc")
	})
	rec := newAdapterRecorder()
	dir := t.TempDir()
	writeBindConfig(t, dir, bindConfigYAML(llm.URL(), false))

	a := openBindApp(t, dir, rec, qr.srv.URL)

	// Unbound state before Run.
	st := a.BindState("")
	if st.Phase != "idle" || st.Bound || st.ChannelID != "qq-main" || st.LockedBy != "" {
		t.Fatalf("initial bind state = %+v", st)
	}
	if !hasWarningContaining(a.Warnings(), "扫码绑定") {
		t.Fatalf("expected unbound warning, got %v", a.Warnings())
	}
	statuses := a.channelStatuses()
	if len(statuses) != 1 || statuses[0].State != "unbound" || statuses[0].Bound {
		t.Fatalf("initial channel statuses = %+v", statuses)
	}
	if rec.count() != 0 {
		t.Fatalf("unbound channel should not build adapter, got %d", rec.count())
	}

	run := startRunning(t, a)

	// Start is idempotent while waiting.
	st, err := a.StartBind(context.Background(), "")
	if err != nil {
		t.Fatalf("StartBind: %v", err)
	}
	if st.Phase != "waiting" || st.Bound || st.URL == "" || !strings.Contains(st.URL, "task_id=task-1") {
		t.Fatalf("waiting state = %+v", st)
	}
	if st.IssuedAt == nil {
		t.Fatal("waiting state missing issued_at")
	}
	issued := *st.IssuedAt
	st2, err := a.StartBind(context.Background(), "")
	if err != nil {
		t.Fatalf("StartBind again: %v", err)
	}
	if st2.URL != st.URL || st2.IssuedAt == nil || !st2.IssuedAt.Equal(issued) {
		t.Fatalf("StartBind should be idempotent: %+v vs %+v", st2, st)
	}
	if qr.createCount() != 1 {
		t.Fatalf("create count = %d, want 1", qr.createCount())
	}

	// Poll completes -> persisted, snapshot updated, channel hot-started.
	waitFor(t, 3*time.Second, "channel bound", func() bool {
		s := a.BindState("")
		return s.Phase == "bound" && s.Bound && s.AppID == "200200"
	})
	created := waitAdapter(t, rec)
	if created.cc.AppID != "200200" || created.cc.AppSecret != "sec-abc" {
		t.Fatalf("adapter got credentials %q / %q", created.cc.AppID, created.cc.AppSecret)
	}
	select {
	case <-created.adapter.started:
	case <-time.After(3 * time.Second):
		t.Fatal("hot-activated adapter did not start")
	}
	waitFor(t, 3*time.Second, "channel connected", func() bool {
		ss := a.channelStatuses()
		return len(ss) == 1 && ss[0].Bound && ss[0].State == "connected"
	})
	if hasWarningContaining(a.Warnings(), "扫码绑定") {
		t.Fatalf("unbound warning should disappear after bind: %v", a.Warnings())
	}

	// The hot-started channel actually processes inbound events.
	created.adapter.events <- c2cEvent("ev-bind-1", "u1", "u1", "用户", "你好", "m1")
	out := waitOutbound(t, created.adapter.fakeAdapter)
	if out.Text != "回复:你好" || out.PeerID != "u1" {
		t.Fatalf("outbound via hot-started channel = %+v", out)
	}

	// Credentials are stored in SQLite settings as JSON strings.
	settings, err := a.db.LoadSettings(context.Background())
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if string(settings["channels.qq-main.app_id"]) != `"200200"` || string(settings["channels.qq-main.app_secret"]) != `"sec-abc"` {
		t.Fatalf("stored settings = %v", settings)
	}
	if len(settings) != 2 {
		t.Fatalf("unexpected extra settings: %v", settings)
	}

	// Restart: credentials survive without config.yaml changes.
	run.stop()

	rec2 := newAdapterRecorder()
	a2 := openBindApp(t, dir, rec2, qr.srv.URL)
	defer a2.Close()
	if st := a2.BindState(""); st.Phase != "bound" || !st.Bound || st.AppID != "200200" {
		t.Fatalf("bind state after restart = %+v", st)
	}
	if hasWarningContaining(a2.Warnings(), "扫码绑定") {
		t.Fatalf("unexpected unbound warning after restart: %v", a2.Warnings())
	}
	if rec2.count() != 1 {
		t.Fatalf("restart should build adapter for bound channel, got %d", rec2.count())
	}
	r2 := waitAdapter(t, rec2)
	if r2.cc.AppID != "200200" || r2.cc.AppSecret != "sec-abc" {
		t.Fatalf("restart adapter credentials = %q / %q", r2.cc.AppID, r2.cc.AppSecret)
	}
}

func TestQRBindExpiresAndRefreshes(t *testing.T) {
	llm := newFakeLLM(t)
	qr := newFakeQR(t, func(call int, taskID, key string) map[string]any {
		if call == 0 {
			return map[string]any{"status": 3}
		}
		return completedData(t, key, "300300", "sec-exp")
	})
	rec := newAdapterRecorder()
	dir := t.TempDir()
	writeBindConfig(t, dir, bindConfigYAML(llm.URL(), false))
	a := openBindApp(t, dir, rec, qr.srv.URL)
	startRunning(t, a)

	st, err := a.StartBind(context.Background(), "")
	if err != nil {
		t.Fatalf("StartBind: %v", err)
	}
	if !strings.Contains(st.URL, "task_id=task-1") {
		t.Fatalf("initial URL = %q", st.URL)
	}
	waitFor(t, 3*time.Second, "bind completed after expiry refresh", func() bool {
		s := a.BindState("")
		return s.Phase == "bound" && s.AppID == "300300"
	})
	if qr.createCount() != 2 {
		t.Fatalf("create count = %d, want 2 (expired task refreshed)", qr.createCount())
	}
	created := waitAdapter(t, rec)
	if created.cc.AppID != "300300" || created.cc.AppSecret != "sec-exp" {
		t.Fatalf("adapter credentials = %q / %q", created.cc.AppID, created.cc.AppSecret)
	}
}

func TestQRBindRefreshAndUnbindWaiting(t *testing.T) {
	llm := newFakeLLM(t)
	qr := newFakeQR(t, func(call int, taskID, key string) map[string]any {
		return pendingData()
	})
	rec := newAdapterRecorder()
	dir := t.TempDir()
	writeBindConfig(t, dir, bindConfigYAML(llm.URL(), false))
	a := openBindApp(t, dir, rec, qr.srv.URL)
	startRunning(t, a)

	if _, err := a.StartBind(context.Background(), ""); err != nil {
		t.Fatalf("StartBind: %v", err)
	}
	st1 := a.BindState("")
	st2, err := a.RefreshBind(context.Background(), "")
	if err != nil {
		t.Fatalf("RefreshBind: %v", err)
	}
	if !strings.Contains(st2.URL, "task_id=task-2") || st2.URL == st1.URL {
		t.Fatalf("refreshed URL = %q (was %q)", st2.URL, st1.URL)
	}
	if qr.createCount() != 2 {
		t.Fatalf("create count = %d, want 2", qr.createCount())
	}

	// Unbind while a task is waiting cancels it and returns to idle.
	st, err := a.Unbind(context.Background(), "")
	if err != nil {
		t.Fatalf("Unbind: %v", err)
	}
	if st.Phase != "idle" || st.Bound {
		t.Fatalf("state after unbind = %+v", st)
	}
}

func TestQRBindLockedByConfigFile(t *testing.T) {
	llm := newFakeLLM(t)
	qr := newFakeQR(t, func(call int, taskID, key string) map[string]any { return pendingData() })
	rec := newAdapterRecorder()
	dir := t.TempDir()
	writeBindConfig(t, dir, bindConfigYAML(llm.URL(), true))
	a := openBindApp(t, dir, rec, qr.srv.URL)
	defer a.Close()

	st := a.BindState("")
	if st.Phase != "bound" || !st.Bound || st.AppID != "1001" || st.LockedBy != "file" {
		t.Fatalf("locked bind state = %+v", st)
	}
	if _, err := a.StartBind(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "锁定") {
		t.Fatalf("StartBind on locked creds err = %v", err)
	}
	if _, err := a.RefreshBind(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "锁定") {
		t.Fatalf("RefreshBind on locked creds err = %v", err)
	}
	if _, err := a.Unbind(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "锁定") {
		t.Fatalf("Unbind on locked creds err = %v", err)
	}
	if qr.createCount() != 0 {
		t.Fatalf("locked channel must not create bind tasks, got %d", qr.createCount())
	}
}

func TestQRBindUnavailableWithoutChannel(t *testing.T) {
	llm := newFakeLLM(t)
	qr := newFakeQR(t, func(call int, taskID, key string) map[string]any { return pendingData() })
	rec := newAdapterRecorder()
	dir := t.TempDir()
	writeBindConfig(t, dir, fmt.Sprintf(`server:
  listen: 127.0.0.1:0
log:
  level: error
  format: text
llm:
  default_provider: fake
  default_model: fake-model
  providers:
    fake:
      type: openai-compatible
      base_url: %s/v1
      api_key: test-key
channels: []
`, llm.URL()))
	a := openBindApp(t, dir, rec, qr.srv.URL)
	defer a.Close()

	st := a.BindState("")
	if st.Phase != "unavailable" || st.Reason == "" {
		t.Fatalf("state = %+v", st)
	}
	if _, err := a.StartBind(context.Background(), ""); err == nil {
		t.Fatal("StartBind should fail without channel")
	}
	if _, err := a.RefreshBind(context.Background(), ""); err == nil {
		t.Fatal("RefreshBind should fail without channel")
	}
	if _, err := a.Unbind(context.Background(), ""); err == nil {
		t.Fatal("Unbind should fail without channel")
	}
}

func TestUnbindAfterBindStopsChannelAndClearsSettings(t *testing.T) {
	llm := newFakeLLM(t)
	qr := newFakeQR(t, func(call int, taskID, key string) map[string]any {
		return completedData(t, key, "400400", "sec-unbind")
	})
	rec := newAdapterRecorder()
	dir := t.TempDir()
	writeBindConfig(t, dir, bindConfigYAML(llm.URL(), false))
	a := openBindApp(t, dir, rec, qr.srv.URL)
	run := startRunning(t, a)

	if _, err := a.StartBind(context.Background(), ""); err != nil {
		t.Fatalf("StartBind: %v", err)
	}
	waitFor(t, 3*time.Second, "bound", func() bool { return a.BindState("").Bound })
	created := waitAdapter(t, rec)
	select {
	case <-created.adapter.started:
	case <-time.After(3 * time.Second):
		t.Fatal("adapter did not start")
	}

	st, err := a.Unbind(context.Background(), "")
	if err != nil {
		t.Fatalf("Unbind: %v", err)
	}
	if st.Phase != "idle" || st.Bound {
		t.Fatalf("state after unbind = %+v", st)
	}
	select {
	case <-created.adapter.stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("channel adapter was not stopped by unbind")
	}
	ss := a.channelStatuses()
	if len(ss) != 1 || ss[0].State != "unbound" || ss[0].Bound {
		t.Fatalf("channel statuses after unbind = %+v", ss)
	}
	settings, err := a.db.LoadSettings(context.Background())
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if len(settings) != 0 {
		t.Fatalf("settings after unbind = %v", settings)
	}
	if !hasWarningContaining(a.Warnings(), "扫码绑定") {
		t.Fatalf("expected unbound warning after unbind, got %v", a.Warnings())
	}

	// Reopen storage after shutdown to confirm the deletion is durable.
	run.stop()
	db, err := storage.Open(filepath.Join(dir, "peanuts.db"))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer db.Close()
	persisted, err := db.LoadSettings(context.Background())
	if err != nil {
		t.Fatalf("LoadSettings persisted: %v", err)
	}
	if len(persisted) != 0 {
		t.Fatalf("persisted settings after unbind = %v", persisted)
	}
}
