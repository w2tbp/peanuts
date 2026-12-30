package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/memory"
	"peanuts/internal/tool"
)

type fakeFactNoter struct {
	enabled bool
	calls   int
	fact    memory.Fact
	id      int64
	err     error
}

func (f *fakeFactNoter) Enabled() bool { return f.enabled }

func (f *fakeFactNoter) AddFact(_ context.Context, fact memory.Fact) (int64, error) {
	f.calls++
	f.fact = fact
	return f.id, f.err
}

func execMemoryTool(t *testing.T, impl tool.Tool, call tool.Call, args any) (tool.Result, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	call.Args = raw
	return impl.Execute(context.Background(), call)
}

func memoryToolCall() tool.Call {
	return tool.Call{
		SessionID: "s1", ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "owner-1", SenderID: "owner-1",
		Tier: auth.TierOwner,
	}
}

func TestMemoryNoteMetadata(t *testing.T) {
	var impl tool.MemoryNote
	if impl.Name() != "memory_note" || impl.MinTier() != auth.TierOwner {
		t.Fatalf("name=%q tier=%v", impl.Name(), impl.MinTier())
	}
	if scopes := impl.Scopes(); len(scopes) != 1 || scopes[0] != "both" {
		t.Fatalf("scopes = %v", impl.Scopes())
	}
	desc := impl.Description()
	if !strings.Contains(desc, "不要编造") || !strings.Contains(desc, "memory_search") || !strings.Contains(desc, "500") {
		t.Errorf("description = %q", desc)
	}
	var schema struct {
		Properties map[string]struct {
			Type    string   `json:"type"`
			Minimum *float64 `json:"minimum"`
			Maximum *float64 `json:"maximum"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(impl.Schema(), &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	for _, key := range []string{"content", "subject", "predicate", "object", "importance"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("schema missing %q: %+v", key, schema)
		}
	}
	if schema.Properties["content"].Type != "string" {
		t.Errorf("content type = %+v", schema.Properties["content"])
	}
	imp := schema.Properties["importance"]
	if imp.Minimum == nil || *imp.Minimum != 0 || imp.Maximum == nil || *imp.Maximum != 1 {
		t.Errorf("importance schema = %+v", imp)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "content" {
		t.Fatalf("required = %v", schema.Required)
	}
}

func TestMemoryNoteValidation(t *testing.T) {
	fake := &fakeFactNoter{enabled: true, id: 7}
	impl := tool.MemoryNote{Noter: fake}
	call := memoryToolCall()

	for _, args := range []map[string]any{
		{},
		{"content": ""},
		{"content": "   "},
	} {
		res, err := execMemoryTool(t, impl, call, args)
		if err != nil || !res.IsError || !strings.Contains(res.Text, "content") {
			t.Errorf("args %v res=%+v err=%v", args, res, err)
		}
	}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"content": strings.Repeat("长", memory.MaxFactStatementRunes+1)}, "500"},
		{map[string]any{"content": "x", "subject": strings.Repeat("长", memory.MaxFactFieldRunes+1)}, "subject"},
		{map[string]any{"content": "x", "predicate": strings.Repeat("长", memory.MaxFactFieldRunes+1)}, "predicate"},
		{map[string]any{"content": "x", "object": strings.Repeat("长", memory.MaxFactFieldRunes+1)}, "object"},
		{map[string]any{"content": "x", "importance": -0.1}, "importance"},
		{map[string]any{"content": "x", "importance": 1.1}, "importance"},
	} {
		res, err := execMemoryTool(t, impl, call, tc.args)
		if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) {
			t.Errorf("args %v res=%+v err=%v", tc.args, res, err)
		}
	}
	if fake.calls != 0 {
		t.Errorf("validation failures reached noter: %d", fake.calls)
	}

	if _, err := impl.Execute(context.Background(), tool.Call{Args: json.RawMessage(`{`)}); err == nil {
		t.Error("expected invalid args error")
	}
	res, err := execMemoryTool(t, tool.MemoryNote{}, call, map[string]any{"content": "x"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Errorf("nil noter res=%+v err=%v", res, err)
	}
	res, err = execMemoryTool(t, tool.MemoryNote{Noter: &fakeFactNoter{enabled: false}}, call, map[string]any{"content": "x"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "未开启") {
		t.Errorf("disabled noter res=%+v err=%v", res, err)
	}

	noPeer := call
	noPeer.PeerID = ""
	res, err = execMemoryTool(t, impl, noPeer, map[string]any{"content": "x"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "归属") {
		t.Errorf("missing attribution res=%+v err=%v", res, err)
	}
	if fake.calls != 0 {
		t.Errorf("missing attribution reached noter: %d", fake.calls)
	}

	errFake := &fakeFactNoter{enabled: true, err: errors.New("disk full")}
	res, err = execMemoryTool(t, tool.MemoryNote{Noter: errFake}, call, map[string]any{"content": "x"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "失败") {
		t.Errorf("store error res=%+v err=%v", res, err)
	}
	disabledFake := &fakeFactNoter{enabled: true, err: memory.ErrDisabled}
	res, err = execMemoryTool(t, tool.MemoryNote{Noter: disabledFake}, call, map[string]any{"content": "x"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "未开启") {
		t.Errorf("race disabled res=%+v err=%v", res, err)
	}
}

func TestMemoryNoteForwardsFact(t *testing.T) {
	fake := &fakeFactNoter{enabled: true, id: 7}
	impl := tool.MemoryNote{Noter: fake}
	call := memoryToolCall()
	res, err := execMemoryTool(t, impl, call, map[string]any{
		"content": "  我喜欢吃草莓蛋糕  ", "subject": " 用户 ", "predicate": " 喜欢 ", "object": " 草莓蛋糕 ",
		"importance": 0.9,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.IsError || !strings.Contains(res.Text, "已记住") || !strings.Contains(res.Text, "#7") || !strings.Contains(res.Text, "我喜欢吃草莓蛋糕") {
		t.Errorf("res = %+v", res)
	}
	if fake.calls != 1 {
		t.Fatalf("calls = %d", fake.calls)
	}
	got := fake.fact
	if got.ChannelID != "qq-main" || got.Scope != channel.ScopeC2C || got.PeerID != "owner-1" {
		t.Errorf("attribution = %+v", got)
	}
	if got.Statement != "我喜欢吃草莓蛋糕" || got.Subject != "用户" || got.Predicate != "喜欢" || got.Object != "草莓蛋糕" {
		t.Errorf("fields = %+v", got)
	}
	if got.Confidence != memory.DefaultFactConfidence || got.Importance != 0.9 || got.Status != memory.StatusActive {
		t.Errorf("defaults = %+v", got)
	}

	// Omitted importance defaults to 0.5.
	if _, err := execMemoryTool(t, impl, call, map[string]any{"content": "默认重要度"}); err != nil {
		t.Fatalf("Execute default: %v", err)
	}
	if fake.fact.Importance != memory.DefaultFactImportance {
		t.Errorf("default importance = %v", fake.fact.Importance)
	}
}
