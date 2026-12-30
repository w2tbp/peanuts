package qqofficial

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultBindBaseURL = "https://q.qq.com"
	defaultBindSource  = "peanuts"
	defaultBindTimeout = 10 * time.Second
)

// BindStatus is the state of a QR bind task reported by poll_bind_result.
type BindStatus int

const (
	BindNone BindStatus = iota
	BindPending
	BindCompleted
	BindExpired
)

// BindTask is a freshly created QR bind task. Key is the ephemeral AES-256
// key used by QQ to encrypt the bot secret once the user confirms the scan.
type BindTask struct {
	TaskID string
	Key    string
	URL    string
}

// BindResult is the outcome of polling a bind task. AppSecret is only set
// when Status is BindCompleted and has been decrypted with the task key.
type BindResult struct {
	Status     BindStatus
	AppID      string
	AppSecret  string
	UserOpenID string
}

// QRConnect implements the QQ open-platform QR binding flow used by the
// q.qq.com connect page: create_bind_task -> poll_bind_result -> AES-256-GCM
// encrypted bot secret. It is independent from the channel adapter.
type QRConnect struct {
	BaseURL      string        // overridable for tests; default https://q.qq.com
	Source       string        // source label shown on the connect page; default "peanuts"
	Client       *http.Client  // default 10s timeout
	PollInterval time.Duration // suggested poll interval; default 2s
	Rand         io.Reader     // default crypto/rand.Reader
}

type bindEnvelope[T any] struct {
	RetCode int    `json:"retcode"`
	Msg     string `json:"msg"`
	Data    T      `json:"data"`
}

type bindTaskData struct {
	TaskID flexString `json:"task_id"`
}

type bindPollData struct {
	Status           int        `json:"status"`
	BotAppID         flexString `json:"bot_appid"`
	BotEncryptSecret string     `json:"bot_encrypt_secret"`
	UserOpenID       flexString `json:"user_openid"`
}

// flexString accepts either a JSON string or number.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*f = flexString(n.String())
	return nil
}

// PollIntervalOrDefault returns the configured poll interval or 2s.
func (c *QRConnect) PollIntervalOrDefault() time.Duration {
	if c != nil && c.PollInterval > 0 {
		return c.PollInterval
	}
	return 2 * time.Second
}

// CreateTask generates a fresh ephemeral key and creates a QR bind task.
func (c *QRConnect) CreateTask(ctx context.Context) (BindTask, error) {
	r := c.Rand
	if r == nil {
		r = rand.Reader
	}
	buf := make([]byte, 32)
	if _, err := io.ReadFull(r, buf); err != nil {
		return BindTask{}, fmt.Errorf("qq bind: generate key: %w", err)
	}
	key := base64.StdEncoding.EncodeToString(buf)
	var env bindEnvelope[bindTaskData]
	if err := c.post(ctx, "/lite/create_bind_task", map[string]string{"key": key}, &env); err != nil {
		return BindTask{}, err
	}
	if env.RetCode != 0 {
		return BindTask{}, fmt.Errorf("qq bind: create task failed: %s (retcode %d)", msgOr(env.Msg, "create_bind_task failed"), env.RetCode)
	}
	taskID := strings.TrimSpace(string(env.Data.TaskID))
	if taskID == "" {
		return BindTask{}, errors.New("qq bind: create task returned empty task_id")
	}
	return BindTask{TaskID: taskID, Key: key, URL: c.connectURL(taskID)}, nil
}

// Poll queries the task status once. On BindCompleted the encrypted bot
// secret is decrypted with the task key.
func (c *QRConnect) Poll(ctx context.Context, task BindTask) (BindResult, error) {
	var env bindEnvelope[bindPollData]
	if err := c.post(ctx, "/lite/poll_bind_result", map[string]string{"task_id": task.TaskID}, &env); err != nil {
		return BindResult{}, err
	}
	if env.RetCode != 0 {
		return BindResult{}, fmt.Errorf("qq bind: poll failed: %s (retcode %d)", msgOr(env.Msg, "poll_bind_result failed"), env.RetCode)
	}
	switch env.Data.Status {
	case 0:
		return BindResult{Status: BindNone}, nil
	case 1:
		return BindResult{Status: BindPending}, nil
	case 2:
		appID := strings.TrimSpace(string(env.Data.BotAppID))
		if appID == "" {
			return BindResult{}, errors.New("qq bind: completed task missing bot app id")
		}
		if strings.TrimSpace(env.Data.BotEncryptSecret) == "" {
			return BindResult{}, errors.New("qq bind: completed task missing encrypted secret")
		}
		secret, err := decryptBindSecret(env.Data.BotEncryptSecret, task.Key)
		if err != nil {
			return BindResult{}, err
		}
		if secret == "" {
			return BindResult{}, errors.New("qq bind: decrypted secret is empty")
		}
		return BindResult{
			Status:     BindCompleted,
			AppID:      appID,
			AppSecret:  secret,
			UserOpenID: strings.TrimSpace(string(env.Data.UserOpenID)),
		}, nil
	case 3:
		return BindResult{Status: BindExpired}, nil
	default:
		return BindResult{}, fmt.Errorf("qq bind: unknown task status %d", env.Data.Status)
	}
}

func (c *QRConnect) connectURL(taskID string) string {
	source := c.Source
	if source == "" {
		source = defaultBindSource
	}
	return "https://q.qq.com/qqbot/openclaw/connect.html?task_id=" + url.QueryEscape(taskID) +
		"&source=" + url.QueryEscape(source) + "&_wv=2"
}

func (c *QRConnect) post(ctx context.Context, path string, body any, out any) error {
	base := c.BaseURL
	if base == "" {
		base = defaultBindBaseURL
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("qq bind: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+path, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("qq bind: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: defaultBindTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("qq bind: %s: %w", path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("qq bind: %s: read response: %w", path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("qq bind: %s: http %d", path, resp.StatusCode)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("qq bind: %s: decode response: %w", path, err)
	}
	return nil
}

func msgOr(msg, fallback string) string {
	if strings.TrimSpace(msg) == "" {
		return fallback
	}
	return msg
}

// decryptBindSecret decrypts bot_encrypt_secret: base64(AES-256-GCM nonce ||
// ciphertext || tag), where the 32-byte key is base64(task key).
func decryptBindSecret(encryptedB64, keyB64 string) (string, error) {
	key, err := decodeBase64(keyB64)
	if err != nil {
		return "", fmt.Errorf("qq bind: decode key: %w", err)
	}
	if len(key) != 32 {
		return "", fmt.Errorf("qq bind: invalid key length %d", len(key))
	}
	raw, err := decodeBase64(encryptedB64)
	if err != nil {
		return "", fmt.Errorf("qq bind: decode secret: %w", err)
	}
	if len(raw) <= 12+16 {
		return "", errors.New("qq bind: encrypted secret too short")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("qq bind: cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("qq bind: gcm: %w", err)
	}
	// QQ lays out nonce(12) || ciphertext || tag(16), which matches Go's
	// ciphertext||tag expectation for raw[12:].
	plain, err := gcm.Open(nil, raw[:12], raw[12:], nil)
	if err != nil {
		return "", fmt.Errorf("qq bind: decrypt secret: %w", err)
	}
	return string(plain), nil
}

func decodeBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty input")
	}
	encs := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	var lastErr error
	for _, enc := range encs {
		b, err := enc.DecodeString(s)
		if err == nil {
			return b, nil
		}
		lastErr = err
	}
	return nil, lastErr
}
