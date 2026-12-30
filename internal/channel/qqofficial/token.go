package qqofficial

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultTokenURL = "https://bots.qq.com/app/getAppAccessToken"
	DefaultAPIBase  = "https://api.sgroup.qq.com"

	tokenRefreshMargin = 60 * time.Second
	defaultTokenTTL    = 7200
)

// TokenSource caches the app access token and refreshes it early.
type TokenSource struct {
	appID     string
	appSecret string
	tokenURL  string
	client    *http.Client
	now       func() time.Time

	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

func NewTokenSource(appID, appSecret, tokenURL string, client *http.Client) *TokenSource {
	if tokenURL == "" {
		tokenURL = DefaultTokenURL
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &TokenSource{
		appID:     appID,
		appSecret: appSecret,
		tokenURL:  tokenURL,
		client:    client,
		now:       time.Now,
	}
}

// Token returns a cached token or fetches a fresh one.
func (t *TokenSource) Token(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if t.token != "" && now.Add(tokenRefreshMargin).Before(t.expiresAt) {
		return t.token, nil
	}
	return t.fetchLocked(ctx, now)
}

// Invalidate drops the cached token if it matches stale (or stale is empty).
func (t *TokenSource) Invalidate(stale string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if stale == "" || t.token == stale {
		t.token = ""
		t.expiresAt = time.Time{}
	}
}

func (t *TokenSource) fetchLocked(ctx context.Context, now time.Time) (string, error) {
	body, err := json.Marshal(map[string]string{
		"appId":        t.appID,
		"clientSecret": t.appSecret,
	})
	if err != nil {
		return "", fmt.Errorf("qq token: encode: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.tokenURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("qq token: new request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("qq token: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("qq token: read: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("qq token: http %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	var tr struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
		Message     string          `json:"message"`
	}
	if err := json.Unmarshal(raw, &tr); err != nil {
		return "", fmt.Errorf("qq token: decode: %w", err)
	}
	if tr.AccessToken == "" {
		return "", fmt.Errorf("qq token: empty access_token: %s", truncate(string(raw), 200))
	}
	ttl := parseExpiresIn(tr.ExpiresIn)
	t.token = tr.AccessToken
	t.expiresAt = now.Add(time.Duration(ttl) * time.Second)
	return t.token, nil
}

// parseExpiresIn accepts expires_in as a JSON number or numeric string.
func parseExpiresIn(raw json.RawMessage) int {
	if len(raw) == 0 {
		return defaultTokenTTL
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		if n > 0 {
			return int(n)
		}
		return defaultTokenTTL
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && v > 0 {
			return v
		}
	}
	return defaultTokenTTL
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
