package qqofficial

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"peanuts/internal/channel"
)

const (
	errCodeCredentialExpired = 40011027
)

// passiveRejectCodes are business codes meaning the passive reply anchor is
// expired/exhausted; Dispatcher should switch anchors or push actively.
var passiveRejectCodes = map[int]bool{
	40034128: true, // 被动回复时间或次数超限
	40034005: true, // 被动回复过期/无效（旧口径）
}

// APIError is a classified QQ OpenAPI failure.
type APIError struct {
	Status     int
	Code       int
	Message    string
	Method     string
	Path       string
	RetryAfter time.Duration
	passive    bool
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString("qq api: ")
	b.WriteString(e.Method)
	b.WriteString(" ")
	b.WriteString(e.Path)
	b.WriteString(fmt.Sprintf(": http %d", e.Status))
	if e.Code != 0 {
		b.WriteString(fmt.Sprintf(" code %d", e.Code))
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	return b.String()
}

func (e *APIError) Unwrap() error {
	if e.passive {
		return channel.ErrPassiveReplyRejected
	}
	if e.Status == http.StatusTooManyRequests {
		return channel.ErrRateLimited
	}
	return nil
}

func (e *APIError) IsPassiveRejected() bool { return e.passive }

// ErrorCode exposes the platform business code so upper layers can map
// known failures to friendly messages without importing this package.
func (e *APIError) ErrorCode() int { return e.Code }

// Client is a thin QQ OpenAPI v2 REST client.
type Client struct {
	appID            string
	baseURL          string
	tokens           *TokenSource
	http             *http.Client
	now              func() time.Time
	sleep            func(ctx context.Context, d time.Duration) error
	randFloat        func() float64
	maxServerRetries int
	retryBase        time.Duration
}

func NewClient(appID, baseURL string, tokens *TokenSource, httpClient *http.Client) *Client {
	if baseURL == "" {
		baseURL = DefaultAPIBase
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{
		appID:            appID,
		baseURL:          strings.TrimRight(baseURL, "/"),
		tokens:           tokens,
		http:             httpClient,
		now:              time.Now,
		sleep:            sleepCtx,
		randFloat:        rand.Float64,
		maxServerRetries: 3,
		retryBase:        time.Second,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) retryDelay(attempt int) time.Duration {
	if c.retryBase <= 0 {
		return 0
	}
	base := c.retryBase * (1 << attempt)
	jitter := time.Duration(c.randFloat() * float64(300*time.Millisecond))
	return base + jitter
}

func (c *Client) do(ctx context.Context, method, path string, body any, hdr map[string]string) (json.RawMessage, error) {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("qq api: encode %s %s: %w", method, path, err)
		}
		payload = b
	}

	retriedNet := false
	retriedAuth := false
	attempt := 0

	for {
		token, err := c.tokens.Token(ctx)
		if err != nil {
			return nil, err
		}
		var rd io.Reader
		if payload != nil {
			rd = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
		if err != nil {
			return nil, fmt.Errorf("qq api: new request: %w", err)
		}
		req.Header.Set("Authorization", "QQBot "+token)
		req.Header.Set("X-Union-Appid", c.appID)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}

		res, err := c.http.Do(req)
		if err != nil {
			if !retriedNet && ctx.Err() == nil && isDialError(err) {
				retriedNet = true
				continue
			}
			return nil, fmt.Errorf("qq api: %s %s: %w", method, path, err)
		}

		if res.StatusCode == http.StatusUnauthorized && !retriedAuth {
			drainAndClose(res.Body)
			c.tokens.Invalidate(token)
			retriedAuth = true
			if method == http.MethodGet {
				continue
			}
			// 401 is a definite rejection; do not auto-retry writes to avoid double sends.
			return nil, &APIError{
				Status:  http.StatusUnauthorized,
				Method:  method,
				Path:    path,
				Message: "凭证已刷新，但写请求不自动重试（避免重复发送）",
			}
		}

		if res.StatusCode == http.StatusTooManyRequests {
			retryAfter := parseRetryAfter(res.Header.Get("Retry-After"))
			drainAndClose(res.Body)
			return nil, &APIError{
				Status:     http.StatusTooManyRequests,
				Method:     method,
				Path:       path,
				Message:    "被平台限流（429）",
				RetryAfter: retryAfter,
			}
		}

		raw, readErr := io.ReadAll(io.LimitReader(res.Body, 4<<20))
		res.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("qq api: read response %s %s: %w", method, path, readErr)
		}

		data := json.RawMessage(bytes.TrimSpace(raw))
		if len(data) > 0 && !json.Valid(data) {
			data = nil
		}
		code, msg := businessCodeOf(data)
		if res.StatusCode/100 == 2 && code == 0 {
			return data, nil
		}

		// Credential expired: refresh and retry once, even for writes (official rule).
		if code == errCodeCredentialExpired && !retriedAuth {
			c.tokens.Invalidate(token)
			retriedAuth = true
			continue
		}

		// Server-side transient errors 50000000~59999999: retry with backoff, same body.
		if isRetryableServerCode(code) && attempt < c.maxServerRetries {
			wait := c.retryDelay(attempt)
			attempt++
			if err := c.sleep(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}

		if isPassiveReject(code, msg) {
			return nil, &APIError{
				Status:  res.StatusCode,
				Code:    code,
				Message: msg,
				Method:  method,
				Path:    path,
				passive: true,
			}
		}
		if msg == "" {
			msg = defaultErrMessage(res.StatusCode, raw)
		}
		return nil, &APIError{
			Status:  res.StatusCode,
			Code:    code,
			Message: msg,
			Method:  method,
			Path:    path,
		}
	}
}

func drainAndClose(b io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(b, 1<<16))
	_ = b.Close()
}

func defaultErrMessage(status int, raw []byte) string {
	if s := strings.TrimSpace(string(raw)); s != "" {
		return truncate(s, 300)
	}
	return http.StatusText(status)
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func isRetryableServerCode(code int) bool {
	return code >= 50000000 && code <= 59999999
}

func isPassiveReject(code int, msg string) bool {
	if code != 0 {
		return passiveRejectCodes[code]
	}
	text := strings.ToLower(msg)
	if strings.Contains(text, "msg_id") && (strings.Contains(text, "expire") || strings.Contains(text, "过期")) {
		return true
	}
	if strings.Contains(msg, "被动回复") && (strings.Contains(msg, "过期") || strings.Contains(msg, "超限") || strings.Contains(msg, "次数")) {
		return true
	}
	return false
}

func businessCodeOf(data json.RawMessage) (int, string) {
	if len(data) == 0 {
		return 0, ""
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return 0, ""
	}
	msg := ""
	for _, k := range []string{"message", "msg", "err_msg"} {
		if v, ok := m[k]; ok {
			var s string
			if json.Unmarshal(v, &s) == nil && s != "" {
				msg = s
				break
			}
		}
	}
	for _, k := range []string{"err_code", "code", "errcode"} {
		if v, ok := m[k]; ok {
			if n, ok := rawInt(v); ok && n != 0 {
				return n, msg
			}
		}
	}
	return 0, msg
}

func rawInt(v json.RawMessage) (int, bool) {
	var n int
	if err := json.Unmarshal(v, &n); err == nil {
		return n, true
	}
	var f float64
	if err := json.Unmarshal(v, &f); err == nil {
		return int(f), true
	}
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n, true
		}
	}
	return 0, false
}

// isDialError reports whether err happened before a connection was
// established, meaning the request definitely never reached the server.
func isDialError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	return false
}

// GatewayURL fetches the current WebSocket gateway URL.
func (c *Client) GatewayURL(ctx context.Context) (string, error) {
	raw, err := c.do(ctx, http.MethodGet, "/gateway/bot", nil, nil)
	if err != nil {
		return "", err
	}
	var r struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || r.URL == "" {
		return "", fmt.Errorf("qq api: /gateway/bot invalid response: %s", truncate(string(raw), 200))
	}
	return r.URL, nil
}

type Markdown struct {
	Content string `json:"content"`
}

type Media struct {
	FileInfo string `json:"file_info"`
}

// MessageReference quotes an earlier inbound message by its REFIDX id.
type MessageReference struct {
	MessageID string `json:"message_id"`
}

type TuwenContent struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	URL         string `json:"url"`
	PicURL      string `json:"pic_url"`
}

// TuwenCard is the QQ official 图文卡片 payload (msg_type=8).
type TuwenCard struct {
	Type    string       `json:"type"`
	Content TuwenContent `json:"content"`
}

type SendPayload struct {
	MsgType          int               `json:"msg_type"`
	Content          string            `json:"content"`
	MsgID            string            `json:"msg_id,omitempty"`
	MsgSeq           int               `json:"msg_seq,omitempty"`
	EventID          string            `json:"event_id,omitempty"`
	Markdown         *Markdown         `json:"markdown,omitempty"`
	Keyboard         *channel.Keyboard `json:"keyboard,omitempty"`
	Media            *Media            `json:"media,omitempty"`
	Card             *TuwenCard        `json:"card,omitempty"`
	MessageReference *MessageReference `json:"message_reference,omitempty"`
}

func messagePath(scope channel.Scope, peerID string) string {
	if scope == channel.ScopeGroup {
		return "/v2/groups/" + url.PathEscape(peerID) + "/messages"
	}
	return "/v2/users/" + url.PathEscape(peerID) + "/messages"
}

// SendMessage posts a message and returns the platform message id.
func (c *Client) SendMessage(ctx context.Context, scope channel.Scope, peerID string, p SendPayload) (string, error) {
	if p.MsgID != "" && p.EventID != "" {
		return "", fmt.Errorf("qq api: msg_id and event_id are mutually exclusive")
	}
	raw, err := c.do(ctx, http.MethodPost, messagePath(scope, peerID), p, nil)
	if err != nil {
		return "", err
	}
	var r struct {
		ID    string `json:"id"`
		MsgID string `json:"msg_id"`
	}
	_ = json.Unmarshal(raw, &r)
	id := r.ID
	if id == "" {
		id = r.MsgID
	}
	if id == "" {
		return "", fmt.Errorf("qq api: send message response has no id: %s", truncate(string(raw), 200))
	}
	return id, nil
}

const (
	FileTypeImage = 1
	FileTypeVideo = 2
	FileTypeVoice = 3
	FileTypeFile  = 4

	// DirectUploadLimit is the max size for base64 file_data uploads (~5MB).
	DirectUploadLimit = 5 << 20
)

type UploadRequest struct {
	FileType int    `json:"file_type"`
	URL      string `json:"url,omitempty"`
	FileData string `json:"file_data,omitempty"`
	FileName string `json:"file_name,omitempty"`
	UploadID string `json:"upload_id,omitempty"`
}

type UploadResponse struct {
	FileUUID string `json:"file_uuid"`
	FileInfo string `json:"file_info"`
	TTL      int    `json:"ttl"`
}

func filesPath(scope channel.Scope, peerID string) string {
	if scope == channel.ScopeGroup {
		return "/v2/groups/" + url.PathEscape(peerID) + "/files"
	}
	return "/v2/users/" + url.PathEscape(peerID) + "/files"
}

// UploadMedia uploads rich media and returns the file_info token.
func (c *Client) UploadMedia(ctx context.Context, scope channel.Scope, peerID string, req UploadRequest) (UploadResponse, error) {
	body := map[string]any{
		"file_type":    req.FileType,
		"srv_send_msg": false,
	}
	if req.URL != "" {
		body["url"] = req.URL
	}
	if req.FileData != "" {
		body["file_data"] = req.FileData
		if req.FileName != "" {
			body["file_name"] = req.FileName
		}
	}
	if req.UploadID != "" {
		body["upload_id"] = req.UploadID
	}
	raw, err := c.do(ctx, http.MethodPost, filesPath(scope, peerID), body, nil)
	if err != nil {
		return UploadResponse{}, err
	}
	var r UploadResponse
	if err := json.Unmarshal(raw, &r); err != nil || r.FileInfo == "" {
		return UploadResponse{}, fmt.Errorf("qq api: upload media invalid response: %s", truncate(string(raw), 200))
	}
	return r, nil
}

// PutInteraction acknowledges an interaction callback (required for button
// interactions, otherwise the client keeps spinning).
func (c *Client) PutInteraction(ctx context.Context, interactionID string, code int) error {
	_, err := c.do(ctx, http.MethodPut, "/interactions/"+url.PathEscape(interactionID),
		map[string]any{"code": code},
		map[string]string{"X-Callback-AppID": c.appID})
	return err
}
