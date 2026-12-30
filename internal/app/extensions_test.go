package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"peanuts/internal/server"
)

type appMCPCall struct {
	Name string
	Args map[string]any
}

type appMCP struct {
	mu       sync.Mutex
	calls    []appMCPCall
	deletes  int
	sessions int
}

func (m *appMCP) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			m.mu.Lock()
			m.deletes++
			m.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		writeResult := func(result any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		}
		switch req.Method {
		case "initialize":
			m.mu.Lock()
			m.sessions++
			m.mu.Unlock()
			w.Header().Set("Mcp-Session-Id", "app-sess")
			writeResult(map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{},
				"serverInfo":      map[string]any{"name": "app-mcp", "version": "1"},
			})
		case "notifications/initialized":
			if r.Header.Get("Mcp-Session-Id") != "app-sess" {
				http.Error(w, "missing session", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != "app-sess" || r.Header.Get("MCP-Protocol-Version") != "2025-03-26" {
				http.Error(w, "bad session or protocol header", http.StatusBadRequest)
				return
			}
			writeResult(map[string]any{"tools": []any{map[string]any{
				"name":        "lookup",
				"description": "查询资料",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"query": map[string]any{"type": "string"}},
					"required":   []string{"query"},
				},
			}}})
		case "tools/call":
			if r.Header.Get("Mcp-Session-Id") != "app-sess" || r.Header.Get("MCP-Protocol-Version") != "2025-03-26" {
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
			m.mu.Lock()
			m.calls = append(m.calls, appMCPCall{Name: params.Name, Args: params.Arguments})
			m.mu.Unlock()
			writeResult(map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "ext-result:" + fmt.Sprint(params.Arguments["query"])}},
			})
		default:
			if len(req.ID) == 0 {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		}
	})
}

func (m *appMCP) snapshot() (calls []appMCPCall, deletes, sessions int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]appMCPCall(nil), m.calls...), m.deletes, m.sessions
}

func extensionTestRequest(url string, enabled bool) server.ExtensionRequest {
	return server.ExtensionRequest{
		Name:        "demo",
		Description: "演示扩展",
		Transport:   "http",
		URL:         url,
		Enabled:     &enabled,
	}
}

func findToolView(tools []server.ToolView, name string) (server.ToolView, bool) {
	for _, tv := range tools {
		if tv.Name == name {
			return tv, true
		}
	}
	return server.ToolView{}, false
}

func findExtensionTool(view server.ExtensionView, name string) (server.ExtensionToolView, bool) {
	for _, tv := range view.Tools {
		if tv.Name == name {
			return tv, true
		}
	}
	return server.ExtensionToolView{}, false
}

func TestExtensionToolEndToEnd(t *testing.T) {
	mcp := &appMCP{}
	mcpSrv := httptest.NewServer(mcp.handler())
	defer mcpSrv.Close()
	env := newTestEnv(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	view, err := env.app.InstallExtension(ctx, extensionTestRequest(mcpSrv.URL, true))
	if err != nil {
		t.Fatalf("InstallExtension: %v", err)
	}
	if view.Name != "demo" || !view.Enabled || view.Status != "ready" || len(view.Tools) != 1 {
		t.Fatalf("install view = %+v", view)
	}
	tv, ok := findExtensionTool(view, "mcp_demo_lookup")
	if !ok || tv.Tool != "lookup" || tv.MinTier != "owner" || tv.Configured || len(tv.Scopes) != 1 || tv.Scopes[0] != "both" ||
		tv.DefaultMinTier != "owner" || len(tv.DefaultScopes) != 1 || tv.DefaultScopes[0] != "both" {
		t.Fatalf("extension tool view = %+v", tv)
	}
	registered, ok := findToolView(env.app.Tools(), "mcp_demo_lookup")
	if !ok || registered.Source != "extension" || registered.Extension != "demo" || registered.MinTier != "owner" {
		t.Fatalf("registered tool view = %+v", registered)
	}

	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		if strings.HasPrefix(lastUserText(call.Messages), "查一下") && strings.Contains(string(call.Tools), `"mcp_demo_lookup"`) {
			return fakeToolCall{Name: "mcp_demo_lookup", Args: `{"query":"天气"}`}, true
		}
		return fakeToolCall{}, false
	}
	env.llm.mu.Unlock()

	runCancel, errc := env.start()
	defer env.stop(runCancel, errc)

	// Owner sees the extension tool and can call it through the agent loop.
	env.adapter.events <- c2cEvent("e1", "owner-1", "owner-1", "主人", "查一下天气", "m1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:查一下天气" {
		t.Fatalf("owner reply = %+v", out)
	}
	calls, _, _ := mcp.snapshot()
	if len(calls) != 1 || calls[0].Name != "lookup" || calls[0].Args["query"] != "天气" {
		t.Fatalf("mcp calls after owner = %+v", calls)
	}

	// Member does not see the extension tool (default owner tier).
	env.adapter.events <- c2cEvent("e2", "u1", "u1", "小明", "查一下", "m2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:查一下" {
		t.Fatalf("member reply = %+v", out)
	}
	llmCalls := env.llm.callsCopy()
	if len(llmCalls) != 3 {
		t.Fatalf("llm calls = %d, want 3", len(llmCalls))
	}
	if !strings.Contains(string(llmCalls[0].Tools), `"mcp_demo_lookup"`) {
		t.Fatalf("owner tools missing extension tool: %s", llmCalls[0].Tools)
	}
	if tmsgs := toolMessages(llmCalls[1]); len(tmsgs) != 1 || tmsgs[0] != "ext-result:天气" {
		t.Fatalf("owner tool messages = %v", tmsgs)
	}
	if strings.Contains(string(llmCalls[2].Tools), `"mcp_demo_lookup"`) {
		t.Fatalf("member saw owner-only extension tool: %s", llmCalls[2].Tools)
	}
	if calls, _, _ := mcp.snapshot(); len(calls) != 1 {
		t.Fatalf("member triggered mcp call: %+v", calls)
	}

	// Admin lowers the tool tier to member; next member turn exposes and calls it.
	tier := "member"
	updated, err := env.app.UpdateExtensionTool(ctx, "mcp_demo_lookup", server.ExtensionToolPatch{MinTier: &tier})
	if err != nil {
		t.Fatalf("UpdateExtensionTool: %v", err)
	}
	tv, _ = findExtensionTool(updated, "mcp_demo_lookup")
	if tv.MinTier != "member" || !tv.Configured || !tv.Enabled {
		t.Fatalf("updated tool view = %+v", tv)
	}
	if registered, _ := findToolView(env.app.Tools(), "mcp_demo_lookup"); registered.MinTier != "member" {
		t.Fatalf("registry tool tier not updated: %+v", registered)
	}
	env.adapter.events <- c2cEvent("e3", "u1", "u1", "小明", "查一下天气", "m3")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:查一下天气" {
		t.Fatalf("member reply after upgrade = %+v", out)
	}
	llmCalls = env.llm.callsCopy()
	if len(llmCalls) != 5 {
		t.Fatalf("llm calls after upgrade = %d, want 5", len(llmCalls))
	}
	if !strings.Contains(string(llmCalls[3].Tools), `"mcp_demo_lookup"`) {
		t.Fatalf("member tools after upgrade missing extension tool: %s", llmCalls[3].Tools)
	}
	if calls, _, _ := mcp.snapshot(); len(calls) != 2 || calls[1].Args["query"] != "天气" {
		t.Fatalf("mcp calls after member upgrade = %+v", calls)
	}

	// Disabling removes the tool from the registry and the LLM tool list.
	disabled, err := env.app.DisableExtension(ctx, "demo")
	if err != nil {
		t.Fatalf("DisableExtension: %v", err)
	}
	if disabled.Enabled || disabled.Status != "disabled" {
		t.Fatalf("disabled view = %+v", disabled)
	}
	if _, ok := findToolView(env.app.Tools(), "mcp_demo_lookup"); ok {
		t.Fatalf("extension tool still registered after disable: %+v", env.app.Tools())
	}
	env.adapter.events <- c2cEvent("e4", "owner-1", "owner-1", "主人", "查一下天气", "m4")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:查一下天气" {
		t.Fatalf("owner reply after disable = %+v", out)
	}
	llmCalls = env.llm.callsCopy()
	if len(llmCalls) != 6 {
		t.Fatalf("llm calls after disable = %d, want 6", len(llmCalls))
	}
	if strings.Contains(string(llmCalls[5].Tools), `"mcp_demo_lookup"`) {
		t.Fatalf("disabled tool still offered: %s", llmCalls[5].Tools)
	}
	if calls, deletes, _ := mcp.snapshot(); len(calls) != 2 || deletes != 1 {
		t.Fatalf("mcp state after disable = calls:%+v deletes:%d", calls, deletes)
	}

	// Re-enable brings it back and admin listing reflects it.
	enabledView, err := env.app.EnableExtension(ctx, "demo")
	if err != nil || !enabledView.Enabled || enabledView.Status != "ready" {
		t.Fatalf("EnableExtension = %+v, %v", enabledView, err)
	}
	if _, ok := findToolView(env.app.Tools(), "mcp_demo_lookup"); !ok {
		t.Fatalf("extension tool missing after re-enable: %+v", env.app.Tools())
	}
	list, err := env.app.Extensions(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "demo" || list[0].Status != "ready" {
		t.Fatalf("Extensions = %+v, %v", list, err)
	}
	if err := env.app.UninstallExtension(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("uninstall missing err = %v", err)
	}
}

func TestExtensionRestoredAfterRestart(t *testing.T) {
	mcp := &appMCP{}
	mcpSrv := httptest.NewServer(mcp.handler())
	defer mcpSrv.Close()
	env := newTestEnv(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, err := env.app.InstallExtension(ctx, extensionTestRequest(mcpSrv.URL, true)); err != nil {
		t.Fatalf("InstallExtension: %v", err)
	}
	runCancel, errc := env.start()
	env.stop(runCancel, errc)
	_, deletes, sessions := mcp.snapshot()
	if sessions == 0 || deletes == 0 {
		t.Fatalf("mcp session not closed on app stop: sessions=%d deletes=%d", sessions, deletes)
	}

	env.open()
	exts, err := env.app.Extensions(ctx)
	if err != nil || len(exts) != 1 || !exts[0].Enabled || exts[0].Status != "stopped" {
		t.Fatalf("extensions after reopen = %+v, %v", exts, err)
	}
	if _, ok := findToolView(env.app.Tools(), "mcp_demo_lookup"); ok {
		t.Fatal("tool registered before Start connects")
	}
	runCancel, errc = env.start()
	defer env.stop(runCancel, errc)
	waitForCondition(t, 5*time.Second, func() bool {
		_, ok := findToolView(env.app.Tools(), "mcp_demo_lookup")
		return ok
	})
	exts, err = env.app.Extensions(ctx)
	if err != nil || len(exts) != 1 || exts[0].Status != "ready" {
		t.Fatalf("extensions after restart = %+v, %v", exts, err)
	}
}
