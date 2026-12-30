package extension

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func helperArgs() []string {
	return []string{"-test.run=^TestMCPHelperProcess$"}
}

func helperEnv(extra map[string]string) map[string]string {
	env := map[string]string{"PEANUTS_MCP_HELPER": "1"}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

func TestStdioConnProtocolAndCalls(t *testing.T) {
	conn, err := startStdio(os.Args[0], helperArgs(), helperEnv(map[string]string{"PEANUTS_MCP_HELPER_NOISE": "1", "TOKEN": "tok-1"}), nil)
	if err != nil {
		t.Fatalf("startStdio: %v", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var init initResult
	params := map[string]any{"protocolVersion": mcpProtocolVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}}
	if err := conn.Call(ctx, "initialize", params, &init); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if init.ProtocolVersion != "2025-03-26" {
		t.Fatalf("protocol version = %q", init.ProtocolVersion)
	}
	if err := conn.Notify(ctx, "notifications/initialized", nil); err != nil {
		t.Fatalf("initialized notify: %v", err)
	}
	tools, err := listAllTools(ctx, conn)
	if err != nil {
		t.Fatalf("listAllTools: %v", err)
	}
	tools = assignQualifiedNames("helper", tools)
	if len(tools) != 5 {
		t.Fatalf("tools = %+v", tools)
	}
	names := []string{}
	for _, tl := range tools {
		names = append(names, tl.Qualified)
	}
	if strings.Join(names, ",") != "mcp_helper_echo,mcp_helper_fail,mcp_helper_env,mcp_helper_mixed,mcp_helper_slow" {
		t.Fatalf("qualified names = %v", names)
	}
	if len(tools[0].InputSchema) == 0 || !strings.Contains(tools[0].Description, "echo") {
		t.Fatalf("tool 0 metadata = %+v", tools[0])
	}

	call := func(name string, args any) (string, bool, error) {
		var res toolCallResult
		if err := conn.Call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &res); err != nil {
			return "", false, err
		}
		text, isErr := formatToolResult(res)
		return text, isErr, nil
	}
	if text, isErr, err := call("echo", map[string]any{"message": "你好"}); err != nil || isErr || text != "echo:你好" {
		t.Fatalf("echo = %q, %v, %v", text, isErr, err)
	}
	if text, isErr, err := call("fail", map[string]any{}); err != nil || !isErr || text != "failed!" {
		t.Fatalf("fail = %q, %v, %v", text, isErr, err)
	}
	if text, isErr, err := call("env", map[string]any{}); err != nil || isErr || !strings.Contains(text, "token=tok-1") {
		t.Fatalf("env = %q, %v, %v", text, isErr, err)
	}
	wantMixed := "first\n[图片 image/png]\nres\n[资源链接 link]"
	if text, isErr, err := call("mixed", map[string]any{}); err != nil || isErr || text != wantMixed {
		t.Fatalf("mixed = %q, %v, %v", text, isErr, err)
	}
	if _, _, err := call("nope", map[string]any{}); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("unknown tool err = %v", err)
	}
	if _, _, err := call("echo", "not-object"); err == nil {
		t.Fatal("expected unmarshal error for non-object arguments")
	}

	// Context cancellation abandons a slow request and later calls still work.
	slowCtx, slowCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer slowCancel()
	var slowRes toolCallResult
	if err := conn.Call(slowCtx, "tools/call", map[string]any{"name": "slow", "arguments": map[string]any{}}, &slowRes); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow call err = %v", err)
	}
	if text, isErr, err := call("echo", map[string]any{"message": "again"}); err != nil || isErr || text != "echo:again" {
		t.Fatalf("echo after cancel = %q, %v, %v", text, isErr, err)
	}
	start := time.Now()
	if err := conn.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("close took too long: %v", time.Since(start))
	}
	if err := conn.Call(ctx, "tools/list", map[string]any{}, nil); err == nil {
		t.Fatal("call after close should fail")
	}
}

func TestStdioInitErrorAndMissingCommand(t *testing.T) {
	conn, err := startStdio(os.Args[0], helperArgs(), helperEnv(map[string]string{"PEANUTS_MCP_HELPER_MODE": "initfail"}), nil)
	if err != nil {
		t.Fatalf("startStdio: %v", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var init initResult
	err = conn.Call(ctx, "initialize", map[string]any{}, &init)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32000 || !strings.Contains(rpcErr.Message, "init failed") {
		t.Fatalf("init err = %v", err)
	}

	if _, err := startStdio("peanuts-definitely-missing-binary", nil, nil, nil); err == nil {
		t.Fatal("missing binary should fail to start")
	}
}

func TestStdioCloseFailsPending(t *testing.T) {
	conn, err := startStdio(os.Args[0], helperArgs(), helperEnv(nil), nil)
	if err != nil {
		t.Fatalf("startStdio: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Call(ctx, "initialize", map[string]any{}, nil); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		var res toolCallResult
		done <- conn.Call(ctx, "tools/call", map[string]any{"name": "slow", "arguments": map[string]any{}}, &res)
	}()
	time.Sleep(100 * time.Millisecond)
	_ = conn.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("pending call should fail after close")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending call did not return after close")
	}
}

func TestStdioWriteMock(t *testing.T) {
	// Ensure RPCError data and HTTPError formatting stay stable.
	e := &RPCError{Code: 1, Message: "bad", Data: json.RawMessage(`{"x":1}`)}
	if !strings.Contains(e.Error(), "JSON-RPC 错误 1: bad") || !strings.Contains(e.Error(), `{"x":1}`) {
		t.Fatalf("rpc error string = %q", e.Error())
	}
	if (&HTTPError{Status: 500}).Error() != "HTTP 500" {
		t.Fatalf("http error = %q", (&HTTPError{Status: 500}).Error())
	}
	if (&HTTPError{Status: 401, Body: "no"}).Error() != "HTTP 401: no" {
		t.Fatalf("http error body = %q", (&HTTPError{Status: 401, Body: "no"}).Error())
	}
}
