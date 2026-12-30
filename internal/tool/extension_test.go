package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/tool"
)

type fakeExtensionCaller struct {
	text     string
	isError  bool
	err      error
	lastName string
	lastArgs json.RawMessage
}

func (f *fakeExtensionCaller) CallTool(ctx context.Context, qualifiedName string, args json.RawMessage) (string, bool, error) {
	f.lastName = qualifiedName
	f.lastArgs = append(json.RawMessage(nil), args...)
	return f.text, f.isError, f.err
}

func newTestExtensionTool(caller tool.ExtensionCaller) tool.ExtensionTool {
	return tool.ExtensionTool{
		Extension:     "helper",
		ToolName:      "echo",
		QualifiedName: "mcp_helper_echo",
		Desc:          "echo tool",
		InputSchema:   json.RawMessage(`{"type":"object","properties":{"message":{"type":"string"}}}`),
		ToolTier:      auth.TierMember,
		ToolScopes:    []string{"group"},
		Caller:        caller,
	}
}

func TestExtensionToolMetadataAndExecute(t *testing.T) {
	caller := &fakeExtensionCaller{text: "echo:hi"}
	et := newTestExtensionTool(caller)
	if et.Name() != "mcp_helper_echo" || et.Description() != "echo tool" || et.MinTier() != auth.TierMember {
		t.Fatalf("metadata = %q %q %v", et.Name(), et.Description(), et.MinTier())
	}
	if scopes := et.Scopes(); len(scopes) != 1 || scopes[0] != "group" {
		t.Fatalf("scopes = %v", scopes)
	}
	if string(et.Schema()) != `{"type":"object","properties":{"message":{"type":"string"}}}` {
		t.Fatalf("schema = %s", et.Schema())
	}
	kind, ext := et.ToolSource()
	if kind != tool.ExtensionToolSource || ext != "helper" {
		t.Fatalf("source = %q %q", kind, ext)
	}

	res, err := et.Execute(context.Background(), tool.Call{Args: json.RawMessage(`{"message":"hi"}`)})
	if err != nil || res.IsError || res.Text != "echo:hi" {
		t.Fatalf("execute = %+v, %v", res, err)
	}
	if caller.lastName != "mcp_helper_echo" || string(caller.lastArgs) != `{"message":"hi"}` {
		t.Fatalf("caller got %q %s", caller.lastName, caller.lastArgs)
	}

	// Empty args become {}.
	caller.lastArgs = nil
	if _, err := et.Execute(context.Background(), tool.Call{}); err != nil {
		t.Fatalf("empty args: %v", err)
	}
	if string(caller.lastArgs) != `{}` {
		t.Fatalf("empty args forwarded as %s", caller.lastArgs)
	}

	// Non-object args are rejected before calling the extension.
	caller.lastArgs = nil
	res, err = et.Execute(context.Background(), tool.Call{Args: json.RawMessage(`[1,2]`)})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "JSON 对象") || caller.lastArgs != nil {
		t.Fatalf("non-object result = %+v, %v, args=%s", res, err, caller.lastArgs)
	}

	// Extension isError is passed through.
	caller.isError = true
	caller.text = "failed!"
	res, err = et.Execute(context.Background(), tool.Call{Args: json.RawMessage(`{}`)})
	if err != nil || !res.IsError || res.Text != "failed!" {
		t.Fatalf("isError result = %+v, %v", res, err)
	}

	// Transport errors become tool error text rather than Go errors.
	caller.isError = false
	caller.err = errors.New("boom")
	res, err = et.Execute(context.Background(), tool.Call{Args: json.RawMessage(`{}`)})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "扩展调用失败：boom") {
		t.Fatalf("caller error result = %+v, %v", res, err)
	}

	// Nil caller.
	bad := newTestExtensionTool(nil)
	res, err = bad.Execute(context.Background(), tool.Call{Args: json.RawMessage(`{}`)})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Fatalf("nil caller result = %+v, %v", res, err)
	}

	// Empty schema defaults to object; empty scopes default to both.
	empty := tool.ExtensionTool{QualifiedName: "x"}
	if string(empty.Schema()) != `{"type":"object"}` {
		t.Fatalf("default schema = %s", empty.Schema())
	}
	if scopes := empty.Scopes(); len(scopes) != 1 || scopes[0] != "both" {
		t.Fatalf("default scopes = %v", scopes)
	}
}

func TestRegistryExtensionToolTierScopeAndUnregister(t *testing.T) {
	reg := tool.NewRegistry()
	caller := &fakeExtensionCaller{text: "ok"}
	et := newTestExtensionTool(caller)
	reg.Register(et)
	reg.Register(&fakeTool{name: "builtin", minTier: auth.TierStranger, scopes: []string{"both"}})

	if got := reg.ForTier(auth.TierMember, channel.ScopeC2C); len(got) != 1 || got[0].Name() != "builtin" {
		t.Fatalf("member c2c tools = %v", got)
	}
	if got := reg.ForTier(auth.TierStranger, channel.ScopeGroup); len(got) != 1 || got[0].Name() != "builtin" {
		t.Fatalf("stranger group tools = %v", got)
	}
	if _, err := reg.Execute(context.Background(), "mcp_helper_echo", tool.Call{Tier: auth.TierStranger, Scope: channel.ScopeGroup, Args: json.RawMessage(`{}`)}); !errors.Is(err, tool.ErrPermission) {
		t.Fatalf("stranger execute err = %v", err)
	}
	res, err := reg.Execute(context.Background(), "mcp_helper_echo", tool.Call{Tier: auth.TierMember, Scope: channel.ScopeGroup, Args: json.RawMessage(`{}`)})
	if err != nil || res.Text != "ok" || caller.lastName != "mcp_helper_echo" {
		t.Fatalf("member execute = %+v, %v", res, err)
	}

	reg.Unregister("mcp_helper_echo")
	if got := reg.ForTier(auth.TierOwner, channel.ScopeGroup); len(got) != 1 || got[0].Name() != "builtin" {
		t.Fatalf("tools after unregister = %v", got)
	}
	if _, err := reg.Execute(context.Background(), "mcp_helper_echo", tool.Call{Tier: auth.TierOwner, Scope: channel.ScopeGroup}); !errors.Is(err, tool.ErrNotFound) {
		t.Fatalf("execute unregistered err = %v", err)
	}
	// Unregister unknown is a no-op; Register(nil) after unregister is safe.
	reg.Unregister("never-existed")
	reg.Unregister("mcp_helper_echo")
}
