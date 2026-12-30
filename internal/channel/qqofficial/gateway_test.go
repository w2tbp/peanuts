package qqofficial

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func testWSURL(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func waitJob(t *testing.T, jobs <-chan dispatchJob) dispatchJob {
	t.Helper()
	select {
	case j := <-jobs:
		return j
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for dispatch")
		return dispatchJob{}
	}
}

func waitAuth(t *testing.T, ch <-chan map[string]any) map[string]any {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for auth frame")
		return nil
	}
}

func TestGatewayIdentifyDispatchDedupeAndResume(t *testing.T) {
	var connects atomic.Int32
	identifies := make(chan map[string]any, 4)
	resumes := make(chan map[string]any, 4)
	closeFirst := make(chan struct{})
	var closeFirstOnce sync.Once
	triggerClose := func() { closeFirstOnce.Do(func() { close(closeFirst) }) }

	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		n := connects.Add(1)
		_ = ws.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 500}})

		_, raw, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var f dispatchFrame
		if err := json.Unmarshal(raw, &f); err != nil {
			return
		}
		var authData map[string]any
		_ = json.Unmarshal(f.D, &authData)
		switch f.Op {
		case opIdentify:
			identifies <- authData
		case opResume:
			resumes <- authData
		default:
			return
		}

		if n == 1 {
			_ = ws.WriteJSON(map[string]any{"op": 0, "s": 1, "t": "READY", "d": map[string]any{"session_id": "sess-1"}})
			_ = ws.WriteJSON(map[string]any{"op": 0, "s": 2, "t": "C2C_MESSAGE_CREATE", "d": map[string]any{
				"id": "m1", "content": "hi", "author": map[string]any{"user_openid": "u1"},
			}})
			// Duplicate seq 2 must be skipped.
			_ = ws.WriteJSON(map[string]any{"op": 0, "s": 2, "t": "C2C_MESSAGE_CREATE", "d": map[string]any{
				"id": "m1-dup", "content": "dup", "author": map[string]any{"user_openid": "u1"},
			}})
			_ = ws.WriteJSON(map[string]any{"op": 0, "s": 3, "t": "GROUP_AT_MESSAGE_CREATE", "d": map[string]any{
				"id": "g1", "group_openid": "grp1", "content": "at", "author": map[string]any{"member_openid": "mem1"},
			}})
			select {
			case <-closeFirst:
			case <-time.After(3 * time.Second):
			}
			_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1001, "going away"), time.Now().Add(time.Second))
			return
		}

		// Second connection: expect resume, then RESUMED + one more dispatch.
		_ = ws.WriteJSON(map[string]any{"op": 0, "s": 3, "t": "RESUMED", "d": map[string]any{}})
		_ = ws.WriteJSON(map[string]any{"op": 0, "s": 4, "t": "C2C_MESSAGE_CREATE", "d": map[string]any{
			"id": "m2", "content": "after", "author": map[string]any{"user_openid": "u1"},
		}})
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	jobs := make(chan dispatchJob, 16)
	var mu sync.Mutex
	var states []string
	gw := NewGateway(GatewayConfig{
		Token:      func(ctx context.Context) (string, error) { return "tok", nil },
		GatewayURL: func(ctx context.Context) (string, error) { return testWSURL(srv), nil },
		Intents:    DefaultIntents,
		Shard:      [2]int{0, 1},
		OnDispatch: func(ctx context.Context, tp string, s int64, d json.RawMessage) {
			jobs <- dispatchJob{t: tp, s: s, d: d}
		},
		OnState: func(state string, err error) {
			mu.Lock()
			states = append(states, state)
			mu.Unlock()
		},
		Log:         discardLogger(),
		BackoffBase: 5 * time.Millisecond,
		BackoffMax:  20 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- gw.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Errorf("Run returned error after cancel: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("Run did not stop after cancel")
		}
	}()

	// Identify payload.
	identify := waitAuth(t, identifies)
	if identify["token"] != "QQBot tok" {
		t.Errorf("identify token = %v", identify["token"])
	}
	if identify["intents"] != float64(DefaultIntents) {
		t.Errorf("identify intents = %v", identify["intents"])
	}
	shard, _ := identify["shard"].([]any)
	if len(shard) != 2 || shard[0] != float64(0) || shard[1] != float64(1) {
		t.Errorf("identify shard = %v", identify["shard"])
	}
	if props, _ := identify["properties"].(map[string]any); props == nil {
		t.Errorf("identify properties missing: %v", identify)
	}

	// Dispatch order: READY(1), C2C(2), GROUP_AT(3), then RESUMED(3) + C2C(4).
	j := waitJob(t, jobs)
	if j.t != "READY" || j.s != 1 {
		t.Fatalf("job0 = %s s=%d", j.t, j.s)
	}
	j = waitJob(t, jobs)
	if j.t != "C2C_MESSAGE_CREATE" || j.s != 2 {
		t.Fatalf("job1 = %s s=%d", j.t, j.s)
	}
	var m1 messageEvent
	_ = json.Unmarshal(j.d, &m1)
	if m1.ID != "m1" {
		t.Errorf("job1 id = %q (duplicate seq should have been skipped)", m1.ID)
	}
	j = waitJob(t, jobs)
	if j.t != "GROUP_AT_MESSAGE_CREATE" || j.s != 3 {
		t.Fatalf("job2 = %s s=%d", j.t, j.s)
	}
	triggerClose()

	// Resume payload on the second connection.
	resume := waitAuth(t, resumes)
	if resume["token"] != "QQBot tok" || resume["session_id"] != "sess-1" || resume["seq"] != float64(3) {
		t.Errorf("resume payload = %v", resume)
	}
	j = waitJob(t, jobs)
	if j.t != "RESUMED" || j.s != 3 {
		t.Fatalf("job3 = %s s=%d", j.t, j.s)
	}
	j = waitJob(t, jobs)
	if j.t != "C2C_MESSAGE_CREATE" || j.s != 4 {
		t.Fatalf("job4 = %s s=%d", j.t, j.s)
	}
	var m2 messageEvent
	_ = json.Unmarshal(j.d, &m2)
	if m2.ID != "m2" {
		t.Errorf("job4 id = %q", m2.ID)
	}

	// No extra dispatches (duplicate seq must not have produced a job).
	select {
	case extra := <-jobs:
		t.Errorf("unexpected extra dispatch: %s s=%d", extra.t, extra.s)
	case <-time.After(100 * time.Millisecond):
	}
	select {
	case extra := <-identifies:
		t.Errorf("second identify happened, expected resume: %v", extra)
	default:
	}

	mu.Lock()
	defer mu.Unlock()
	var sawConnected bool
	for _, s := range states {
		if s == GatewayStateConnected {
			sawConnected = true
		}
	}
	if !sawConnected {
		t.Errorf("states = %v, want connected", states)
	}
}

func TestGatewaySessionResetReidentifies(t *testing.T) {
	var connects atomic.Int32
	identifies := make(chan map[string]any, 4)
	resumes := make(chan map[string]any, 4)

	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		n := connects.Add(1)
		_ = ws.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 500}})
		_, raw, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var f dispatchFrame
		if err := json.Unmarshal(raw, &f); err != nil {
			return
		}
		var authData map[string]any
		_ = json.Unmarshal(f.D, &authData)
		if f.Op == opIdentify {
			identifies <- authData
		} else if f.Op == opResume {
			resumes <- authData
		}
		if n == 1 {
			_ = ws.WriteJSON(map[string]any{"op": 0, "s": 1, "t": "READY", "d": map[string]any{"session_id": "sess-old"}})
			_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4009, "session timeout"), time.Now().Add(time.Second))
			return
		}
		_ = ws.WriteJSON(map[string]any{"op": 0, "s": 1, "t": "READY", "d": map[string]any{"session_id": "sess-new"}})
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	connected := make(chan struct{}, 4)
	gw := NewGateway(GatewayConfig{
		Token:      func(ctx context.Context) (string, error) { return "tok", nil },
		GatewayURL: func(ctx context.Context) (string, error) { return testWSURL(srv), nil },
		OnState: func(state string, err error) {
			if state == GatewayStateConnected {
				select {
				case connected <- struct{}{}:
				default:
				}
			}
		},
		Log:         discardLogger(),
		BackoffBase: 5 * time.Millisecond,
		BackoffMax:  20 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- gw.Run(ctx) }()

	waitAuth(t, identifies)
	// After close 4009 the session must be dropped: expect a fresh identify.
	waitAuth(t, identifies)
	select {
	case r := <-resumes:
		t.Fatalf("unexpected resume after session reset: %v", r)
	default:
	}
	// Wait until the second connection is ready, then stop.
	select {
	case <-connected:
	case <-time.After(2 * time.Second):
		t.Fatal("second connection never became ready")
	}
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("Run error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestGatewayFatalCloseStops(t *testing.T) {
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		_ = ws.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 500}})
		_, _, _ = ws.ReadMessage()
		_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4004, "invalid token"), time.Now().Add(time.Second))
	}))
	defer srv.Close()

	var mu sync.Mutex
	var states []string
	gw := NewGateway(GatewayConfig{
		Token:      func(ctx context.Context) (string, error) { return "tok", nil },
		GatewayURL: func(ctx context.Context) (string, error) { return testWSURL(srv), nil },
		OnState: func(state string, err error) {
			mu.Lock()
			states = append(states, state)
			mu.Unlock()
		},
		Log:         discardLogger(),
		BackoffBase: 5 * time.Millisecond,
		BackoffMax:  20 * time.Millisecond,
	})

	errCh := make(chan error, 1)
	go func() { errCh <- gw.Run(context.Background()) }()
	select {
	case err := <-errCh:
		var fatal *fatalCloseError
		if !errors.As(err, &fatal) || fatal.Code != 4004 {
			t.Fatalf("Run error = %#v, want fatal 4004", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return on fatal close")
	}
	mu.Lock()
	defer mu.Unlock()
	last := ""
	if len(states) > 0 {
		last = states[len(states)-1]
	}
	if last != GatewayStateFatal {
		t.Errorf("states = %v, want last fatal", states)
	}
}

func TestGatewayHeartbeatWatchdog(t *testing.T) {
	upgrader := websocket.Upgrader{}
	closed := make(chan struct{})
	var closedOnce sync.Once
	var heartbeats atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		_ = ws.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 40}})
		for {
			_, raw, err := ws.ReadMessage()
			if err != nil {
				closedOnce.Do(func() { close(closed) })
				return
			}
			var f dispatchFrame
			if json.Unmarshal(raw, &f) == nil && f.Op == opHeartbeat {
				heartbeats.Add(1)
			}
			// Deliberately never send HEARTBEAT_ACK.
		}
	}))
	defer srv.Close()

	gw := NewGateway(GatewayConfig{
		Token:       func(ctx context.Context) (string, error) { return "tok", nil },
		GatewayURL:  func(ctx context.Context) (string, error) { return testWSURL(srv), nil },
		Log:         discardLogger(),
		BackoffBase: 20 * time.Millisecond,
		BackoffMax:  50 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- gw.Run(ctx) }()

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("connection was not closed by heartbeat watchdog")
	}
	if heartbeats.Load() < 1 {
		t.Errorf("expected at least one heartbeat before timeout, got %d", heartbeats.Load())
	}
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("Run error after cancel = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after cancel")
	}
}
