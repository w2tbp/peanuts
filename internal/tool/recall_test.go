package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/memory"
	"peanuts/internal/tool"
)

type fakeRecaller struct {
	calls int
	q     memory.Query
	res   memory.Result
	err   error
}

func (f *fakeRecaller) Recall(_ context.Context, q memory.Query) (memory.Result, error) {
	f.calls++
	f.q = q
	return f.res, f.err
}

func execRecall(t *testing.T, impl tool.Recall, args any) (tool.Result, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return impl.Execute(context.Background(), tool.Call{
		SessionID: "s1", ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", SenderID: "u1",
		Tier: auth.TierMember, Args: raw,
	})
}

func TestRecallMetadata(t *testing.T) {
	var impl tool.Recall
	if impl.Name() != "recall" || impl.MinTier() != auth.TierMember {
		t.Fatalf("name=%q tier=%v", impl.Name(), impl.MinTier())
	}
	if scopes := impl.Scopes(); len(scopes) != 1 || scopes[0] != "both" {
		t.Fatalf("scopes = %v", impl.Scopes())
	}
	if !strings.Contains(impl.Description(), "关键词") || !strings.Contains(impl.Description(), "不要编造") {
		t.Errorf("description = %q", impl.Description())
	}
	var schema struct {
		Properties map[string]struct {
			Type    string `json:"type"`
			Minimum *int   `json:"minimum"`
			Maximum *int   `json:"maximum"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(impl.Schema(), &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	q, ok := schema.Properties["query"]
	if !ok || q.Type != "string" {
		t.Fatalf("schema query = %+v", schema)
	}
	tk, ok := schema.Properties["top_k"]
	if !ok || tk.Type != "integer" || tk.Minimum == nil || *tk.Minimum != 1 || tk.Maximum == nil || *tk.Maximum != 50 {
		t.Fatalf("schema top_k = %+v", tk)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "query" {
		t.Fatalf("required = %v", schema.Required)
	}
}

func TestRecallValidation(t *testing.T) {
	fake := &fakeRecaller{}
	impl := tool.Recall{Recaller: fake}

	for _, args := range []map[string]any{
		{},
		{"query": ""},
		{"query": "   "},
	} {
		res, err := execRecall(t, impl, args)
		if err != nil {
			t.Fatalf("args %v err = %v", args, err)
		}
		if !res.IsError || !strings.Contains(res.Text, "query") {
			t.Errorf("args %v res = %+v", args, res)
		}
	}
	// overly long query
	long := strings.Repeat("长", 201)
	res, err := execRecall(t, impl, map[string]any{"query": long})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "200") {
		t.Errorf("long query res = %+v err=%v", res, err)
	}
	// top_k out of range
	for _, k := range []int{-1, 51} {
		res, err := execRecall(t, impl, map[string]any{"query": "天气", "top_k": k})
		if err != nil || !res.IsError || !strings.Contains(res.Text, "top_k") {
			t.Errorf("top_k %d res = %+v err=%v", k, res, err)
		}
	}
	if fake.calls != 0 {
		t.Errorf("validation failures reached recaller: %d", fake.calls)
	}
	// malformed JSON returns an error
	if _, err := impl.Execute(context.Background(), tool.Call{Args: json.RawMessage(`{`)}); err == nil {
		t.Errorf("expected invalid args error")
	}
	// nil recaller is unavailable, not a panic
	res, err = execRecall(t, tool.Recall{}, map[string]any{"query": "天气"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Errorf("nil recaller res = %+v err=%v", res, err)
	}
}

func TestRecallForwardsAttributionAndFormats(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	fake := &fakeRecaller{res: memory.Result{
		Mode: memory.ModeKeyword,
		Hits: []memory.Hit{{Chunk: memory.Chunk{ID: 1, Text: "喜欢草莓蛋糕", CreatedAt: at}, Sources: []string{memory.SourceKeyword}}},
	}}
	impl := tool.Recall{Recaller: fake}
	res, err := execRecall(t, impl, map[string]any{"query": "  草莓蛋糕  ", "top_k": 3})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.IsError || !strings.Contains(res.Text, "草莓蛋糕") || !strings.Contains(res.Text, "关键词") {
		t.Errorf("res = %+v", res)
	}
	want := memory.Query{ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Text: "草莓蛋糕", TopK: 3}
	if fake.calls != 1 || fake.q != want {
		t.Errorf("query = %+v, calls=%d, want %+v", fake.q, fake.calls, want)
	}
}

func TestRecallResultFlagsAndErrors(t *testing.T) {
	fake := &fakeRecaller{}
	impl := tool.Recall{Recaller: fake}

	// empty result is not a tool error, just a friendly message
	res, err := execRecall(t, impl, map[string]any{"query": "天气"})
	if err != nil || res.IsError || !strings.Contains(res.Text, "没有找到") {
		t.Errorf("empty res = %+v err=%v", res, err)
	}
	// disabled / no peer surface as tool errors with friendly text
	for _, r := range []memory.Result{{Disabled: true}, {NoPeer: true}, {NoTerms: true}} {
		fake.res = r
		res, err := execRecall(t, impl, map[string]any{"query": "天气"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if r.Disabled || r.NoPeer {
			if !res.IsError {
				t.Errorf("result %+v should be IsError", r)
			}
		} else if res.IsError {
			t.Errorf("NoTerms should not be an error: %+v", res)
		}
	}
	// recaller error is masked, never leaks storage details
	fake.err = errors.New("sqlite: database is locked on /secret/path")
	res, err = execRecall(t, impl, map[string]any{"query": "天气"})
	if err != nil || !res.IsError {
		t.Fatalf("error res = %+v err=%v", res, err)
	}
	if strings.Contains(res.Text, "sqlite") || strings.Contains(res.Text, "secret") {
		t.Errorf("internal error leaked to model: %q", res.Text)
	}
}

func TestRecallRegistryGating(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(tool.Recall{Recaller: &fakeRecaller{}})
	// member can see and run recall in both scopes
	for _, scope := range []channel.Scope{channel.ScopeC2C, channel.ScopeGroup} {
		found := false
		for _, tl := range reg.ForTier(auth.TierMember, scope) {
			if tl.Name() == "recall" {
				found = true
			}
		}
		if !found {
			t.Errorf("recall not visible for %s", scope)
		}
	}
	if _, err := reg.Execute(context.Background(), "recall", tool.Call{Tier: auth.TierStranger, Scope: channel.ScopeC2C, Args: json.RawMessage(`{"query":"天气"}`)}); !errors.Is(err, tool.ErrPermission) {
		t.Errorf("guest permission err = %v", err)
	}
}
