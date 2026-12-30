package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/interaction"
	"peanuts/internal/tool"
)

type fakeApprover struct {
	calls   int
	req     interaction.ApprovalRequest
	outcome interaction.ApprovalOutcome
	err     error
}

func (f *fakeApprover) Approve(_ context.Context, req interaction.ApprovalRequest) (interaction.ApprovalOutcome, error) {
	f.calls++
	f.req = req
	return f.outcome, f.err
}

func execApproval(t *testing.T, impl tool.Approval, args any) (tool.Result, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return impl.Execute(context.Background(), tool.Call{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", SenderID: "u1",
		Tier: auth.TierOwner, Args: raw,
	})
}

func TestApprovalMetadata(t *testing.T) {
	var impl tool.Approval
	if impl.Name() != "approval" || impl.MinTier() != auth.TierOwner {
		t.Fatalf("name=%q tier=%v", impl.Name(), impl.MinTier())
	}
	if scopes := impl.Scopes(); len(scopes) != 1 || scopes[0] != "both" {
		t.Fatalf("scopes = %v", scopes)
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	if err := json.Unmarshal(impl.Schema(), &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	for _, key := range []string{"tool", "command", "reason"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Fatalf("schema missing %s: %+v", key, schema)
		}
	}
	if len(schema.Required) != 1 || schema.Required[0] != "tool" {
		t.Fatalf("required = %v", schema.Required)
	}
}

func TestApprovalRegistryOwnerOnly(t *testing.T) {
	approver := &fakeApprover{outcome: interaction.ApprovalAllowed}
	reg := tool.NewRegistry()
	reg.Register(tool.Approval{Approver: approver})
	if got := reg.ForTier(auth.TierMember, channel.ScopeC2C); len(got) != 0 {
		t.Fatalf("member tools = %v, want none", got)
	}
	if got := reg.ForTier(auth.TierOwner, channel.ScopeGroup); len(got) != 1 || got[0].Name() != "approval" {
		t.Fatalf("owner tools = %v", got)
	}
	if _, err := reg.Execute(context.Background(), "approval", tool.Call{
		Tier: auth.TierMember, Scope: channel.ScopeC2C, Args: json.RawMessage(`{"tool":"shell"}`),
	}); !errors.Is(err, tool.ErrPermission) {
		t.Fatalf("member err = %v, want ErrPermission", err)
	}
}

func TestApprovalValidationAndNilApprover(t *testing.T) {
	approver := &fakeApprover{outcome: interaction.ApprovalAllowed}
	res, err := execApproval(t, tool.Approval{Approver: approver}, map[string]any{"tool": "  "})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "tool") {
		t.Fatalf("empty tool result = %+v err=%v", res, err)
	}
	if approver.calls != 0 {
		t.Fatalf("approver called %d times on empty tool", approver.calls)
	}
	res, err = execApproval(t, tool.Approval{}, map[string]any{"tool": "shell"})
	if err != nil || !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Fatalf("nil approver result = %+v err=%v", res, err)
	}
	_, err = (tool.Approval{Approver: approver}).Execute(context.Background(), tool.Call{Args: json.RawMessage(`{bad`)})
	if err == nil {
		t.Fatal("invalid JSON should return error")
	}
}

func TestApprovalSuccessMappingAndRequest(t *testing.T) {
	approver := &fakeApprover{outcome: interaction.ApprovalAllowed}
	res, err := execApproval(t, tool.Approval{Approver: approver}, map[string]any{
		"tool": " shell ", "command": " rm -rf /tmp/x ", "reason": " 清理 ",
	})
	if err != nil || res.IsError || !strings.Contains(res.Text, "允许") {
		t.Fatalf("result = %+v err=%v", res, err)
	}
	if approver.calls != 1 {
		t.Fatalf("approver calls = %d, want 1", approver.calls)
	}
	req := approver.req
	if req.ChannelID != "qq-main" || req.Scope != channel.ScopeC2C || req.PeerID != "u1" || req.SenderID != "u1" {
		t.Fatalf("request context = %+v", req)
	}
	if req.Tool != "shell" || req.Command != "rm -rf /tmp/x" || req.Reason != "清理" {
		t.Fatalf("request fields = %+v", req)
	}
}

func TestApprovalOutcomeMapping(t *testing.T) {
	cases := []struct {
		outcome interaction.ApprovalOutcome
		isError bool
		want    string
	}{
		{interaction.ApprovalAllowed, false, "允许"},
		{interaction.ApprovalRejected, true, "拒绝"},
		{interaction.ApprovalTimeout, true, "超时"},
		{interaction.ApprovalCancelled, true, "取消"},
		{interaction.ApprovalUnavailable, true, "不支持"},
		{interaction.ApprovalOutcome("weird"), true, "异常"},
	}
	for _, tc := range cases {
		t.Run(string(tc.outcome), func(t *testing.T) {
			res, err := execApproval(t, tool.Approval{Approver: &fakeApprover{outcome: tc.outcome}}, map[string]any{"tool": "shell"})
			if err != nil || res.IsError != tc.isError || !strings.Contains(res.Text, tc.want) {
				t.Fatalf("result = %+v err=%v, want isError=%v containing %q", res, err, tc.isError, tc.want)
			}
		})
	}
}

func TestApprovalErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"cancelled", context.Canceled, "取消"},
		{"deadline", context.DeadlineExceeded, "取消"},
		{"internal", errors.New("secret detail"), "失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := execApproval(t, tool.Approval{Approver: &fakeApprover{err: tc.err}}, map[string]any{"tool": "shell"})
			if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) {
				t.Fatalf("result = %+v err=%v, want IsError containing %q", res, err, tc.want)
			}
			if strings.Contains(res.Text, "secret") {
				t.Fatalf("internal error leaked: %q", res.Text)
			}
		})
	}
}
