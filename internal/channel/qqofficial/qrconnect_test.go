package qqofficial

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func encryptBindSecret(t *testing.T, keyB64, secret string) string {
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

func TestQRConnectCreateAndPoll(t *testing.T) {
	var (
		mu       sync.Mutex
		key      string
		pollStep int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q", ct)
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/lite/create_bind_task":
			var body struct {
				Key string `json:"key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode create body: %v", err)
			}
			raw, err := base64.StdEncoding.DecodeString(body.Key)
			if err != nil || len(raw) != 32 {
				t.Errorf("key = %q (decoded %d bytes, err %v)", body.Key, len(raw), err)
			}
			key = body.Key
			_, _ = w.Write([]byte(`{"retcode":0,"msg":"success","data":{"task_id":"task-1"}}`))
		case "/lite/poll_bind_result":
			var body struct {
				TaskID string `json:"task_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode poll body: %v", err)
			}
			if body.TaskID != "task-1" {
				t.Errorf("task_id = %q", body.TaskID)
			}
			pollStep++
			switch pollStep {
			case 1:
				_, _ = w.Write([]byte(`{"retcode":0,"msg":"success","data":{"status":0,"bot_appid":"0","bot_encrypt_secret":"","user_openid":""}}`))
			case 2:
				_, _ = w.Write([]byte(`{"retcode":0,"msg":"success","data":{"status":1,"bot_appid":"0","bot_encrypt_secret":"","user_openid":""}}`))
			case 3:
				_, _ = w.Write([]byte(`{"retcode":0,"msg":"success","data":{"status":3}}`))
			case 4:
				secret := encryptBindSecret(t, key, "s3cret-xyz")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"retcode": 0,
					"msg":     "success",
					"data": map[string]any{
						"status":             2,
						"bot_appid":          123456,
						"bot_encrypt_secret": secret,
						"user_openid":        "user-1",
					},
				})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := &QRConnect{BaseURL: srv.URL + "/"}
	task, err := c.CreateTask(context.Background())
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.TaskID != "task-1" || task.Key == "" {
		t.Fatalf("task = %+v", task)
	}
	wantURL := "https://q.qq.com/qqbot/openclaw/connect.html?task_id=task-1&source=peanuts&_wv=2"
	if task.URL != wantURL {
		t.Errorf("URL = %q, want %q", task.URL, wantURL)
	}

	wantStatuses := []BindStatus{BindNone, BindPending, BindExpired}
	for i, want := range wantStatuses {
		res, err := c.Poll(context.Background(), task)
		if err != nil {
			t.Fatalf("Poll #%d: %v", i+1, err)
		}
		if res.Status != want {
			t.Fatalf("Poll #%d status = %v, want %v", i+1, res.Status, want)
		}
	}
	res, err := c.Poll(context.Background(), task)
	if err != nil {
		t.Fatalf("Poll completed: %v", err)
	}
	if res.Status != BindCompleted {
		t.Fatalf("status = %v, want completed", res.Status)
	}
	if res.AppID != "123456" {
		t.Errorf("AppID = %q, want 123456 (numeric flexible decode)", res.AppID)
	}
	if res.AppSecret != "s3cret-xyz" {
		t.Errorf("AppSecret = %q", res.AppSecret)
	}
	if res.UserOpenID != "user-1" {
		t.Errorf("UserOpenID = %q", res.UserOpenID)
	}
}

func TestQRConnectNumericTaskID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"retcode":0,"data":{"task_id":98765}}`))
	}))
	defer srv.Close()
	c := &QRConnect{BaseURL: srv.URL}
	task, err := c.CreateTask(context.Background())
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.TaskID != "98765" {
		t.Errorf("TaskID = %q", task.TaskID)
	}
}

func TestQRConnectErrors(t *testing.T) {
	t.Run("retcode create", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"retcode":40001,"msg":""}`))
		}))
		defer srv.Close()
		c := &QRConnect{BaseURL: srv.URL}
		_, err := c.CreateTask(context.Background())
		if err == nil || !strings.Contains(err.Error(), "create_bind_task failed") || !strings.Contains(err.Error(), "40001") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("empty task id", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"retcode":0,"data":{}}`))
		}))
		defer srv.Close()
		c := &QRConnect{BaseURL: srv.URL}
		if _, err := c.CreateTask(context.Background()); err == nil || !strings.Contains(err.Error(), "task_id") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("http error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("upstream down"))
		}))
		defer srv.Close()
		c := &QRConnect{BaseURL: srv.URL}
		if _, err := c.CreateTask(context.Background()); err == nil || !strings.Contains(err.Error(), "http 502") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("retcode poll", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"retcode":7,"msg":"boom"}`))
		}))
		defer srv.Close()
		c := &QRConnect{BaseURL: srv.URL}
		_, err := c.Poll(context.Background(), BindTask{TaskID: "t", Key: base64.StdEncoding.EncodeToString(make([]byte, 32))})
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("unknown status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"retcode":0,"data":{"status":9}}`))
		}))
		defer srv.Close()
		c := &QRConnect{BaseURL: srv.URL}
		_, err := c.Poll(context.Background(), BindTask{TaskID: "t"})
		if err == nil || !strings.Contains(err.Error(), "unknown task status") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("completed without secret", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"retcode":0,"data":{"status":2,"bot_appid":"100","bot_encrypt_secret":""}}`))
		}))
		defer srv.Close()
		c := &QRConnect{BaseURL: srv.URL}
		_, err := c.Poll(context.Background(), BindTask{TaskID: "t"})
		if err == nil || !strings.Contains(err.Error(), "encrypted secret") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestDecryptBindSecret(t *testing.T) {
	keyB64 := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	enc := encryptBindSecret(t, keyB64, "hello-secret")
	got, err := decryptBindSecret(enc, keyB64)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if got != "hello-secret" {
		t.Errorf("got %q", got)
	}

	if _, err := decryptBindSecret(enc, base64.StdEncoding.EncodeToString([]byte("another-key-another-key-another-"))); err == nil {
		t.Error("wrong key should fail authentication")
	}
	if _, err := decryptBindSecret(enc, base64.StdEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Error("short key should fail")
	}
	if _, err := decryptBindSecret("not-base64!!!", keyB64); err == nil {
		t.Error("bad base64 should fail")
	}
	if _, err := decryptBindSecret(base64.StdEncoding.EncodeToString([]byte("tiny")), keyB64); err == nil {
		t.Error("short ciphertext should fail")
	}
}

func TestQRConnectDefaults(t *testing.T) {
	var c QRConnect
	if got := c.PollIntervalOrDefault(); got != 2*time.Second {
		t.Errorf("default poll interval = %v", got)
	}
	c2 := &QRConnect{PollInterval: 50 * time.Millisecond}
	if got := c2.PollIntervalOrDefault(); got != 50*time.Millisecond {
		t.Errorf("custom poll interval = %v", got)
	}
	if u := c.connectURL("a b"); !strings.Contains(u, "task_id=a+b") || !strings.Contains(u, "source=peanuts") || !strings.Contains(u, "_wv=2") {
		t.Errorf("connect URL = %q", u)
	}
	c3 := &QRConnect{Source: "my-platform"}
	if u := c3.connectURL("t"); !strings.Contains(u, "source=my-platform") {
		t.Errorf("connect URL with source = %q", u)
	}
}
