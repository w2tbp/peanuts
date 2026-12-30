package extension

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const maxHTTPBodyBytes = 8 << 20

type httpConn struct {
	url         string
	client      *http.Client
	transport   *http.Transport
	mu          sync.Mutex
	nextID      int64
	sessionID   string
	protocolVer string
	closed      bool
}

func newHTTPConn(endpoint string) *httpConn {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.MaxIdleConns = 4
	base.MaxIdleConnsPerHost = 4
	base.IdleConnTimeout = 60 * time.Second
	return &httpConn{
		url:       endpoint,
		transport: base,
		client:    &http.Client{Transport: base},
	}
}

func (c *httpConn) setProtocolVersion(v string) {
	c.mu.Lock()
	c.protocolVer = v
	c.mu.Unlock()
}

func (c *httpConn) snapshot() (sessionID, protocolVer string, closed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID, c.protocolVer, c.closed
}

func (c *httpConn) applyHeaders(req *http.Request, sessionID, protocolVer string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	if protocolVer != "" {
		req.Header.Set("MCP-Protocol-Version", protocolVer)
	}
}

func (c *httpConn) captureSession(resp *http.Response) {
	if v := resp.Header.Get("Mcp-Session-Id"); v != "" {
		c.mu.Lock()
		c.sessionID = v
		c.mu.Unlock()
	}
}

func (c *httpConn) Call(ctx context.Context, method string, params any, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionID, protocolVer, closed := c.snapshot()
	if closed {
		return errors.New("扩展连接已关闭")
	}
	id := atomic.AddInt64(&c.nextID, 1)
	payload := jsonRPCRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("编码请求失败: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("创建请求失败: %w", err)
	}
	c.applyHeaders(req, sessionID, protocolVer)
	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("请求扩展服务失败: %w", err)
	}
	defer resp.Body.Close()
	c.captureSession(resp)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return httpStatusError(resp)
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType == "text/event-stream" {
		return readSSEResponse(resp.Body, id, out)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes+1))
	if err != nil {
		return fmt.Errorf("读取扩展响应失败: %w", err)
	}
	if len(data) > maxHTTPBodyBytes {
		return errors.New("扩展响应过大")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return errors.New("扩展返回了空响应")
	}
	var msg jsonRPCResponse
	if err := json.Unmarshal(data, &msg); err != nil {
		return fmt.Errorf("解析扩展响应失败: %w", err)
	}
	if msg.Error == nil && msg.Method == "" && !idMatches(msg.ID, id) {
		return errors.New("扩展返回的 JSON-RPC 响应 id 不匹配")
	}
	return decodeRPCResponse(&msg, out)
}

func (c *httpConn) Notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionID, protocolVer, closed := c.snapshot()
	if closed {
		return errors.New("扩展连接已关闭")
	}
	body, err := json.Marshal(jsonRPCNotification{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		return fmt.Errorf("编码通知失败: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("创建请求失败: %w", err)
	}
	c.applyHeaders(req, sessionID, protocolVer)
	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("发送扩展通知失败: %w", err)
	}
	defer resp.Body.Close()
	c.captureSession(resp)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return httpStatusError(resp)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return nil
}

func httpStatusError(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	var msg jsonRPCResponse
	if len(bytes.TrimSpace(data)) > 0 && json.Unmarshal(data, &msg) == nil && msg.Error != nil {
		return msg.Error
	}
	text := strings.TrimSpace(string(data))
	if len(text) > 300 {
		text = text[:300] + "…"
	}
	return &HTTPError{Status: resp.StatusCode, Body: text}
}

func readSSEResponse(r io.Reader, wantID int64, out any) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	var dataLines []string
	total := 0
	dispatch := func() (bool, error) {
		if len(dataLines) == 0 {
			return false, nil
		}
		data := strings.Join(dataLines, "\n")
		dataLines = nil
		trimmed := strings.TrimSpace(data)
		if trimmed == "" || trimmed == "[DONE]" {
			return false, nil
		}
		var msg jsonRPCResponse
		if err := json.Unmarshal([]byte(trimmed), &msg); err != nil {
			// Ignore comments/keepalives that are not JSON.
			return false, nil
		}
		if msg.Method == "" && msg.Error == nil && !idMatches(msg.ID, wantID) {
			// Notification or unrelated response.
			return false, nil
		}
		if msg.Method != "" {
			return false, nil
		}
		if err := decodeRPCResponse(&msg, out); err != nil {
			return true, err
		}
		return true, nil
	}
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" {
			done, err := dispatch()
			if err != nil {
				return err
			}
			if done {
				return nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "data:") {
			v := strings.TrimPrefix(line, "data:")
			v = strings.TrimPrefix(v, " ")
			total += len(v)
			if total > maxHTTPBodyBytes {
				return errors.New("扩展 SSE 响应过大")
			}
			dataLines = append(dataLines, v)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("读取扩展 SSE 响应失败: %w", err)
	}
	done, err := dispatch()
	if err != nil {
		return err
	}
	if done {
		return nil
	}
	return errors.New("扩展 SSE 响应结束但未收到匹配的 JSON-RPC 响应")
}

func (c *httpConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	sid := c.sessionID
	pv := c.protocolVer
	c.sessionID = ""
	c.mu.Unlock()
	if sid != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.url, nil)
		if err == nil {
			c.applyHeaders(req, sid, pv)
			if resp, err := c.client.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
			}
		}
		cancel()
	}
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
	return nil
}
