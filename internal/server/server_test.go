package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"peanuts/internal/kernel"
	"peanuts/internal/server"
)

const testToken = "s3cret-token"

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type fakeChatter struct {
	mu      sync.Mutex
	got     string
	result  server.DebugResult
	err     error
	calls   int
	checkFn func(ctx context.Context, msg string) error
}

func (f *fakeChatter) DebugChat(ctx context.Context, message string) (server.DebugResult, error) {
	f.mu.Lock()
	f.got = message
	f.calls++
	check := f.checkFn
	res := f.result
	err := f.err
	f.mu.Unlock()
	if check != nil {
		if cerr := check(ctx, message); cerr != nil {
			return res, cerr
		}
	}
	return res, err
}

func newTestServer(t *testing.T, modify func(*server.Options)) *server.Server {
	t.Helper()
	opts := server.Options{
		Token:   testToken,
		Version: "test-1",
		Logger:  discardLogger(),
	}
	if modify != nil {
		modify(&opts)
	}
	return server.New(opts)
}

func doJSON(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			reader = strings.NewReader(v)
		default:
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			reader = bytes.NewReader(data)
		}
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAuth(t *testing.T) {
	h := newTestServer(t, nil).Handler()

	for _, tc := range []struct {
		name   string
		token  string
		header string
	}{
		{"missing", testToken, ""},
		{"wrong", testToken, "Bearer nope"},
		{"wrong scheme", testToken, "Basic " + testToken},
		{"prefix only", testToken, "Bearer "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
		})
	}

	t.Run("valid", func(t *testing.T) {
		rec := doJSON(t, h, http.MethodGet, "/api/v1/status", testToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("empty configured token always rejects", func(t *testing.T) {
		h := newTestServer(t, func(o *server.Options) { o.Token = "" }).Handler()
		for _, header := range []string{"Bearer ", "Bearer x"} {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
			req.Header.Set("Authorization", header)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("header %q: status = %d, want 401", header, rec.Code)
			}
		}
	})
}

func TestStatus(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now := started.Add(90 * time.Second)
	h := newTestServer(t, func(o *server.Options) {
		o.StartedAt = started
		o.Now = func() time.Time { return now }
		o.Warnings = []string{"warn-a"}
		o.Channels = func() []server.ChannelStatus {
			return []server.ChannelStatus{{ID: "qq-main", State: "connected"}}
		}
	}).Handler()

	rec := doJSON(t, h, http.MethodGet, "/api/v1/status", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Version   string                 `json:"version"`
		StartedAt time.Time              `json:"started_at"`
		Now       time.Time              `json:"now"`
		UptimeMS  int64                  `json:"uptime_ms"`
		Memory    map[string]any         `json:"memory"`
		Channels  []server.ChannelStatus `json:"channels"`
		Warnings  []string               `json:"config_warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Version != "test-1" || got.UptimeMS != 90000 {
		t.Fatalf("version=%q uptime=%d", got.Version, got.UptimeMS)
	}
	if !got.StartedAt.Equal(started) || !got.Now.Equal(now) {
		t.Fatalf("times = %v / %v", got.StartedAt, got.Now)
	}
	for _, key := range []string{"alloc_bytes", "heap_alloc_bytes", "sys_bytes", "num_gc", "goroutines"} {
		if _, ok := got.Memory[key]; !ok {
			t.Fatalf("missing memory.%s in %v", key, got.Memory)
		}
	}
	if g, _ := got.Memory["goroutines"].(float64); g < 1 {
		t.Fatalf("goroutines = %v", got.Memory["goroutines"])
	}
	if len(got.Channels) != 1 || got.Channels[0].ID != "qq-main" || got.Channels[0].State != "connected" {
		t.Fatalf("channels = %+v", got.Channels)
	}
	if len(got.Warnings) != 1 || got.Warnings[0] != "warn-a" {
		t.Fatalf("warnings = %v", got.Warnings)
	}

	t.Run("nil channels returns empty array", func(t *testing.T) {
		h := newTestServer(t, nil).Handler()
		rec := doJSON(t, h, http.MethodGet, "/api/v1/status", testToken, nil)
		if !strings.Contains(rec.Body.String(), `"channels":[]`) {
			t.Fatalf("body = %s", rec.Body.String())
		}
	})
}

func TestLogs(t *testing.T) {
	ring := kernel.NewLogRing(100)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	levels := []string{"debug", "info", "warn", "error"}
	for i, lv := range levels {
		ring.Add(kernel.LogEntry{Time: base.Add(time.Duration(i) * time.Second), Level: lv, Message: "m-" + lv})
	}
	h := newTestServer(t, func(o *server.Options) { o.Ring = ring }).Handler()

	decode := func(t *testing.T, rec *httptest.ResponseRecorder) []kernel.LogEntry {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Entries []kernel.LogEntry `json:"entries"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return payload.Entries
	}

	t.Run("all", func(t *testing.T) {
		entries := decode(t, doJSON(t, h, http.MethodGet, "/api/v1/logs", testToken, nil))
		if len(entries) != 4 || entries[0].Message != "m-debug" || entries[3].Message != "m-error" {
			t.Fatalf("entries = %+v", entries)
		}
	})

	t.Run("level filter", func(t *testing.T) {
		entries := decode(t, doJSON(t, h, http.MethodGet, "/api/v1/logs?level=warn", testToken, nil))
		if len(entries) != 2 || entries[0].Level != "warn" || entries[1].Level != "error" {
			t.Fatalf("entries = %+v", entries)
		}
	})

	t.Run("limit returns newest", func(t *testing.T) {
		entries := decode(t, doJSON(t, h, http.MethodGet, "/api/v1/logs?limit=1", testToken, nil))
		if len(entries) != 1 || entries[0].Message != "m-error" {
			t.Fatalf("entries = %+v", entries)
		}
	})

	t.Run("bad queries", func(t *testing.T) {
		for _, path := range []string{"/api/v1/logs?level=trace", "/api/v1/logs?limit=abc", "/api/v1/logs?limit=-5"} {
			rec := doJSON(t, h, http.MethodGet, path, testToken, nil)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d", path, rec.Code)
			}
		}
	})

	t.Run("nil ring returns empty list", func(t *testing.T) {
		h := newTestServer(t, nil).Handler()
		rec := doJSON(t, h, http.MethodGet, "/api/v1/logs", testToken, nil)
		if !strings.Contains(rec.Body.String(), `"entries":[]`) {
			t.Fatalf("body = %s", rec.Body.String())
		}
	})
}

func TestTicketLifecycle(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	s := newTestServer(t, func(o *server.Options) {
		o.Now = clock
		o.TicketTTL = 30 * time.Second
		o.Ring = kernel.NewLogRing(10)
	})
	h := s.Handler()

	issue := func() string {
		t.Helper()
		rec := doJSON(t, h, http.MethodPost, "/api/v1/events/ticket", testToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("ticket status = %d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Ticket    string `json:"ticket"`
			ExpiresIn int    `json:"expires_in"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode ticket: %v", err)
		}
		if len(payload.Ticket) != 32 || payload.ExpiresIn != 30 {
			t.Fatalf("ticket payload = %+v", payload)
		}
		return payload.Ticket
	}

	t.Run("events requires ticket", func(t *testing.T) {
		for _, path := range []string{"/api/v1/events", "/api/v1/events?ticket=", "/api/v1/events?ticket=deadbeef"} {
			rec := doJSON(t, h, http.MethodGet, path, "", nil)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s: status = %d", path, rec.Code)
			}
		}
	})

	t.Run("expired ticket rejected", func(t *testing.T) {
		ticket := issue()
		advance(30 * time.Second)
		rec := doJSON(t, h, http.MethodGet, "/api/v1/events?ticket="+ticket, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("ticket is single use", func(t *testing.T) {
		ticket := issue()
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/events?ticket="+ticket, nil)
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			h.ServeHTTP(rec, req)
			close(done)
		}()
		// Wait until the handler has written the ready frame.
		deadline := time.Now().Add(time.Second)
		for !strings.Contains(rec.Body.String(), "event: ready") {
			if time.Now().After(deadline) {
				t.Fatalf("no ready frame; body=%q", rec.Body.String())
			}
			time.Sleep(time.Millisecond)
		}
		replay := doJSON(t, h, http.MethodGet, "/api/v1/events?ticket="+ticket, "", nil)
		if replay.Code != http.StatusUnauthorized {
			t.Fatalf("replay status = %d", replay.Code)
		}
		cancel()
		<-done
	})
}

func nextSSE(t *testing.T, sc *bufio.Scanner) (event, data string) {
	t.Helper()
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case line == "":
			return event, data
		}
	}
	t.Fatalf("sse stream ended: %v", sc.Err())
	return "", ""
}

func TestEventsStreamsLogs(t *testing.T) {
	ring := kernel.NewLogRing(10)
	h := newTestServer(t, func(o *server.Options) {
		o.Ring = ring
		o.TicketTTL = 30 * time.Second
		o.Heartbeat = time.Hour
	}).Handler()
	srv := httptest.NewServer(h)
	defer srv.Close()

	// Issue a ticket over real HTTP.
	body, _ := json.Marshal(map[string]any{})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/events/ticket", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("issue ticket: %v", err)
	}
	var issued struct {
		Ticket string `json:"ticket"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&issued); err != nil {
		t.Fatalf("decode ticket: %v", err)
	}
	resp.Body.Close()
	if issued.Ticket == "" {
		t.Fatalf("empty ticket")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	streamReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events?ticket="+issued.Ticket, nil)
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatalf("connect sse: %v", err)
	}
	defer streamResp.Body.Close()
	if streamResp.StatusCode != http.StatusOK {
		t.Fatalf("sse status = %d", streamResp.StatusCode)
	}
	if ct := streamResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	sc := bufio.NewScanner(streamResp.Body)
	if ev, data := nextSSE(t, sc); ev != "ready" || data != `{"ok":true}` {
		t.Fatalf("first frame = %q %q", ev, data)
	}
	ev, data := nextSSE(t, sc)
	if ev != "status" || !strings.Contains(data, `"version":"test-1"`) {
		t.Fatalf("status frame = %q %q", ev, data)
	}

	ring.Add(kernel.LogEntry{Level: "warn", Message: "hello stream", Attrs: map[string]any{"k": "v"}})
	ev, data = nextSSE(t, sc)
	if ev != "log" {
		t.Fatalf("event = %q data = %q", ev, data)
	}
	var entry kernel.LogEntry
	if err := json.Unmarshal([]byte(data), &entry); err != nil {
		t.Fatalf("decode entry: %v (data=%q)", err, data)
	}
	if entry.Level != "warn" || entry.Message != "hello stream" || entry.Attrs["k"] != "v" {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestEventsHeartbeat(t *testing.T) {
	ring := kernel.NewLogRing(10)
	h := newTestServer(t, func(o *server.Options) {
		o.Ring = ring
		o.Heartbeat = 15 * time.Millisecond
	}).Handler()
	srv := httptest.NewServer(h)
	defer srv.Close()

	body, _ := json.Marshal(map[string]any{})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/events/ticket", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("issue ticket: %v", err)
	}
	var issued struct {
		Ticket string `json:"ticket"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&issued)
	resp.Body.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	streamReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events?ticket="+issued.Ticket, nil)
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatalf("connect sse: %v", err)
	}
	defer streamResp.Body.Close()
	sc := bufio.NewScanner(streamResp.Body)
	if ev, _ := nextSSE(t, sc); ev != "ready" {
		t.Fatalf("first frame event = %q", ev)
	}
	if ev, _ := nextSSE(t, sc); ev != "status" {
		t.Fatalf("status frame event = %q", ev)
	}
	pingSeen := false
	for i := 0; i < 5 && !pingSeen; i++ {
		ev, data := nextSSE(t, sc)
		if ev == "" && data == "" {
			pingSeen = true
		}
	}
	if !pingSeen {
		t.Fatal("no heartbeat ping received")
	}
}

func TestEventsStreamsBusEvents(t *testing.T) {
	bus := kernel.NewBus()
	defer bus.Close()
	h := newTestServer(t, func(o *server.Options) {
		o.Ring = kernel.NewLogRing(10)
		o.Bus = bus
		o.Heartbeat = time.Hour
	}).Handler()
	srv := httptest.NewServer(h)
	defer srv.Close()

	body, _ := json.Marshal(map[string]any{})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/events/ticket", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("issue ticket: %v", err)
	}
	var issued struct {
		Ticket string `json:"ticket"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&issued)
	resp.Body.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	streamReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events?ticket="+issued.Ticket, nil)
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatalf("connect sse: %v", err)
	}
	defer streamResp.Body.Close()
	sc := bufio.NewScanner(streamResp.Body)
	if ev, _ := nextSSE(t, sc); ev != "ready" {
		t.Fatalf("first frame event = %q", ev)
	}
	if ev, _ := nextSSE(t, sc); ev != "status" {
		t.Fatalf("status frame event = %q", ev)
	}

	pubCtx := context.Background()
	if err := bus.Publish(pubCtx, kernel.Event{
		Topic:     kernel.TopicMessageInbound,
		ChannelID: "qq-main",
		Payload:   map[string]any{"direction": "inbound", "preview": "你好", "length": 2},
	}); err != nil {
		t.Fatalf("publish inbound: %v", err)
	}
	ev, data := nextSSE(t, sc)
	if ev != "message" || !strings.Contains(data, `"direction":"inbound"`) || !strings.Contains(data, `"preview":"你好"`) {
		t.Fatalf("message frame = %q %q", ev, data)
	}
	if err := bus.Publish(pubCtx, kernel.Event{
		Topic:     kernel.TopicMessageOutbound,
		ChannelID: "qq-main",
		Payload:   map[string]any{"direction": "outbound", "preview": "回复", "length": 2},
	}); err != nil {
		t.Fatalf("publish outbound: %v", err)
	}
	ev, data = nextSSE(t, sc)
	if ev != "message" || !strings.Contains(data, `"direction":"outbound"`) {
		t.Fatalf("outbound message frame = %q %q", ev, data)
	}
	if err := bus.Publish(pubCtx, kernel.Event{
		Topic:     kernel.TopicUsage,
		ChannelID: "qq-main",
		SessionID: "s1",
		Payload:   map[string]any{"provider": "fake", "model": "fake-model", "input_tokens": 10},
	}); err != nil {
		t.Fatalf("publish usage: %v", err)
	}
	ev, data = nextSSE(t, sc)
	if ev != "usage" || !strings.Contains(data, `"input_tokens":10`) {
		t.Fatalf("usage frame = %q %q", ev, data)
	}
}

func TestDebugChat(t *testing.T) {
	chatter := &fakeChatter{
		result: server.DebugResult{
			Reply:      "你好呀",
			Model:      "m1",
			Provider:   "openai",
			Usage:      server.DebugUsage{InputTokens: 3, OutputTokens: 4, CachedTokens: 1},
			Iterations: 1,
		},
	}
	h := newTestServer(t, func(o *server.Options) { o.Debug = chatter }).Handler()

	t.Run("success", func(t *testing.T) {
		rec := doJSON(t, h, http.MethodPost, "/api/v1/debug/chat", testToken, map[string]string{"message": "  hi  "})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
		var got server.DebugResult
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.Reply != "你好呀" || got.Model != "m1" || got.Provider != "openai" || got.Iterations != 1 || got.Usage.InputTokens != 3 {
			t.Fatalf("result = %+v", got)
		}
		chatter.mu.Lock()
		gotMsg, calls := chatter.got, chatter.calls
		chatter.mu.Unlock()
		if gotMsg != "hi" || calls != 1 {
			t.Fatalf("chatter got=%q calls=%d", gotMsg, calls)
		}
	})

	t.Run("requires auth", func(t *testing.T) {
		rec := doJSON(t, h, http.MethodPost, "/api/v1/debug/chat", "", map[string]string{"message": "hi"})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("bad json", func(t *testing.T) {
		rec := doJSON(t, h, http.MethodPost, "/api/v1/debug/chat", testToken, "{not json")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("empty message", func(t *testing.T) {
		rec := doJSON(t, h, http.MethodPost, "/api/v1/debug/chat", testToken, map[string]string{"message": "   "})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("wrong method", func(t *testing.T) {
		rec := doJSON(t, h, http.MethodGet, "/api/v1/debug/chat", testToken, nil)
		if rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("chatter error maps to 502", func(t *testing.T) {
		failing := &fakeChatter{err: errors.New("模型服务暂时不可用，稍后再试。")}
		h := newTestServer(t, func(o *server.Options) { o.Debug = failing }).Handler()
		rec := doJSON(t, h, http.MethodPost, "/api/v1/debug/chat", testToken, map[string]string{"message": "hi"})
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d", rec.Code)
		}
		var eb struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &eb)
		if eb.Error != "模型服务暂时不可用，稍后再试。" {
			t.Fatalf("error body = %q", eb.Error)
		}
	})

	t.Run("nil debug returns 501", func(t *testing.T) {
		h := newTestServer(t, nil).Handler()
		rec := doJSON(t, h, http.MethodPost, "/api/v1/debug/chat", testToken, map[string]string{"message": "hi"})
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("status = %d", rec.Code)
		}
	})
}

func TestStaticAndUnknownAPI(t *testing.T) {
	static := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<html>peanuts console</html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('ok')")},
	}
	h := newTestServer(t, func(o *server.Options) { o.Static = static }).Handler()

	rec := doJSON(t, h, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "peanuts console") {
		t.Fatalf("index: status=%d body=%q", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodGet, "/assets/app.js", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "console.log") {
		t.Fatalf("asset: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Unknown API routes return JSON 404 (with auth for known prefixes).
	rec = doJSON(t, h, http.MethodGet, "/api/v1/nope", testToken, nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("api 404: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Without static FS, root is 404.
	h = newTestServer(t, nil).Handler()
	rec = doJSON(t, h, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("no static: status=%d", rec.Code)
	}
}

func TestRunListenError(t *testing.T) {
	// Reserve a port then ask the server to listen on it via an invalid addr
	// to force a deterministic listen error without touching the network.
	s := newTestServer(t, func(o *server.Options) { o.Addr = "256.256.256.256:notaport" })
	err := s.Run(context.Background())
	if err == nil {
		t.Fatal("expected listen error")
	}
	if !strings.Contains(fmt.Sprint(err), "server: listen") {
		t.Fatalf("err = %v", err)
	}
}

type fakeBinder struct {
	mu      sync.Mutex
	state   server.BindState
	actions map[string]func() (server.BindState, error)
	calls   []string
}

func (f *fakeBinder) BindState(_ string) server.BindState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

func (f *fakeBinder) run(action string, ctx context.Context) (server.BindState, error) {
	f.mu.Lock()
	f.calls = append(f.calls, action)
	fn := f.actions[action]
	f.mu.Unlock()
	if fn == nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.state, nil
	}
	st, err := fn()
	f.mu.Lock()
	f.state = st
	f.mu.Unlock()
	return st, err
}

func (f *fakeBinder) StartBind(ctx context.Context, _ string) (server.BindState, error) {
	return f.run("start", ctx)
}

func (f *fakeBinder) RefreshBind(ctx context.Context, _ string) (server.BindState, error) {
	return f.run("refresh", ctx)
}

func (f *fakeBinder) Unbind(ctx context.Context, _ string) (server.BindState, error) {
	return f.run("unbind", ctx)
}

func TestBindEndpoints(t *testing.T) {
	b := &fakeBinder{state: server.BindState{ChannelID: "qq-main", Phase: "idle"}}
	b.actions = map[string]func() (server.BindState, error){
		"start": func() (server.BindState, error) {
			return server.BindState{ChannelID: "qq-main", Phase: "waiting", URL: "https://q.qq.com/qqbot/openclaw/connect.html?task_id=t1&source=peanuts&_wv=2"}, nil
		},
		"refresh": func() (server.BindState, error) {
			return server.BindState{ChannelID: "qq-main", Phase: "waiting", URL: "https://q.qq.com/qqbot/openclaw/connect.html?task_id=t2&source=peanuts&_wv=2"}, nil
		},
		"unbind": func() (server.BindState, error) {
			return server.BindState{ChannelID: "qq-main", Phase: "idle"}, nil
		},
	}
	h := newTestServer(t, func(o *server.Options) { o.Binder = b }).Handler()

	// Auth is required.
	for _, m := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/bind/qq"},
		{http.MethodPost, "/api/v1/bind/qq/start"},
		{http.MethodPost, "/api/v1/bind/qq/refresh"},
		{http.MethodPost, "/api/v1/bind/qq/unbind"},
	} {
		rec := doJSON(t, h, m.method, m.path, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without token = %d, want 401", m.method, m.path, rec.Code)
		}
	}

	rec := doJSON(t, h, http.MethodGet, "/api/v1/bind/qq", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET bind = %d", rec.Code)
	}
	var st server.BindState
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if st.ChannelID != "qq-main" || st.Phase != "idle" {
		t.Fatalf("state = %+v", st)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/bind/qq/start", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	st = server.BindState{}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	if st.Phase != "waiting" || !strings.Contains(st.URL, "task_id=t1") {
		t.Fatalf("start state = %+v", st)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/bind/qq/refresh", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "task_id=t2") {
		t.Fatalf("refresh body = %s", rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/bind/qq/unbind", testToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("unbind = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"phase":"idle"`) {
		t.Fatalf("unbind body = %s", rec.Body.String())
	}

	b.mu.Lock()
	calls := append([]string(nil), b.calls...)
	b.mu.Unlock()
	if strings.Join(calls, ",") != "start,refresh,unbind" {
		t.Fatalf("binder calls = %v", calls)
	}
}

func TestBindEndpointErrorsAndUnavailable(t *testing.T) {
	t.Run("binder nil", func(t *testing.T) {
		h := newTestServer(t, nil).Handler()
		for _, m := range []struct{ method, path string }{
			{http.MethodGet, "/api/v1/bind/qq"},
			{http.MethodPost, "/api/v1/bind/qq/start"},
		} {
			rec := doJSON(t, h, m.method, m.path, testToken, nil)
			if rec.Code != http.StatusNotImplemented {
				t.Errorf("%s %s = %d, want 501", m.method, m.path, rec.Code)
			}
		}
	})

	t.Run("upstream failure is 502", func(t *testing.T) {
		b := &fakeBinder{state: server.BindState{ChannelID: "qq-main", Phase: "failed", Reason: "boom"}}
		b.actions = map[string]func() (server.BindState, error){
			"start": func() (server.BindState, error) {
				return server.BindState{ChannelID: "qq-main", Phase: "failed", Reason: "boom"}, errors.New("boom")
			},
		}
		h := newTestServer(t, func(o *server.Options) { o.Binder = b }).Handler()
		rec := doJSON(t, h, http.MethodPost, "/api/v1/bind/qq/start", testToken, nil)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "boom") {
			t.Fatalf("body = %s", rec.Body.String())
		}
	})

	t.Run("locked is 409 with locked_by", func(t *testing.T) {
		b := &fakeBinder{state: server.BindState{ChannelID: "qq-main", Phase: "bound", Bound: true, LockedBy: "file"}}
		b.actions = map[string]func() (server.BindState, error){
			"refresh": func() (server.BindState, error) {
				return b.state, errors.New("locked")
			},
		}
		h := newTestServer(t, func(o *server.Options) { o.Binder = b }).Handler()
		rec := doJSON(t, h, http.MethodPost, "/api/v1/bind/qq/refresh", testToken, nil)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409", rec.Code)
		}
		var body struct {
			Error    string `json:"error"`
			LockedBy string `json:"locked_by"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.LockedBy != "file" || body.Error != "locked" {
			t.Fatalf("body = %+v", body)
		}
	})

	t.Run("unavailable is 409", func(t *testing.T) {
		b := &fakeBinder{state: server.BindState{Phase: "unavailable", Reason: "no channel"}}
		b.actions = map[string]func() (server.BindState, error){
			"start": func() (server.BindState, error) {
				return b.state, errors.New("no channel")
			},
		}
		h := newTestServer(t, func(o *server.Options) { o.Binder = b }).Handler()
		rec := doJSON(t, h, http.MethodPost, "/api/v1/bind/qq/start", testToken, nil)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409", rec.Code)
		}
	})

	t.Run("unbind storage failure is 500", func(t *testing.T) {
		b := &fakeBinder{state: server.BindState{ChannelID: "qq-main", Phase: "bound", Bound: true}}
		b.actions = map[string]func() (server.BindState, error){
			"unbind": func() (server.BindState, error) {
				return b.state, errors.New("db down")
			},
		}
		h := newTestServer(t, func(o *server.Options) { o.Binder = b }).Handler()
		rec := doJSON(t, h, http.MethodPost, "/api/v1/bind/qq/unbind", testToken, nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
	})
}

func TestStatusDynamicWarnings(t *testing.T) {
	cur := []string{"first"}
	var mu sync.Mutex
	h := newTestServer(t, func(o *server.Options) {
		o.Warnings = []string{"static"}
		o.WarningsFn = func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), cur...)
		}
	}).Handler()
	read := func() []string {
		rec := doJSON(t, h, http.MethodGet, "/api/v1/status", testToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		var resp struct {
			Warnings []string `json:"config_warnings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return resp.Warnings
	}
	if got := read(); len(got) != 1 || got[0] != "first" {
		t.Fatalf("warnings = %v", got)
	}
	mu.Lock()
	cur = nil
	mu.Unlock()
	if got := read(); len(got) != 0 {
		t.Fatalf("warnings after clear = %v", got)
	}
}
