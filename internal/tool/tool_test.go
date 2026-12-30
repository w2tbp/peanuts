package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/tool"
)

type fakeTool struct {
	name     string
	minTier  auth.Tier
	scopes   []string
	res      tool.Result
	err      error
	lastCall tool.Call
}

func (f *fakeTool) Name() string            { return f.name }
func (f *fakeTool) Description() string     { return "fake " + f.name }
func (f *fakeTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (f *fakeTool) MinTier() auth.Tier      { return f.minTier }
func (f *fakeTool) Scopes() []string        { return f.scopes }
func (f *fakeTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	f.lastCall = call
	return f.res, f.err
}

func TestRegistryForTierAndScope(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&fakeTool{name: "zeta", minTier: auth.TierMember, scopes: []string{"both"}})
	reg.Register(&fakeTool{name: "alpha", minTier: auth.TierMember, scopes: []string{"both"}})
	reg.Register(&fakeTool{name: "owner_only", minTier: auth.TierOwner, scopes: []string{"both"}})
	reg.Register(&fakeTool{name: "group_only", minTier: auth.TierMember, scopes: []string{"group"}})
	reg.Register(&fakeTool{name: "c2c_only", minTier: auth.TierMember, scopes: []string{"c2c"}})
	reg.Register(nil)
	reg.Register(&fakeTool{name: ""})

	names := func(list []tool.Tool) []string {
		out := make([]string, len(list))
		for i, x := range list {
			out[i] = x.Name()
		}
		return out
	}

	got := names(reg.ForTier(auth.TierStranger, channel.ScopeGroup))
	if len(got) != 0 {
		t.Fatalf("stranger tools = %v", got)
	}
	got = names(reg.ForTier(auth.TierMember, channel.ScopeGroup))
	want := []string{"alpha", "group_only", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("group member tools = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("group member tools = %v, want %v", got, want)
		}
	}
	got = names(reg.ForTier(auth.TierOwner, channel.ScopeC2C))
	want = []string{"alpha", "c2c_only", "owner_only", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("c2c owner tools = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("c2c owner tools = %v, want %v", got, want)
		}
	}
}

func TestRegistryExecuteChecksPermission(t *testing.T) {
	reg := tool.NewRegistry()
	ft := &fakeTool{name: "echo", minTier: auth.TierMember, scopes: []string{"c2c"}, res: tool.Result{Text: "ok"}}
	reg.Register(ft)
	ctx := context.Background()

	res, err := reg.Execute(ctx, "echo", tool.Call{Tier: auth.TierMember, Scope: channel.ScopeC2C})
	if err != nil || res.Text != "ok" {
		t.Fatalf("execute = %+v, %v", res, err)
	}
	if _, err := reg.Execute(ctx, "echo", tool.Call{Tier: auth.TierStranger, Scope: channel.ScopeC2C}); !errors.Is(err, tool.ErrPermission) {
		t.Fatalf("stranger err = %v, want ErrPermission", err)
	}
	if _, err := reg.Execute(ctx, "echo", tool.Call{Tier: auth.TierMember, Scope: channel.ScopeGroup}); !errors.Is(err, tool.ErrPermission) {
		t.Fatalf("bad scope err = %v, want ErrPermission", err)
	}
	if _, err := reg.Execute(ctx, "missing", tool.Call{Tier: auth.TierOwner}); !errors.Is(err, tool.ErrNotFound) {
		t.Fatalf("missing err = %v, want ErrNotFound", err)
	}
}

func TestQQSend(t *testing.T) {
	ctx := context.Background()
	var send tool.QQSend
	if send.MinTier() != auth.TierMember {
		t.Fatalf("min tier = %v", send.MinTier())
	}
	res, err := send.Execute(ctx, tool.Call{
		Scope:  channel.ScopeGroup,
		PeerID: "group-1",
		Args:   json.RawMessage(`{"content":"大家好"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("execute = %+v, %v", res, err)
	}
	if len(res.Deliver) != 1 || res.Deliver[0].Text != "大家好" || res.Deliver[0].PeerID != "group-1" || res.Deliver[0].Scope != channel.ScopeGroup {
		t.Fatalf("deliver = %+v", res.Deliver)
	}
	if r, err := send.Execute(ctx, tool.Call{Args: json.RawMessage(`{"content":"  "}`)}); err != nil || !r.IsError {
		t.Fatalf("empty content = %+v, %v", r, err)
	}
	if _, err := send.Execute(ctx, tool.Call{Args: json.RawMessage(`not-json`)}); err == nil {
		t.Fatal("bad json should fail")
	}
}
