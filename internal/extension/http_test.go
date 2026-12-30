package extension

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type httpMCPState struct {
	mu            sync.Mutex
	sessionID     string
	initialized   bool
	deleted       bool
	protocols     []string
	sessionHeader []string
	lastArgs      map[string]any
	lastTool      string
	forceError    bool
}

func (st *httpMCPState) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		sessionID := st.sessionID
		forceError := st.forceError
		st.mu.Unlock()
		if r.Method == http.MethodDelete {
			st.mu.Lock()
			st.deleted = r.Header.Get("Mcp-Session-Id") == sessionID
			st.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		hasSession := r.Header.Get("Mcp-Session-Id")
		st.mu.Lock()
		st.sessionHeader = append(st.sessionHeader, hasSession)
		st.protocols = append(st.protocols, r.Header.Get("MCP-Protocol-Version"))
		st.mu.Unlock()
		if forceError {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"forced failure"}}`)
			return
		}
		writeJSONResult := func(result any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", sessionID)
			writeJSONResult(map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "http-helper", "version": "1"},
			})
		case "notifications/initialized":
			if hasSession != sessionID {
				http.Error(w, "missing session", http.StatusBadRequest)
				return
			}
			st.mu.Lock()
			st.initialized = true
			st.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if hasSession != sessionID || r.Header.Get("MCP-Protocol-Version") != "2025-03-26" {
				http.Error(w, "bad session or protocol header", http.StatusBadRequest)
				return
			}
			var params struct {
				Cursor string `json:"cursor"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if params.Cursor == "" {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, ": keepalive\n\n")
				fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":1}}\n\n")
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"result": map[string]any{
						"tools": []any{map[string]any{
							"name": "remote_echo", "description": "echo remotely",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}},
						}},
						"nextCursor": "page2",
					},
				})
				fmt.Fprintf(w, "data: %s\n\n", resp)
				return
			}
			if params.Cursor == "page2" {
				writeJSONResult(map[string]any{
					"tools": []any{map[string]any{
						"name": "remote_fail", "description": "fails remotely",
						"inputSchema": map[string]any{"type": "object"},
					}},
				})
				return
			}
			writeJSONResult(map[string]any{"tools": []any{}})
		case "tools/call":
			if hasSession != sessionID || r.Header.Get("MCP-Protocol-Version") != "2025-03-26" {
				http.Error(w, "bad session or protocol header", http.StatusBadRequest)
				return
			}
			var params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &params); err != nil {
				http.Error(w, "bad params", http.StatusBadRequest)
				return
			}
			st.mu.Lock()
			st.lastTool = params.Name
			st.lastArgs = params.Arguments
			st.mu.Unlock()
			content := []any{map[string]any{"type": "text", "text": "remote:" + fmt.Sprint(params.Arguments["text"])}}
			isErr := false
			if params.Name == "remote_fail" {
				content = []any{map[string]any{"type": "text", "text": "remote failed"}}
				isErr = true
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"content": content, "isError": isErr},
			})
			// Notification before the response must be ignored by the client.
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\n")
			fmt.Fprintf(w, "data: %s\n\n", resp)
		default:
			if len(req.ID) == 0 {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"method not found"}}`, req.ID)
		}
	})
}

func TestHTTPConnStreamableRoundTrip(t *testing.T) {
	st := &httpMCPState{sessionID: "sess-abc"}
	ts := httptest.NewServer(st.handler())
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn := newHTTPConn(ts.URL)
	var init initResult
	params := map[string]any{"protocolVersion": mcpProtocolVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}}
	if err := conn.Call(ctx, "initialize", params, &init); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if init.ProtocolVersion != "2025-03-26" {
		t.Fatalf("init = %+v", init)
	}
	conn.setProtocolVersion(init.ProtocolVersion)
	if err := conn.Notify(ctx, "notifications/initialized", nil); err != nil {
		t.Fatalf("initialized notify: %v", err)
	}
	tools, err := listAllTools(ctx, conn)
	if err != nil {
		t.Fatalf("listAllTools: %v", err)
	}
	tools = assignQualifiedNames("remote", tools)
	if len(tools) != 2 || tools[0].Qualified != "mcp_remote_remote_echo" || tools[1].Name != "remote_fail" {
		t.Fatalf("tools = %+v", tools)
	}
	var res toolCallResult
	if err := conn.Call(ctx, "tools/call", map[string]any{"name": "remote_echo", "arguments": map[string]any{"text": "hi"}}, &res); err != nil {
		t.Fatalf("tools/call: %v", err)
	}
	text, isErr := formatToolResult(res)
	if text != "remote:hi" || isErr {
		t.Fatalf("call result = %q, %v", text, isErr)
	}
	st.mu.Lock()
	lastTool, lastArgs, initialized := st.lastTool, st.lastArgs, st.initialized
	st.mu.Unlock()
	if lastTool != "remote_echo" || lastArgs["text"] != "hi" || !initialized {
		t.Fatalf("server state = tool:%q args:%v init:%v", lastTool, lastArgs, initialized)
	}
	if err := conn.Call(ctx, "tools/call", map[string]any{"name": "remote_fail", "arguments": map[string]any{}}, &res); err != nil {
		t.Fatalf("fail call: %v", err)
	}
	text, isErr = formatToolResult(res)
	if text != "remote failed" || !isErr {
		t.Fatalf("fail result = %q, %v", text, isErr)
	}
	var unknown any
	if err := conn.Call(ctx, "ping/unknown", map[string]any{}, &unknown); err == nil || !strings.Contains(err.Error(), "method not found") {
		t.Fatalf("unknown method err = %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	st.mu.Lock()
	deleted := st.deleted
	st.mu.Unlock()
	if !deleted {
		t.Fatal("DELETE with session id not sent on close")
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if err := conn.Call(ctx, "tools/list", map[string]any{}, nil); err == nil {
		t.Fatal("call after close should fail")
	}
}

func TestHTTPConnErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Non-2xx plain text -> HTTPError.
	ts401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, "unauthorized")
	}))
	defer ts401.Close()
	conn := newHTTPConn(ts401.URL)
	var out any
	err := conn.Call(ctx, "initialize", map[string]any{}, &out)
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 401 || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("401 err = %v", err)
	}
	_ = conn.Close()

	// Non-2xx JSON-RPC error body -> RPCError.
	tsRPC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"forced failure"}}`)
	}))
	defer tsRPC.Close()
	conn2 := newHTTPConn(tsRPC.URL)
	err = conn2.Call(ctx, "initialize", map[string]any{}, &out)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32000 || !strings.Contains(err.Error(), "forced failure") {
		t.Fatalf("rpc err = %v", err)
	}
	_ = conn2.Close()

	// SSE stream without matching response.
	tsSSE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/ping\"}\n\n")
	}))
	defer tsSSE.Close()
	conn3 := newHTTPConn(tsSSE.URL)
	err = conn3.Call(ctx, "initialize", map[string]any{}, &out)
	if err == nil || !strings.Contains(err.Error(), "未收到匹配") {
		t.Fatalf("sse err = %v", err)
	}
	_ = conn3.Close()

	// Empty response body.
	tsEmpty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer tsEmpty.Close()
	conn4 := newHTTPConn(tsEmpty.URL)
	err = conn4.Call(ctx, "initialize", map[string]any{}, &out)
	if err == nil || !strings.Contains(err.Error(), "空响应") {
		t.Fatalf("empty err = %v", err)
	}
	_ = conn4.Close()
}
