package qqofficial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// Gateway opcodes.
const (
	opDispatch       = 0
	opHeartbeat      = 1
	opIdentify       = 2
	opResume         = 6
	opReconnect      = 7
	opInvalidSession = 9
	opHello          = 10
	opHeartbeatAck   = 11
)

// Intents for QQ official bot events.
const (
	IntentGroupMember = 1 << 24 // GROUP_MEMBER_EVENT
	IntentGroupAndC2C = 1 << 25 // GROUP_AND_C2C_EVENT
	IntentInteraction = 1 << 26 // INTERACTION
	DefaultIntents    = IntentGroupAndC2C | IntentInteraction
)

const (
	defaultHeartbeatInterval = 30 * time.Second
	defaultDialTimeout       = 15 * time.Second
	defaultWriteTimeout      = 10 * time.Second
	defaultHelloTimeout      = 30 * time.Second
	defaultBackoffBase       = time.Second
	defaultBackoffMax        = 60 * time.Second
	heartbeatTimeoutFactor   = 5 // timeout = interval * 5 / 2 = 2.5x
	heartbeatTimeoutDivisor  = 2
)

// Gateway lifecycle states reported via GatewayConfig.OnState.
const (
	GatewayStateConnecting   = "connecting"
	GatewayStateConnected    = "connected"
	GatewayStateReconnecting = "reconnecting"
	GatewayStateFatal        = "fatal"
)

// Close codes after which reconnecting is pointless.
var fatalCloseCodes = map[int]bool{
	4004: true, // invalid token
	4010: true, // invalid shard
	4011: true, // sharding required
	4012: true, // invalid API version
	4013: true, // invalid intents
	4014: true, // disallowed intents
	4914: true, // bot offline
	4915: true, // bot banned
}

// Close codes meaning the session cannot be resumed; drop it and identify anew.
var sessionResetCloseCodes = map[int]bool{
	4006: true, // invalid session id
	4007: true, // invalid seq
	4009: true, // session timed out
	4902: true, // session timeout
}

var (
	errReconnectRequested = errors.New("qq gateway: server requested reconnect")
	errInvalidSession     = errors.New("qq gateway: invalid session")
	errHeartbeatTimeout   = errors.New("qq gateway: heartbeat ack timeout")
)

type fatalCloseError struct {
	Code   int
	Reason string
}

func (e *fatalCloseError) Error() string {
	return fmt.Sprintf("qq gateway: fatal close code %d (%s)", e.Code, e.Reason)
}

// GatewayConfig configures the QQ WebSocket gateway client.
type GatewayConfig struct {
	Token       func(ctx context.Context) (string, error)
	GatewayURL  func(ctx context.Context) (string, error)
	Intents     int
	Shard       [2]int
	OnDispatch  func(ctx context.Context, t string, s int64, d json.RawMessage)
	OnState     func(state string, err error)
	Log         *slog.Logger
	Dialer      *websocket.Dialer
	BackoffBase time.Duration
	BackoffMax  time.Duration
}

// Gateway maintains the QQ bot WebSocket session: hello/identify/resume,
// heartbeats with ack watchdog, seq dedupe and reconnect with backoff.
type Gateway struct {
	cfg GatewayConfig
	log *slog.Logger

	sessionMu sync.Mutex
	sessionID string
	seq       atomic.Int64
}

func NewGateway(cfg GatewayConfig) *Gateway {
	if cfg.Intents == 0 {
		cfg.Intents = DefaultIntents
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Dialer == nil {
		cfg.Dialer = &websocket.Dialer{HandshakeTimeout: defaultDialTimeout}
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = defaultBackoffBase
	}
	if cfg.BackoffMax <= 0 {
		cfg.BackoffMax = defaultBackoffMax
	}
	if cfg.BackoffMax < cfg.BackoffBase {
		cfg.BackoffMax = cfg.BackoffBase
	}
	return &Gateway{cfg: cfg, log: cfg.Log}
}

type dispatchJob struct {
	t string
	s int64
	d json.RawMessage
}

// Run blocks until ctx is cancelled or a fatal gateway error occurs.
func (g *Gateway) Run(ctx context.Context) error {
	jobs := make(chan dispatchJob, 256)
	workerCtx, workerCancel := context.WithCancel(ctx)
	var workerWg sync.WaitGroup
	workerWg.Add(1)
	go func() {
		defer workerWg.Done()
		for {
			select {
			case <-workerCtx.Done():
				return
			case job := <-jobs:
				if g.cfg.OnDispatch != nil {
					g.cfg.OnDispatch(workerCtx, job.t, job.s, job.d)
				}
			}
		}
	}()
	defer func() {
		workerCancel()
		workerWg.Wait()
	}()

	attempt := 0
	for {
		if ctx.Err() != nil {
			return nil
		}
		g.state(GatewayStateConnecting, nil)

		ready, immediate, err := g.connectOnce(ctx, jobs)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			// Connection ended cleanly; retry after a short backoff.
			err = errors.New("qq gateway: connection closed")
		}

		var fatal *fatalCloseError
		if errors.As(err, &fatal) {
			g.state(GatewayStateFatal, err)
			return err
		}
		if ready {
			attempt = 0
		}
		g.log.Warn("qq gateway disconnected", "err", err, "ready", ready, "attempt", attempt)

		if immediate {
			continue
		}
		g.state(GatewayStateReconnecting, err)
		delay := g.backoffDelay(attempt)
		attempt++
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

func (g *Gateway) backoffDelay(attempt int) time.Duration {
	d := g.cfg.BackoffBase
	for i := 0; i < attempt && d < g.cfg.BackoffMax; i++ {
		d *= 2
	}
	if d > g.cfg.BackoffMax {
		d = g.cfg.BackoffMax
	}
	return d
}

func (g *Gateway) state(state string, err error) {
	if g.cfg.OnState != nil {
		g.cfg.OnState(state, err)
	}
}

func (g *Gateway) getSession() (string, int64) {
	g.sessionMu.Lock()
	defer g.sessionMu.Unlock()
	return g.sessionID, g.seq.Load()
}

func (g *Gateway) setSession(id string) {
	g.sessionMu.Lock()
	g.sessionID = id
	g.sessionMu.Unlock()
}

func (g *Gateway) clearSession() {
	g.sessionMu.Lock()
	g.sessionID = ""
	g.seq.Store(0)
	g.sessionMu.Unlock()
}

// connectOnce opens one WS connection and serves it until it ends.
// It returns ready=true if READY/RESUMED was received on this connection,
// and immediate=true when the server asked to reconnect without backoff.
func (g *Gateway) connectOnce(ctx context.Context, jobs chan<- dispatchJob) (ready, immediate bool, err error) {
	if g.cfg.GatewayURL == nil || g.cfg.Token == nil {
		return false, false, errors.New("qq gateway: missing GatewayURL or Token")
	}
	wsURL, err := g.cfg.GatewayURL(ctx)
	if err != nil {
		return false, false, fmt.Errorf("qq gateway: fetch url: %w", err)
	}
	token, err := g.cfg.Token(ctx)
	if err != nil {
		return false, false, fmt.Errorf("qq gateway: get token: %w", err)
	}

	conn, _, err := g.cfg.Dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return false, false, fmt.Errorf("qq gateway: dial: %w", err)
	}
	defer conn.Close()

	// Close the socket when ctx is cancelled so ReadMessage unblocks.
	stopWatch := make(chan struct{})
	var watchWg sync.WaitGroup
	watchWg.Add(1)
	go func() {
		defer watchWg.Done()
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()
	defer func() {
		close(stopWatch)
		watchWg.Wait()
	}()

	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(defaultWriteTimeout))
		return conn.WriteJSON(v)
	}

	// 1. hello
	_ = conn.SetReadDeadline(time.Now().Add(defaultHelloTimeout))
	_, helloRaw, err := conn.ReadMessage()
	if err != nil {
		return false, false, fmt.Errorf("qq gateway: read hello: %w", err)
	}
	_ = conn.SetReadDeadline(time.Time{})
	var hello dispatchFrame
	if err := json.Unmarshal(helloRaw, &hello); err != nil || hello.Op != opHello {
		return false, false, fmt.Errorf("qq gateway: unexpected first frame: %s", truncate(string(helloRaw), 200))
	}
	var helloData struct {
		HeartbeatInterval int `json:"heartbeat_interval"`
	}
	if err := json.Unmarshal(hello.D, &helloData); err != nil {
		return false, false, fmt.Errorf("qq gateway: decode hello: %w", err)
	}
	interval := time.Duration(helloData.HeartbeatInterval) * time.Millisecond
	if interval <= 0 {
		interval = defaultHeartbeatInterval
	}

	// 2. identify or resume
	sessionID, lastSeq := g.getSession()
	if sessionID != "" && lastSeq > 0 {
		err = writeJSON(map[string]any{
			"op": opResume,
			"d": map[string]any{
				"token":      "QQBot " + token,
				"session_id": sessionID,
				"seq":        lastSeq,
			},
		})
	} else {
		g.seq.Store(0)
		err = writeJSON(map[string]any{
			"op": opIdentify,
			"d": map[string]any{
				"token":   "QQBot " + token,
				"intents": g.cfg.Intents,
				"shard":   g.cfg.Shard,
				"properties": map[string]string{
					"$os":      "linux",
					"$browser": "peanuts",
					"$device":  "peanuts",
				},
			},
		})
	}
	if err != nil {
		return false, false, fmt.Errorf("qq gateway: send auth: %w", err)
	}

	// 3. heartbeat loop with ack watchdog
	var lastAck atomic.Int64
	lastAck.Store(time.Now().UnixNano())
	var hbErr atomic.Value // error
	hbCtx, hbCancel := context.WithCancel(context.Background())
	var hbWg sync.WaitGroup
	hbWg.Add(1)
	go func() {
		defer hbWg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		timeout := interval * heartbeatTimeoutFactor / heartbeatTimeoutDivisor
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				if time.Since(time.Unix(0, lastAck.Load())) > timeout {
					hbErr.Store(errHeartbeatTimeout)
					_ = conn.Close()
					return
				}
				var d any
				if v := g.seq.Load(); v > 0 {
					d = v
				}
				if err := writeJSON(map[string]any{"op": opHeartbeat, "d": d}); err != nil {
					hbErr.Store(fmt.Errorf("qq gateway: heartbeat write: %w", err))
					_ = conn.Close()
					return
				}
			}
		}
	}()
	defer func() {
		hbCancel()
		hbWg.Wait()
	}()

	// 4. read loop
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			if v := hbErr.Load(); v != nil {
				if e, ok := v.(error); ok {
					return ready, false, e
				}
			}
			return ready, immediate, classifyReadError(err, g)
		}
		var frame dispatchFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			g.log.Warn("qq gateway: bad frame", "err", err, "raw", truncate(string(raw), 200))
			continue
		}
		switch frame.Op {
		case opDispatch:
			handled, becameReady := g.handleDispatch(ctx, frame, jobs)
			if becameReady {
				ready = true
				g.state(GatewayStateConnected, nil)
			}
			_ = handled

		case opHeartbeat:
			var d any
			if v := g.seq.Load(); v > 0 {
				d = v
			}
			if err := writeJSON(map[string]any{"op": opHeartbeat, "d": d}); err != nil {
				return ready, immediate, fmt.Errorf("qq gateway: heartbeat reply: %w", err)
			}

		case opHeartbeatAck:
			lastAck.Store(time.Now().UnixNano())

		case opReconnect:
			return ready, true, errReconnectRequested

		case opInvalidSession:
			g.clearSession()
			return ready, false, errInvalidSession

		case opHello:
			// Duplicate hello; ignore.

		default:
			g.log.Debug("qq gateway: ignored op", "op", frame.Op)
		}
	}
}

// handleDispatch applies session/seq bookkeeping and enqueues the dispatch.
func (g *Gateway) handleDispatch(ctx context.Context, frame dispatchFrame, jobs chan<- dispatchJob) (handled, becameReady bool) {
	switch frame.T {
	case "READY":
		var d struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(frame.D, &d); err == nil && d.SessionID != "" {
			g.setSession(d.SessionID)
		}
		if frame.S != nil {
			g.seq.Store(*frame.S)
		}
		g.log.Info("qq gateway ready", "session_id", g.sessionIDForLog())
		becameReady = true

	case "RESUMED":
		if frame.S != nil {
			g.seq.Store(*frame.S)
		}
		g.log.Info("qq gateway resumed")
		becameReady = true

	default:
		if frame.S != nil {
			// Dispatch frames carry a monotonically increasing seq; resends
			// after resume can repeat already-processed frames.
			if *frame.S <= g.seq.Load() {
				g.log.Debug("qq gateway: duplicate seq skipped", "t", frame.T, "s", *frame.S)
				return false, false
			}
			g.seq.Store(*frame.S)
		}
	}

	var s int64
	if frame.S != nil {
		s = *frame.S
	}
	select {
	case jobs <- dispatchJob{t: frame.T, s: s, d: frame.D}:
	case <-ctx.Done():
	}
	return true, becameReady
}

func (g *Gateway) sessionIDForLog() string {
	id, _ := g.getSession()
	return id
}

func classifyReadError(err error, g *Gateway) error {
	var ce *websocket.CloseError
	if errors.As(err, &ce) {
		if fatalCloseCodes[ce.Code] {
			return &fatalCloseError{Code: ce.Code, Reason: ce.Text}
		}
		if sessionResetCloseCodes[ce.Code] {
			g.clearSession()
		}
		return fmt.Errorf("qq gateway: closed: code=%d text=%q", ce.Code, ce.Text)
	}
	return fmt.Errorf("qq gateway: read: %w", err)
}
