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

type fakeFactSearcher struct {
	enabled bool
	calls   int
	q       memory.Query
	facts   []memory.Fact
	err     error
}

func (f *fakeFactSearcher) Enabled() bool { return f.enabled }

func (f *fakeFactSearcher) SearchFacts(_ context.Context, q memory.Query) ([]memory.Fact, error) {
	f.calls++
	f.q = q
	return f.facts, f.err
}

func TestMemorySearchMetadata(t *testing.T) {
	var impl tool.MemorySearch
	if impl.Name() != "memory_search" || impl.MinTier() != auth.TierOwner {
		t.Fatalf("name=%q tier=%v", impl.Name(), impl.MinTier())
	}
	if scopes := impl.Scopes(); len(scopes) != 1 || scopes[0] != "both" {
		t.Fatalf("scopes = %v", impl.Scopes())
	}
	if desc := impl.Description(); !strings.Contains(desc, "memory_note") || !strings.Contains(desc, "不要编造") {
		t.Errorf("description = %q", desc)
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

func TestMemorySearchValidation(t *testing.T) {
	fake := &fakeFactSearcher{enabled: true}
	impl := tool.MemorySearch{Searcher: fake}
	call := memoryToolCall()

	for _, args := range []map[string]any{
		{},
		{"query": ""},
		{"query": "   "},
	} {
		res, err := execMemoryTool(t, impl, call, args)
		if err != nil || !res.IsError || !strings.Contains(res.Text, "query") {
			t.Errorf("args %v res=%+v err=%v", args, res, err)
		}
	}
	res, err := execMemoryTool(t, impl, call, map[string]any{"query": strings.Repeat("长", 201)})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "200") {
		t.Errorf("long query res=%+v err=%v", res, err)
	}
	for _, k := range []int{-1, 51} {
		res, err := execMemoryTool(t, impl, call, map[string]any{"query": "草莓", "top_k": k})
		if err != nil || !res.IsError || !strings.Contains(res.Text, "top_k") {
			t.Errorf("top_k %d res=%+v err=%v", k, res, err)
		}
	}
	if fake.calls != 0 {
		t.Errorf("validation failures reached searcher: %d", fake.calls)
	}

	if _, err := impl.Execute(context.Background(), tool.Call{Args: json.RawMessage(`{`)}); err == nil {
		t.Error("expected invalid args error")
	}
	res, err = execMemoryTool(t, tool.MemorySearch{}, call, map[string]any{"query": "草莓"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Errorf("nil searcher res=%+v err=%v", res, err)
	}
	res, err = execMemoryTool(t, tool.MemorySearch{Searcher: &fakeFactSearcher{enabled: false}}, call, map[string]any{"query": "草莓"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "未开启") {
		t.Errorf("disabled searcher res=%+v err=%v", res, err)
	}
	noPeer := call
	noPeer.ChannelID = ""
	res, err = execMemoryTool(t, impl, noPeer, map[string]any{"query": "草莓"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "归属") {
		t.Errorf("missing attribution res=%+v err=%v", res, err)
	}
	if fake.calls != 0 {
		t.Errorf("missing attribution reached searcher: %d", fake.calls)
	}
	errFake := &fakeFactSearcher{enabled: true, err: errors.New("boom")}
	res, err = execMemoryTool(t, tool.MemorySearch{Searcher: errFake}, call, map[string]any{"query": "草莓"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "失败") {
		t.Errorf("store error res=%+v err=%v", res, err)
	}
	disabledFake := &fakeFactSearcher{enabled: true, err: memory.ErrDisabled}
	res, err = execMemoryTool(t, tool.MemorySearch{Searcher: disabledFake}, call, map[string]any{"query": "草莓"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "未开启") {
		t.Errorf("race disabled res=%+v err=%v", res, err)
	}
}

func TestMemorySearchForwardsQueryAndFormats(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC)
	fake := &fakeFactSearcher{enabled: true, facts: []memory.Fact{
		{ID: 1, Statement: "用户对草莓过敏", CreatedAt: at},
		{ID: 2, Statement: "用户喜欢草莓蛋糕", CreatedAt: at},
	}}
	impl := tool.MemorySearch{Searcher: fake}
	call := memoryToolCall()
	res, err := execMemoryTool(t, impl, call, map[string]any{"query": "  草莓  ", "top_k": 3})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.IsError || !strings.Contains(res.Text, "用户对草莓过敏") || !strings.Contains(res.Text, "草莓蛋糕") || !strings.Contains(res.Text, "2026-03-04") {
		t.Errorf("res = %+v", res)
	}
	if fake.calls != 1 || fake.q.ChannelID != "qq-main" || fake.q.Scope != channel.ScopeC2C || fake.q.PeerID != "owner-1" || fake.q.Text != "草莓" || fake.q.TopK != 3 {
		t.Errorf("query = %+v calls=%d", fake.q, fake.calls)
	}

	empty := &fakeFactSearcher{enabled: true}
	res, err = execMemoryTool(t, tool.MemorySearch{Searcher: empty}, call, map[string]any{"query": "不存在"})
	if err != nil || res.IsError || !strings.Contains(res.Text, "没有找到") || !strings.Contains(res.Text, "不要编造") {
		t.Errorf("not found res=%+v err=%v", res, err)
	}
}
