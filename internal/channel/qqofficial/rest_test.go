package qqofficial

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"peanuts/internal/channel"
)

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func tokenHandler(calls *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in["appId"] != "app1" || in["clientSecret"] != "secret" {
			http.Error(w, "bad credentials", http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"access_token":"tok-%d","expires_in":"7200"}`, n)
	}
}

func TestTokenSourceCachingAndRefresh(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(tokenHandler(&calls))
	defer srv.Close()

	ts := NewTokenSource("app1", "secret", srv.URL, srv.Client())
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }

	tok, err := ts.Token(context.Background())
	if err != nil || tok != "tok-1" {
		t.Fatalf("first token = %q err=%v", tok, err)
	}
	tok, err = ts.Token(context.Background())
	if err != nil || tok != "tok-1" || calls.Load() != 1 {
		t.Fatalf("cached token = %q calls=%d err=%v", tok, calls.Load(), err)
	}
	// Invalidate with a stale value must not drop the cached token.
	ts.Invalidate("other")
	if tok, _ := ts.Token(context.Background()); tok != "tok-1" || calls.Load() != 1 {
		t.Fatalf("stale invalidate dropped token: %q calls=%d", tok, calls.Load())
	}
	// Refresh margin is 60s: at ttl-59s the token must be refreshed.
	now = now.Add(7200*time.Second - 59*time.Second)
	tok, err = ts.Token(context.Background())
	if err != nil || tok != "tok-2" || calls.Load() != 2 {
		t.Fatalf("refreshed token = %q calls=%d err=%v", tok, calls.Load(), err)
	}
	ts.Invalidate("tok-2")
	if tok, _ := ts.Token(context.Background()); tok != "tok-3" {
		t.Fatalf("invalidate token = %q", tok)
	}
}

func TestTokenSourceErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"bad"}`))
	}))
	defer srv.Close()
	ts := NewTokenSource("app1", "secret", srv.URL, srv.Client())
	if _, err := ts.Token(context.Background()); err == nil {
		t.Fatal("expected error on non-2xx token response")
	}

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":""}`))
	}))
	defer srv2.Close()
	ts2 := NewTokenSource("app1", "secret", srv2.URL, srv2.Client())
	if _, err := ts2.Token(context.Background()); err == nil {
		t.Fatal("expected error on empty access_token")
	}
}

func TestParseExpiresIn(t *testing.T) {
	cases := map[string]int{
		`7200`:     7200,
		`"7200"`:   7200,
		`" 3600 "`: 3600,
		``:         defaultTokenTTL,
		`0`:        defaultTokenTTL,
		`"abc"`:    defaultTokenTTL,
		`null`:     defaultTokenTTL,
	}
	for raw, want := range cases {
		if got := parseExpiresIn(json.RawMessage(raw)); got != want {
			t.Errorf("parseExpiresIn(%s) = %d, want %d", raw, got, want)
		}
	}
}

func TestClientHeadersPayloadAndBusinessCode(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var lastAuth, lastApp, lastPath string
	var lastBody map[string]any
	groupCalls := 0

	mux := http.NewServeMux()
	mux.HandleFunc("/token", tokenHandler(&calls))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastAuth = r.Header.Get("Authorization")
		lastApp = r.Header.Get("X-Union-Appid")
		lastPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		lastBody = nil
		_ = json.Unmarshal(raw, &lastBody)
		mu.Unlock()
		switch r.URL.Path {
		case "/gateway/bot":
			if r.Header.Get("Content-Type") != "" {
				t.Errorf("GET must not set content-type: %q", r.Header.Get("Content-Type"))
			}
			_, _ = w.Write([]byte(`{"url":"wss://gw.example/ws"}`))
		case "/v2/groups/g1/messages":
			groupCalls++
			if r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("POST content-type = %q", r.Header.Get("Content-Type"))
			}
			_, _ = w.Write([]byte(`{"id":"msg-1"}`))
		case "/v2/users/u-bad/messages":
			_, _ = w.Write([]byte(`{"code":11244,"message":"bad payload"}`))
		case "/v2/users/u2/messages":
			_, _ = w.Write([]byte(`{"msg_id":"msg-2"}`))
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ts := NewTokenSource("app1", "secret", srv.URL+"/token", srv.Client())
	c := NewClient("app1", srv.URL, ts, srv.Client())
	ctx := context.Background()

	ws, err := c.GatewayURL(ctx)
	if err != nil || ws != "wss://gw.example/ws" {
		t.Fatalf("GatewayURL = %q err=%v", ws, err)
	}
	mu.Lock()
	if lastAuth != "QQBot tok-1" || lastApp != "app1" || lastPath != "/gateway/bot" {
		t.Errorf("headers: auth=%q app=%q path=%q", lastAuth, lastApp, lastPath)
	}
	mu.Unlock()

	id, err := c.SendMessage(ctx, channel.ScopeGroup, "g1", SendPayload{
		MsgType:  2,
		Content:  "",
		MsgID:    "m1",
		MsgSeq:   2,
		Markdown: &Markdown{Content: "**hi**"},
	})
	if err != nil || id != "msg-1" {
		t.Fatalf("SendMessage = %q err=%v", id, err)
	}
	mu.Lock()
	if lastPath != "/v2/groups/g1/messages" {
		t.Errorf("path = %q", lastPath)
	}
	if lastBody["msg_type"] != float64(2) || lastBody["content"] != "" || lastBody["msg_id"] != "m1" || lastBody["msg_seq"] != float64(2) {
		t.Errorf("body = %v", lastBody)
	}
	md, _ := lastBody["markdown"].(map[string]any)
	if md["content"] != "**hi**" {
		t.Errorf("markdown = %v", lastBody["markdown"])
	}
	mu.Unlock()

	// msg_id and event_id are mutually exclusive; no request should be made.
	if _, err := c.SendMessage(ctx, channel.ScopeC2C, "u1", SendPayload{MsgType: 0, Content: "x", MsgID: "m", EventID: "e"}); err == nil {
		t.Fatal("expected mutual exclusion error")
	}

	// HTTP 200 with non-zero business code is an error.
	_, err = c.SendMessage(ctx, channel.ScopeC2C, "u-bad", SendPayload{MsgType: 0, Content: "x"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 11244 || apiErr.Status != 200 {
		t.Fatalf("business code error = %#v", err)
	}

	// Response may carry msg_id instead of id.
	if id, err := c.SendMessage(ctx, channel.ScopeC2C, "u2", SendPayload{MsgType: 0, Content: "x"}); err != nil || id != "msg-2" {
		t.Fatalf("msg_id fallback = %q err=%v", id, err)
	}

	if got := calls.Load(); got != 1 {
		t.Errorf("token fetched %d times, want 1", got)
	}
	if groupCalls != 1 {
		t.Errorf("groupCalls = %d", groupCalls)
	}
}

func TestClientCredentialExpiredRetry(t *testing.T) {
	var tokenCalls, sends atomic.Int32
	var mu sync.Mutex
	var auths []string
	mux := http.NewServeMux()
	mux.HandleFunc("/token", tokenHandler(&tokenCalls))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		if sends.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"code":40011027,"message":"token expired"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"ok-1"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ts := NewTokenSource("app1", "secret", srv.URL+"/token", srv.Client())
	c := NewClient("app1", srv.URL, ts, srv.Client())
	id, err := c.SendMessage(context.Background(), channel.ScopeC2C, "u1", SendPayload{MsgType: 0, Content: "hi"})
	if err != nil || id != "ok-1" {
		t.Fatalf("SendMessage = %q err=%v", id, err)
	}
	if sends.Load() != 2 {
		t.Errorf("sends = %d, want 2", sends.Load())
	}
	if tokenCalls.Load() != 2 {
		t.Errorf("token calls = %d, want 2", tokenCalls.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(auths) != 2 || auths[0] != "QQBot tok-1" || auths[1] != "QQBot tok-2" {
		t.Errorf("auths = %v", auths)
	}
}

func TestClientServerErrorRetries(t *testing.T) {
	var tokenCalls, sends atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/token", tokenHandler(&tokenCalls))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		n := sends.Add(1)
		if strings.HasPrefix(r.URL.Path, "/v2/users/flaky/") && n > 2 {
			_, _ = w.Write([]byte(`{"id":"recovered"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":50000001,"message":"server busy"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ts := NewTokenSource("app1", "secret", srv.URL+"/token", srv.Client())
	c := NewClient("app1", srv.URL, ts, srv.Client())
	var mu sync.Mutex
	var sleeps []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		sleeps = append(sleeps, d)
		mu.Unlock()
		return nil
	}
	c.randFloat = func() float64 { return 0 }

	_, err := c.SendMessage(context.Background(), channel.ScopeC2C, "down", SendPayload{MsgType: 0, Content: "hi"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 50000001 {
		t.Fatalf("err = %#v", err)
	}
	if sends.Load() != 4 {
		t.Errorf("attempts = %d, want 4 (1 + 3 retries)", sends.Load())
	}
	mu.Lock()
	if len(sleeps) != 3 || sleeps[0] != time.Second || sleeps[1] != 2*time.Second || sleeps[2] != 4*time.Second {
		t.Errorf("sleeps = %v", sleeps)
	}
	mu.Unlock()

	// Two failures then success.
	sends.Store(0)
	mu.Lock()
	sleeps = nil
	mu.Unlock()
	sends.Store(0)
	id, err := c.SendMessage(context.Background(), channel.ScopeC2C, "flaky", SendPayload{MsgType: 0, Content: "hi"})
	if err != nil || id != "recovered" {
		t.Fatalf("flaky send = %q err=%v", id, err)
	}
	mu.Lock()
	if len(sleeps) != 2 {
		t.Errorf("flaky sleeps = %v", sleeps)
	}
	mu.Unlock()
}

func TestClient401RefreshesAndRetriesOnce(t *testing.T) {
	t.Run("GET refreshes and retries", func(t *testing.T) {
		var tokenCalls, gwCalls atomic.Int32
		var mu sync.Mutex
		var auths []string
		mux := http.NewServeMux()
		mux.HandleFunc("/token", tokenHandler(&tokenCalls))
		mux.HandleFunc("/gateway/bot", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			mu.Unlock()
			if gwCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"unauthorized"}`))
				return
			}
			_, _ = w.Write([]byte(`{"url":"wss://gw"}`))
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		ts := NewTokenSource("app1", "secret", srv.URL+"/token", srv.Client())
		c := NewClient("app1", srv.URL, ts, srv.Client())
		if ws, err := c.GatewayURL(context.Background()); err != nil || ws != "wss://gw" {
			t.Fatalf("GatewayURL = %q err=%v", ws, err)
		}
		if gwCalls.Load() != 2 || tokenCalls.Load() != 2 {
			t.Errorf("gwCalls=%d tokenCalls=%d", gwCalls.Load(), tokenCalls.Load())
		}
		mu.Lock()
		if len(auths) != 2 || auths[1] != "QQBot tok-2" {
			t.Errorf("auths = %v", auths)
		}
		mu.Unlock()
	})

	t.Run("POST refreshes and retries once", func(t *testing.T) {
		var tokenCalls, sends atomic.Int32
		var mu sync.Mutex
		var auths []string
		mux := http.NewServeMux()
		mux.HandleFunc("/token", tokenHandler(&tokenCalls))
		mux.HandleFunc("/v2/users/u1/messages", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			mu.Unlock()
			if sends.Add(1) == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"unauthorized"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"msg-ok"}`))
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		ts := NewTokenSource("app1", "secret", srv.URL+"/token", srv.Client())
		c := NewClient("app1", srv.URL, ts, srv.Client())
		id, err := c.SendMessage(context.Background(), channel.ScopeC2C, "u1", SendPayload{MsgType: 0, Content: "hi"})
		if err != nil || id != "msg-ok" {
			t.Fatalf("SendMessage = %q err=%v", id, err)
		}
		if sends.Load() != 2 || tokenCalls.Load() != 2 {
			t.Errorf("sends=%d tokenCalls=%d, want 2/2", sends.Load(), tokenCalls.Load())
		}
		mu.Lock()
		if len(auths) != 2 || auths[1] != "QQBot tok-2" {
			t.Errorf("auths = %v", auths)
		}
		mu.Unlock()
	})

	t.Run("persistent 401 retries only once", func(t *testing.T) {
		var tokenCalls, sends atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("/token", tokenHandler(&tokenCalls))
		mux.HandleFunc("/v2/users/u1/messages", func(w http.ResponseWriter, r *http.Request) {
			sends.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"unauthorized"}`))
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		ts := NewTokenSource("app1", "secret", srv.URL+"/token", srv.Client())
		c := NewClient("app1", srv.URL, ts, srv.Client())
		_, err := c.SendMessage(context.Background(), channel.ScopeC2C, "u1", SendPayload{MsgType: 0, Content: "hi"})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("err = %#v", err)
		}
		if sends.Load() != 2 {
			t.Errorf("POST attempts = %d, want 2", sends.Load())
		}
		if tokenCalls.Load() != 2 {
			t.Errorf("tokenCalls = %d, want 2", tokenCalls.Load())
		}
	})
}

func TestClientErrorClassification(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/token", tokenHandler(new(atomic.Int32)))
	mux.HandleFunc("/v2/users/u-rate/messages", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"message":"too many requests"}`))
	})
	mux.HandleFunc("/v2/users/u-rst/messages", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":40034128,"message":"被动回复超时"}`))
	})
	mux.HandleFunc("/v2/users/u-heur/messages", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"msg_id 已过期"}`))
	})
	mux.HandleFunc("/v2/users/u-other/messages", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":40034,"message":"invalid request"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ts := NewTokenSource("app1", "secret", srv.URL+"/token", srv.Client())
	c := NewClient("app1", srv.URL, ts, srv.Client())
	ctx := context.Background()

	_, err := c.SendMessage(ctx, channel.ScopeC2C, "u-rate", SendPayload{MsgType: 0, Content: "x"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || !errors.Is(err, channel.ErrRateLimited) || apiErr.RetryAfter != 7*time.Second {
		t.Fatalf("429 err = %#v", err)
	}

	_, err = c.SendMessage(ctx, channel.ScopeC2C, "u-rst", SendPayload{MsgType: 0, Content: "x"})
	if !errors.Is(err, channel.ErrPassiveReplyRejected) {
		t.Fatalf("passive code err = %#v", err)
	}
	if !errors.As(err, &apiErr) || !apiErr.IsPassiveRejected() {
		t.Fatalf("passive APIError = %#v", err)
	}

	_, err = c.SendMessage(ctx, channel.ScopeC2C, "u-heur", SendPayload{MsgType: 0, Content: "x"})
	if !errors.Is(err, channel.ErrPassiveReplyRejected) {
		t.Fatalf("passive heuristic err = %#v", err)
	}

	_, err = c.SendMessage(ctx, channel.ScopeC2C, "u-other", SendPayload{MsgType: 0, Content: "x"})
	if errors.Is(err, channel.ErrPassiveReplyRejected) || errors.Is(err, channel.ErrRateLimited) {
		t.Fatalf("ordinary error misclassified: %#v", err)
	}
	if !errors.As(err, &apiErr) || apiErr.Code != 40034 || apiErr.Status != 400 {
		t.Fatalf("ordinary APIError = %#v", err)
	}
}

func TestUploadMediaAndPutInteraction(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var methods, paths []string
	var headers http.Header
	mux := http.NewServeMux()
	mux.HandleFunc("/token", tokenHandler(new(atomic.Int32)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		methods = append(methods, r.Method)
		paths = append(paths, r.URL.Path)
		headers = r.Header.Clone()
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/files"):
			_, _ = w.Write([]byte(`{"file_uuid":"fu","file_info":"FI","ttl":3600}`))
		case strings.HasPrefix(r.URL.Path, "/interactions/"):
			_, _ = w.Write([]byte(`{"code":0}`))
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ts := NewTokenSource("app1", "secret", srv.URL+"/token", srv.Client())
	c := NewClient("app1", srv.URL, ts, srv.Client())
	ctx := context.Background()

	resp, err := c.UploadMedia(ctx, channel.ScopeGroup, "g1", UploadRequest{FileType: FileTypeImage, URL: "https://img/a.png"})
	if err != nil || resp.FileInfo != "FI" || resp.FileUUID != "fu" || resp.TTL != 3600 {
		t.Fatalf("UploadMedia url = %+v err=%v", resp, err)
	}
	mu.Lock()
	if paths[0] != "/v2/groups/g1/files" || methods[0] != http.MethodPost {
		t.Errorf("upload req = %s %s", methods[0], paths[0])
	}
	b := bodies[0]
	if b["file_type"] != float64(1) || b["srv_send_msg"] != false || b["url"] != "https://img/a.png" {
		t.Errorf("upload url body = %v", b)
	}
	if _, has := b["file_data"]; has {
		t.Errorf("url upload must not include file_data: %v", b)
	}
	mu.Unlock()

	if _, err := c.UploadMedia(ctx, channel.ScopeC2C, "u1", UploadRequest{FileType: FileTypeFile, FileData: "aGVsbG8=", FileName: "a.txt"}); err != nil {
		t.Fatalf("UploadMedia base64: %v", err)
	}
	mu.Lock()
	b = bodies[1]
	if paths[1] != "/v2/users/u1/files" || b["file_type"] != float64(4) || b["file_data"] != "aGVsbG8=" || b["file_name"] != "a.txt" {
		t.Errorf("upload base64 = %s %v", paths[1], b)
	}
	mu.Unlock()

	if err := c.PutInteraction(ctx, "int-1", 0); err != nil {
		t.Fatalf("PutInteraction: %v", err)
	}
	mu.Lock()
	if methods[2] != http.MethodPut || paths[2] != "/interactions/int-1" {
		t.Errorf("interaction req = %s %s", methods[2], paths[2])
	}
	if headers.Get("X-Callback-AppID") != "app1" {
		t.Errorf("X-Callback-AppID = %q", headers.Get("X-Callback-AppID"))
	}
	if bodies[2]["code"] != float64(0) {
		t.Errorf("interaction body = %v", bodies[2])
	}
	mu.Unlock()
}

type recordedRequest struct {
	method string
	path   string
	body   map[string]any
}

func TestAdapterSendPayloads(t *testing.T) {
	var mu sync.Mutex
	var reqs []recordedRequest
	mux := http.NewServeMux()
	mux.HandleFunc("/token", tokenHandler(new(atomic.Int32)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		reqs = append(reqs, recordedRequest{method: r.Method, path: r.URL.Path, body: body})
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/files"):
			_, _ = w.Write([]byte(`{"file_uuid":"fu","file_info":"FI","ttl":3600}`))
		default:
			_, _ = w.Write([]byte(`{"id":"out-1"}`))
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ad := NewAdapter(Options{
		ChannelID:  "qq-main",
		AppID:      "app1",
		AppSecret:  "secret",
		BaseURL:    srv.URL,
		TokenURL:   srv.URL + "/token",
		HTTPClient: srv.Client(),
		Logger:     discardLogger(),
	})
	ctx := context.Background()

	if ad.ID() != "qq-main" {
		t.Errorf("ID = %q", ad.ID())
	}
	caps := ad.Capabilities()
	if !caps.Markdown || !caps.Buttons || caps.Streaming || !caps.Card || caps.MaxTextLen != 4500 || len(caps.Media) != 4 {
		t.Errorf("caps = %+v", caps)
	}
	if h := ad.Health(); h.State != "disconnected" {
		t.Errorf("initial health = %+v", h)
	}

	// 1. Markdown passive reply with explicit seq.
	rec, err := ad.Send(ctx, channel.Outbound{
		Scope: channel.ScopeGroup, PeerID: "g1", Kind: channel.OutKindMarkdown,
		Text: "**hi**", ReplyTo: &channel.ReplyRef{MsgID: "m1", Seq: 2},
	})
	if err != nil || rec.PlatformMsgID != "out-1" {
		t.Fatalf("send markdown: %+v err=%v", rec, err)
	}
	// 2. Text with interaction event anchor (seq must be omitted) and quote.
	if _, err := ad.Send(ctx, channel.Outbound{
		Scope: channel.ScopeC2C, PeerID: "u1", Kind: channel.OutKindText,
		Text: "hello", ReplyTo: &channel.ReplyRef{EventID: "e1"}, QuoteID: "REFIDX_t1",
	}); err != nil {
		t.Fatalf("send text: %v", err)
	}
	// 3. Media by URL.
	if _, err := ad.Send(ctx, channel.Outbound{
		Scope: channel.ScopeC2C, PeerID: "u1", Kind: channel.OutKindMedia,
		Media: &channel.OutMedia{Kind: "image", URL: "https://img/a.png"},
	}); err != nil {
		t.Fatalf("send media url: %v", err)
	}
	// 4. Media by local file.
	dir := t.TempDir()
	path := filepath.Join(dir, "pic.png")
	if err := os.WriteFile(path, []byte("PNGDATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ad.Send(ctx, channel.Outbound{
		Scope: channel.ScopeGroup, PeerID: "g1", Kind: channel.OutKindMedia,
		Media: &channel.OutMedia{Kind: "image", Path: path},
		Text:  "看图",
	}); err != nil {
		t.Fatalf("send media file: %v", err)
	}
	// 5. Tuwen card with quote and fixed card fields.
	if _, err := ad.Send(ctx, channel.Outbound{
		Scope: channel.ScopeC2C, PeerID: "u1", Kind: channel.OutKindCard,
		Card: &channel.Card{
			Title: " 标题 ", Desc: " 描述 ",
			URL: "https://example.com/a", CoverURL: " https://example.com/p.png ",
		},
		ReplyTo: &channel.ReplyRef{MsgID: "m5", Seq: 3},
		QuoteID: "REFIDX_c1",
	}); err != nil {
		t.Fatalf("send card: %v", err)
	}
	// 6. Invalid cards are rejected before any request.
	if _, err := ad.Send(ctx, channel.Outbound{Scope: channel.ScopeC2C, PeerID: "u1", Kind: channel.OutKindCard, Card: &channel.Card{Title: "T"}}); err == nil || !strings.Contains(err.Error(), "description") {
		t.Fatalf("invalid card err = %v", err)
	}
	if _, err := ad.Send(ctx, channel.Outbound{Scope: channel.ScopeC2C, PeerID: "u1", Kind: channel.OutKindCard}); err == nil {
		t.Fatal("nil card should fail")
	}
	// 7. Oversized local file is rejected before upload.
	big := filepath.Join(dir, "big.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(DirectUploadLimit + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := ad.Send(ctx, channel.Outbound{
		Scope: channel.ScopeC2C, PeerID: "u1", Kind: channel.OutKindMedia,
		Media: &channel.OutMedia{Kind: "file", Path: big},
	}); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("big file err = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	// Expected: markdown send, text send, upload+send, upload+send, card = 7 requests.
	if len(reqs) != 7 {
		t.Fatalf("requests = %d: %+v", len(reqs), reqs)
	}
	if reqs[0].path != "/v2/groups/g1/messages" {
		t.Errorf("req0 path = %s", reqs[0].path)
	}
	b := reqs[0].body
	if b["msg_type"] != float64(2) || b["content"] != "" || b["msg_id"] != "m1" || b["msg_seq"] != float64(2) {
		t.Errorf("markdown body = %v", b)
	}
	if md, _ := b["markdown"].(map[string]any); md["content"] != "**hi**" {
		t.Errorf("markdown payload = %v", b["markdown"])
	}
	b = reqs[1].body
	if reqs[1].path != "/v2/users/u1/messages" || b["msg_type"] != float64(0) || b["content"] != "hello" || b["event_id"] != "e1" {
		t.Errorf("text body = %v", b)
	}
	if _, has := b["msg_id"]; has {
		t.Errorf("event reply must not carry msg_id: %v", b)
	}
	if _, has := b["msg_seq"]; has {
		t.Errorf("event reply must not carry msg_seq: %v", b)
	}
	if ref, _ := b["message_reference"].(map[string]any); ref["message_id"] != "REFIDX_t1" {
		t.Errorf("text message_reference = %v", b["message_reference"])
	}

	if reqs[2].path != "/v2/users/u1/files" || reqs[2].body["file_type"] != float64(1) || reqs[2].body["url"] != "https://img/a.png" || reqs[2].body["srv_send_msg"] != false {
		t.Errorf("media upload body = %s %v", reqs[2].path, reqs[2].body)
	}
	b = reqs[3].body
	if reqs[3].path != "/v2/users/u1/messages" || b["msg_type"] != float64(7) || b["content"] != "" {
		t.Errorf("media message = %v", b)
	}
	if media, _ := b["media"].(map[string]any); media["file_info"] != "FI" {
		t.Errorf("media payload = %v", b["media"])
	}

	if reqs[4].path != "/v2/groups/g1/files" || reqs[4].body["file_data"] != base64.StdEncoding.EncodeToString([]byte("PNGDATA")) || reqs[4].body["file_name"] != "pic.png" {
		t.Errorf("file upload body = %s %v", reqs[4].path, reqs[4].body)
	}
	if b = reqs[5].body; b["msg_type"] != float64(7) || b["content"] != "看图" {
		t.Errorf("file message = %v", b)
	}

	b = reqs[6].body
	if reqs[6].path != "/v2/users/u1/messages" || b["msg_type"] != float64(8) || b["content"] != "" || b["msg_id"] != "m5" || b["msg_seq"] != float64(3) {
		t.Errorf("card message = %s %v", reqs[6].path, b)
	}
	card, _ := b["card"].(map[string]any)
	cc, _ := card["content"].(map[string]any)
	if card["type"] != "tuwen" || cc["title"] != "标题" || cc["description"] != "描述" ||
		cc["url"] != "https://example.com/a" || cc["pic_url"] != "https://example.com/p.png" {
		t.Errorf("card payload = %v", b["card"])
	}
	if ref, _ := b["message_reference"].(map[string]any); ref["message_id"] != "REFIDX_c1" {
		t.Errorf("card message_reference = %v", b["message_reference"])
	}
}

func TestAdapterSendKeyboardPayload(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/token", tokenHandler(new(atomic.Int32)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"id":"out-kb"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ad := NewAdapter(Options{
		ChannelID: "qq-main", AppID: "app1", AppSecret: "secret",
		BaseURL: srv.URL, TokenURL: srv.URL + "/token",
		HTTPClient: srv.Client(), Logger: discardLogger(),
	})
	kb := &channel.Keyboard{Content: channel.KeyboardContent{Rows: []channel.KeyboardRow{{
		Buttons: []channel.KeyboardButton{{
			ID:         "q-q1-opt-0",
			RenderData: channel.KeyboardRender{Label: "红", VisitedLabel: "已选", Style: 1},
			Action: channel.KeyboardAction{
				Type: 1, Permission: channel.KeyboardPermission{Type: 2}, ClickLimit: 1,
				Data: `{"t":"question","q":"q1","i":0}`,
			},
			GroupID: "q-q1",
		}},
	}}}}
	if _, err := ad.Send(context.Background(), channel.Outbound{
		Scope: channel.ScopeC2C, PeerID: "u1", Kind: channel.OutKindMarkdown,
		Text: "**选一个**", Keyboard: kb,
	}); err != nil {
		t.Fatalf("send keyboard: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("requests = %d", len(bodies))
	}
	b := bodies[0]
	if b["msg_type"] != float64(2) || b["content"] != "" {
		t.Fatalf("body = %v", b)
	}
	if md, _ := b["markdown"].(map[string]any); md["content"] != "**选一个**" {
		t.Fatalf("markdown = %v", b["markdown"])
	}
	keyboard, _ := b["keyboard"].(map[string]any)
	content, _ := keyboard["content"].(map[string]any)
	rows, _ := content["rows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("keyboard content = %v", keyboard)
	}
	row, _ := rows[0].(map[string]any)
	buttons, _ := row["buttons"].([]any)
	if len(buttons) != 1 {
		t.Fatalf("row = %v", row)
	}
	btn, _ := buttons[0].(map[string]any)
	if btn["id"] != "q-q1-opt-0" || btn["group_id"] != "q-q1" {
		t.Fatalf("button = %v", btn)
	}
	action, _ := btn["action"].(map[string]any)
	if action["type"] != float64(1) || action["click_limit"] != float64(1) || action["data"] != `{"t":"question","q":"q1","i":0}` {
		t.Fatalf("action = %v", action)
	}
}

func TestNormalizeDispatch(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	s := int64(7)
	frame := func(tp, d string) dispatchFrame {
		return dispatchFrame{Op: 0, S: &s, T: tp, D: json.RawMessage(d)}
	}

	t.Run("C2C message", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("C2C_MESSAGE_CREATE",
			`{"id":"m1","content":"  hi  ","author":{"user_openid":"u1","username":"Alice"}}`), now)
		if !ok {
			t.Fatal("not ok")
		}
		if ev.ID != "qq-main:m1" || ev.Kind != channel.KindMessage || ev.Scope != channel.ScopeC2C ||
			ev.PeerID != "u1" || ev.SenderID != "u1" || ev.SenderName != "Alice" || ev.Text != "hi" ||
			!ev.AtBot || ev.ReplyRef == nil || ev.ReplyRef.MsgID != "m1" || !ev.ReceivedAt.Equal(now) || ev.ChannelID != "qq-main" {
			t.Errorf("event = %+v", ev)
		}
	})

	t.Run("group at message", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("GROUP_AT_MESSAGE_CREATE",
			`{"id":"m2","group_openid":"g1","content":"你好","author":{"member_openid":"mem1"}}`), now)
		if !ok {
			t.Fatal("not ok")
		}
		if ev.Scope != channel.ScopeGroup || ev.PeerID != "g1" || ev.SenderID != "mem1" || !ev.AtBot || ev.ReplyRef.MsgID != "m2" {
			t.Errorf("event = %+v", ev)
		}
	})

	t.Run("group full message without mention", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("GROUP_MESSAGE_CREATE",
			`{"id":"m3","group_openid":"g1","content":"随便聊聊","author":{"member_openid":"mem1"},"mentions":[{"id":"bot","is_you":false}]}`), now)
		if !ok {
			t.Fatal("not ok")
		}
		if ev.AtBot {
			t.Errorf("AtBot should be false: %+v", ev)
		}
		if ev.RawType != "GROUP_MESSAGE_CREATE" || len(ev.Mentions) != 1 || ev.Mentions[0].ID != "bot" || ev.Mentions[0].IsYou {
			t.Errorf("raw type/mentions = %+v", ev)
		}
	})

	t.Run("group full message with mention", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("GROUP_MESSAGE_CREATE",
			`{"id":"m4","group_openid":"g1","content":"在吗","author":{"member_openid":"mem1"},"mentions":[{"id":"bot","is_you":true}]}`), now)
		if !ok || !ev.AtBot {
			t.Fatalf("ok=%v event=%+v", ok, ev)
		}
	})

	t.Run("c2c message scene quote index", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("C2C_MESSAGE_CREATE",
			`{"id":"m1","content":"hi","author":{"user_openid":"u1"},"message_scene":{"source":"default","ext":["msg_idx=REFIDX_abc123","ref_msg_idx=TMP_1","auth_token=x"]}}`), now)
		if !ok || ev.MsgIdx != "REFIDX_abc123" {
			t.Fatalf("ok=%v event=%+v", ok, ev)
		}
	})

	t.Run("group at message scene quote index", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("GROUP_AT_MESSAGE_CREATE",
			`{"id":"m2","group_openid":"g1","content":"你好","author":{"member_openid":"mem1"},"message_scene":{"source":"default","ext":["ref_msg_idx=TMP_9","msg_idx=REFIDX_g9"]}}`), now)
		if !ok || ev.MsgIdx != "REFIDX_g9" {
			t.Fatalf("ok=%v event=%+v", ok, ev)
		}
	})

	t.Run("group message without message scene", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("GROUP_MESSAGE_CREATE",
			`{"id":"m3","group_openid":"g1","content":"随便","author":{"member_openid":"mem1"}}`), now)
		if !ok || ev.MsgIdx != "" {
			t.Fatalf("ok=%v msg_idx=%q", ok, ev.MsgIdx)
		}
	})

	t.Run("attachments", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("C2C_MESSAGE_CREATE", `{
			"id":"m5","content":"",
			"author":{"user_openid":"u1"},
			"attachments":[
				{"content_type":"image/png","filename":"a.png","size":123,"url":"https://x/a.png"},
				{"content_type":"audio/silk","url":"https://x/v.amr","voice_wav_url":"https://x/v.wav","asr_refer_text":"语音转文字"},
				{"content_type":"video/mp4","url":"https://x/v.mp4"},
				{"content_type":"application/pdf","filename":"doc.pdf","url":"https://x/doc.pdf"}
			]
		}`), now)
		if !ok || len(ev.Attachments) != 4 {
			t.Fatalf("ok=%v attachments=%+v", ok, ev.Attachments)
		}
		a := ev.Attachments
		if a[0].Kind != "image" || a[0].URL != "https://x/a.png" || a[0].Filename != "a.png" || a[0].Size != 123 || a[0].MIME != "image/png" {
			t.Errorf("image = %+v", a[0])
		}
		if a[1].Kind != "voice" || a[1].URL != "https://x/v.amr" || a[1].ASRText != "语音转文字" {
			t.Errorf("voice = %+v", a[1])
		}
		if a[2].Kind != "video" {
			t.Errorf("video = %+v", a[2])
		}
		if a[3].Kind != "file" || a[3].Filename != "doc.pdf" {
			t.Errorf("file = %+v", a[3])
		}
	})

	t.Run("interaction group", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("INTERACTION_CREATE",
			`{"id":"int1","type":11,"group_openid":"g1","group_member_openid":"mem1","data":{"button_data":"approve"}}`), now)
		if !ok {
			t.Fatal("not ok")
		}
		if ev.Kind != channel.KindInteraction || ev.Scope != channel.ScopeGroup || ev.PeerID != "g1" ||
			ev.SenderID != "mem1" || ev.ReplyRef == nil || ev.ReplyRef.EventID != "int1" || ev.ReplyRef.MsgID != "" {
			t.Errorf("event = %+v ref=%+v", ev, ev.ReplyRef)
		}
		if ev.Interaction == nil || ev.Interaction.ButtonData != "approve" || ev.Interaction.ID != "int1" {
			t.Errorf("interaction = %+v", ev.Interaction)
		}
	})

	t.Run("interaction resolved button payload", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("INTERACTION_CREATE",
			`{"id":"int3","type":11,"group_openid":"g1","user_openid":"u1","data":{"button_data":"stale","resolved":{"button_data":"{\"t\":\"approval\",\"d\":\"allow\",\"n\":\"abcd1234\"}","button_id":"approval-allow"}}}`), now)
		if !ok {
			t.Fatal("not ok")
		}
		if ev.SenderID != "u1" {
			t.Errorf("sender fallback = %q, want u1", ev.SenderID)
		}
		if ev.Interaction == nil || ev.Interaction.ButtonID != "approval-allow" || ev.Interaction.ButtonData != `{"t":"approval","d":"allow","n":"abcd1234"}` {
			t.Errorf("interaction = %+v", ev.Interaction)
		}
	})

	t.Run("interaction c2c", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("INTERACTION_CREATE",
			`{"id":"int2","type":12,"user_openid":"u1"}`), now)
		if !ok || ev.Scope != channel.ScopeC2C || ev.PeerID != "u1" || ev.SenderID != "u1" || ev.ReplyRef.EventID != "int2" {
			t.Fatalf("ok=%v event=%+v", ok, ev)
		}
	})

	t.Run("notice", func(t *testing.T) {
		ev, ok := normalizeDispatch("qq-main", frame("GROUP_ADD_ROBOT",
			`{"id":"n1","group_openid":"g1","op_member_openid":"mem1"}`), now)
		if !ok {
			t.Fatal("not ok")
		}
		if ev.Kind != channel.KindNotice || ev.Scope != channel.ScopeGroup || ev.PeerID != "g1" ||
			ev.SenderID != "mem1" || ev.Text != "GROUP_ADD_ROBOT" || ev.ReplyRef == nil || ev.ReplyRef.EventID != "n1" {
			t.Errorf("event = %+v", ev)
		}
	})

	t.Run("unknown and malformed", func(t *testing.T) {
		if _, ok := normalizeDispatch("qq-main", frame("SOMETHING_ELSE", `{}`), now); ok {
			t.Error("unknown event should not normalize")
		}
		if _, ok := normalizeDispatch("qq-main", frame("C2C_MESSAGE_CREATE", `{"id":"m","content":"x"}`), now); ok {
			t.Error("message without author should not normalize")
		}
		if _, ok := normalizeDispatch("qq-main", frame("C2C_MESSAGE_CREATE", `not-json`), now); ok {
			t.Error("malformed json should not normalize")
		}
		if _, ok := normalizeDispatch("qq-main", frame("GROUP_AT_MESSAGE_CREATE", `{"id":"m","author":{"member_openid":"mem1"}}`), now); ok {
			t.Error("group message without group_openid should not normalize")
		}
	})
}

func TestAdapterProbe(t *testing.T) {
	var tokenCalls atomic.Int32
	tokenSrv := httptest.NewServer(tokenHandler(&tokenCalls))
	defer tokenSrv.Close()

	var gotAuth, gotAppID string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/gateway/bot" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotAppID = r.Header.Get("X-Union-Appid")
		fmt.Fprint(w, `{"url":"wss://api.sgroup.qq.com/websocket"}`)
	}))
	defer apiSrv.Close()

	a := NewAdapter(Options{
		ChannelID:  "qq-test",
		AppID:      "app1",
		AppSecret:  "secret",
		BaseURL:    apiSrv.URL,
		TokenURL:   tokenSrv.URL,
		HTTPClient: apiSrv.Client(),
		Logger:     discardLogger(),
	})
	if err := a.Probe(context.Background()); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if gotAuth != "QQBot tok-1" || gotAppID != "app1" {
		t.Fatalf("gateway headers = %q / %q", gotAuth, gotAppID)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("token calls = %d", tokenCalls.Load())
	}

	// Bad credentials fail at the token endpoint.
	badToken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"bad"}`, http.StatusBadRequest)
	}))
	defer badToken.Close()
	bad := NewAdapter(Options{
		ChannelID:  "qq-test",
		AppID:      "app1",
		AppSecret:  "wrong",
		BaseURL:    apiSrv.URL,
		TokenURL:   badToken.URL,
		HTTPClient: badToken.Client(),
		Logger:     discardLogger(),
	})
	if err := bad.Probe(context.Background()); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("bad credential Probe err = %v", err)
	}

	// A rejected OpenAPI call fails the probe too.
	badAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"code":11241,"message":"invalid appid"}`)
	}))
	defer badAPI.Close()
	badEndpoint := NewAdapter(Options{
		ChannelID:  "qq-test",
		AppID:      "app1",
		AppSecret:  "secret",
		BaseURL:    badAPI.URL,
		TokenURL:   tokenSrv.URL,
		HTTPClient: badAPI.Client(),
		Logger:     discardLogger(),
	})
	if err := badEndpoint.Probe(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid appid") {
		t.Fatalf("bad endpoint Probe err = %v", err)
	}
}
