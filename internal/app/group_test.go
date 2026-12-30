package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"peanuts/internal/channel"
)

// fakeAdapter implements the optional channel.GroupManager capability so app
// tests can exercise the group tools end to end.
func (f *fakeAdapter) GroupInfo(_ context.Context, groupID string) (channel.GroupInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groupInfoCalls++
	f.lastGroupID = groupID
	return f.groupInfo, f.groupErr
}

func (f *fakeAdapter) GroupBotState(_ context.Context, groupID string) (channel.GroupBotState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groupBotCalls++
	f.lastGroupID = groupID
	return f.groupBot, f.groupErr
}

func (f *fakeAdapter) GroupMembers(_ context.Context, groupID, cursor string) (channel.GroupMemberPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groupMemberHits++
	f.lastGroupID = groupID
	return f.groupMemberPage, f.groupErr
}

func (f *fakeAdapter) GroupMember(_ context.Context, groupID, memberID string) (channel.GroupMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groupMemberHits++
	f.lastGroupID = groupID
	return channel.GroupMember{MemberOpenID: memberID, Username: "成员", MemberRole: "member"}, f.groupErr
}

func (f *fakeAdapter) GroupRestrictState(_ context.Context, groupID string) (channel.GroupRestrictState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restrictCalls++
	f.lastGroupID = groupID
	return f.restrictState, f.groupErr
}

func (f *fakeAdapter) SetGroupMembersMute(_ context.Context, groupID string, ops []channel.GroupMuteOp) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setMuteCalls++
	f.lastGroupID = groupID
	f.muteOps = append([]channel.GroupMuteOp(nil), ops...)
	return f.groupErr
}

func (f *fakeAdapter) RecallGroupMessage(_ context.Context, groupID, messageID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recallCalls++
	f.lastGroupID = groupID
	f.recallIDs = append(f.recallIDs, messageID)
	return f.groupErr
}

func (f *fakeAdapter) GroupBlacklist(_ context.Context, groupID, cursor string, limit int) (channel.GroupBlacklistPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastGroupID = groupID
	return channel.GroupBlacklistPage{}, f.groupErr
}

func (f *fakeAdapter) UpdateGroupBlacklist(_ context.Context, groupID, op string, memberIDs []string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastGroupID = groupID
	return nil, f.groupErr
}

func (f *fakeAdapter) groupCounts() (info, bot, restrict, mute, recall int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.groupInfoCalls, f.groupBotCalls, f.restrictCalls, f.setMuteCalls, f.recallCalls
}

func TestGroupInfoToolEndToEnd(t *testing.T) {
	env := newTestEnv(t, nil)
	env.adapter.mu.Lock()
	env.adapter.groupInfo = channel.GroupInfo{
		GroupOpenID: "g1", GroupName: "测试群", GroupMemberNum: 5, OwnerOpenID: "owner-1",
	}
	env.adapter.groupBot = channel.GroupBotState{
		MemberOpenID: "bot-1", MemberRole: "admin", AllowProactiveMsg: true, RecvMsgSetting: "all",
		AdminPermissions: []channel.GroupBotPermission{{Permission: "recall_others_message", GroupAuthorized: true}},
	}
	env.adapter.mu.Unlock()

	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		if strings.Contains(lastUserText(call.Messages), "看看群信息") {
			return fakeToolCall{Name: "group_info", Args: `{}`}, true
		}
		return fakeToolCall{}, false
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- groupEvent("e1", "g1", "u1", "member-u1", "看看群信息", true, "m1")
	reply := waitOutbound(t, env.adapter)
	if reply.Text != "回复:看看群信息" || reply.Scope != channel.ScopeGroup || reply.PeerID != "g1" {
		t.Fatalf("final reply = %+v", reply)
	}

	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d, want 2", len(calls))
	}
	tools := string(calls[0].Tools)
	if !strings.Contains(tools, `"group_info"`) || !strings.Contains(tools, `"group_member"`) {
		t.Fatalf("member group tools missing: %s", tools)
	}
	if strings.Contains(tools, `"group_admin"`) {
		t.Fatalf("member must not see group_admin: %s", tools)
	}
	tmsgs := toolMessages(calls[1])
	if len(tmsgs) != 1 || !strings.Contains(tmsgs[0], "群名称：测试群") || !strings.Contains(tmsgs[0], "身份角色：管理员") ||
		!strings.Contains(tmsgs[0], "撤回他人消息（已授权）") || !strings.Contains(tmsgs[0], "成员数：5") {
		t.Fatalf("group_info tool messages = %v", tmsgs)
	}
	infoCalls, botCalls, _, _, _ := env.adapter.groupCounts()
	if infoCalls != 1 || botCalls != 1 {
		t.Fatalf("adapter group calls = info:%d bot:%d", infoCalls, botCalls)
	}
	env.adapter.mu.Lock()
	gotGroup := env.adapter.lastGroupID
	env.adapter.mu.Unlock()
	if gotGroup != "g1" {
		t.Fatalf("group id passed to adapter = %q", gotGroup)
	}
}

func TestGroupAdminApprovalEndToEnd(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return withInteractionToolsConfig(baseConfigYAML(u))
	})
	env.adapter.mu.Lock()
	env.adapter.restrictState = channel.GroupRestrictState{
		Members: []channel.GroupMutedMember{{MemberOpenID: "m1"}},
	}
	env.adapter.mu.Unlock()

	args, err := json.Marshal(map[string]any{
		"action": "mute", "member_ids": []string{"m1", "m2"}, "duration_minutes": 10, "reason": "刷屏",
	})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "group_admin", Args: string(args)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- groupEvent("e1", "g1", "owner-1", "主人", "禁言他们", true, "m1")
	card := waitOutbound(t, env.adapter)
	if card.Kind != channel.OutKindMarkdown || card.Keyboard == nil || card.Scope != channel.ScopeGroup || card.PeerID != "g1" {
		t.Fatalf("approval card = %+v", card)
	}
	for _, want := range []string{"执行审批", "group_admin", "禁言成员：m1、m2", "10 分钟", "刷屏"} {
		if !strings.Contains(card.Text, want) {
			t.Errorf("approval card missing %q: %q", want, card.Text)
		}
	}
	btns := card.Keyboard.Content.Rows[0].Buttons
	if len(btns) != 2 || !strings.Contains(btns[0].Action.Data, `"d":"allow"`) || !strings.Contains(btns[1].Action.Data, `"d":"deny"`) {
		t.Fatalf("approval buttons = %+v", btns)
	}
	allowData := btns[0].Action.Data

	calls := env.llm.callsCopy()
	if len(calls) != 1 {
		t.Fatalf("llm calls before approval = %d", len(calls))
	}
	tools := string(calls[0].Tools)
	for _, name := range []string{"group_admin", "group_info", "group_member", "approval"} {
		if !strings.Contains(tools, `"`+name+`"`) {
			t.Fatalf("owner group tools missing %q: %s", name, tools)
		}
	}
	_, _, _, muteCalls, recallCalls := env.adapter.groupCounts()
	if muteCalls != 0 || recallCalls != 0 {
		t.Fatalf("writes before approval: mute=%d recall=%d", muteCalls, recallCalls)
	}

	// Non-owner clicks are ignored and perform no writes.
	env.adapter.events <- appInteractionEvent("int-non-owner", "group", "g1", "member-2", allowData)
	expectNoOutbound(t, env.adapter, 150*time.Millisecond)
	if _, _, _, muteCalls, _ = env.adapter.groupCounts(); muteCalls != 0 {
		t.Fatalf("non-owner click performed writes: %d", muteCalls)
	}

	// Owner allow resumes the turn after the write succeeds.
	env.adapter.events <- appInteractionEvent("int-allow", "group", "g1", "owner-1", allowData)
	reply := waitOutbound(t, env.adapter)
	if reply.Scope != channel.ScopeGroup || reply.PeerID != "g1" || reply.Text != "回复:禁言他们" {
		t.Fatalf("final reply = %+v", reply)
	}
	calls = env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls after approval = %d, want 2", len(calls))
	}
	tmsgs := toolMessages(calls[1])
	if len(tmsgs) != 1 || !strings.Contains(tmsgs[0], "已禁言 2 名成员") {
		t.Fatalf("tool messages = %v", tmsgs)
	}

	_, _, restrictCalls, muteCalls, _ := env.adapter.groupCounts()
	if restrictCalls != 1 || muteCalls != 1 {
		t.Fatalf("adapter calls restrict=%d mute=%d", restrictCalls, muteCalls)
	}
	env.adapter.mu.Lock()
	ops := append([]channel.GroupMuteOp(nil), env.adapter.muteOps...)
	env.adapter.mu.Unlock()
	if len(ops) != 2 || ops[0].Op != "update" || ops[0].MemberOpenID != "m1" || ops[1].Op != "add" || ops[1].MemberOpenID != "m2" {
		t.Fatalf("mute ops = %+v", ops)
	}
	for _, op := range ops {
		if _, err := time.Parse(time.RFC3339, op.MuteExpireAt); err != nil {
			t.Fatalf("mute expire %q is not RFC3339: %v", op.MuteExpireAt, err)
		}
	}
}

func TestGroupAdminRecallDeniedEndToEnd(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		return withInteractionToolsConfig(baseConfigYAML(u))
	})
	args, err := json.Marshal(map[string]any{"action": "recall", "message_id": "current", "reason": "违规"})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "group_admin", Args: string(args)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- groupEvent("e1", "g1", "owner-1", "主人", "撤回这条", true, "m-del")
	card := waitOutbound(t, env.adapter)
	if card.Keyboard == nil || !strings.Contains(card.Text, "撤回当前触发消息") || !strings.Contains(card.Text, "m-del") || !strings.Contains(card.Text, "违规") {
		t.Fatalf("recall approval card = %+v", card)
	}
	_, _, _, _, recallCalls := env.adapter.groupCounts()
	if recallCalls != 0 {
		t.Fatalf("recall executed before approval: %d", recallCalls)
	}

	denyData := card.Keyboard.Content.Rows[0].Buttons[1].Action.Data
	env.adapter.events <- appInteractionEvent("int-deny", "group", "g1", "owner-1", denyData)
	reply := waitOutbound(t, env.adapter)
	if reply.Text != "回复:撤回这条" {
		t.Fatalf("final reply = %+v", reply)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d, want 2", len(calls))
	}
	tmsgs := toolMessages(calls[1])
	if len(tmsgs) != 1 || !strings.Contains(tmsgs[0], "拒绝") || !strings.Contains(tmsgs[0], "未执行任何操作") {
		t.Fatalf("tool messages = %v", tmsgs)
	}
	_, _, _, _, recallCalls = env.adapter.groupCounts()
	if recallCalls != 0 {
		t.Fatalf("denied recall was executed: %d", recallCalls)
	}
}

func TestGroupToolsHiddenInC2C(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "你好", "m1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:你好" {
		t.Fatalf("member reply = %+v", out)
	}
	env.adapter.events <- c2cEvent("e2", "owner-1", "owner-1", "主人", "我是主人", "m2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:我是主人" {
		t.Fatalf("owner reply = %+v", out)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 2 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	for i, c := range calls {
		tools := string(c.Tools)
		for _, name := range []string{"group_info", "group_member", "group_admin"} {
			if strings.Contains(tools, `"`+name+`"`) {
				t.Errorf("c2c call %d exposed group tool %q: %s", i, name, tools)
			}
		}
	}
}

type noGroupAdapter struct{ channel.Adapter }

func TestGroupServiceUnavailable(t *testing.T) {
	svc := groupService{a: &App{}}
	if _, err := svc.GroupInfo(context.Background(), "missing", "g1"); err == nil || !strings.Contains(err.Error(), "未启用") {
		t.Fatalf("missing channel err = %v", err)
	}
	a := &App{channels: []*channelRuntime{{id: "plain", adapter: noGroupAdapter{Adapter: newFakeAdapter("plain")}}}}
	svc = groupService{a: a}
	if _, err := svc.GroupInfo(context.Background(), "plain", "g1"); err == nil || !strings.Contains(err.Error(), "不支持群信息与群管理") {
		t.Fatalf("unsupported adapter err = %v", err)
	}
	if fail, err := svc.UpdateGroupBlacklist(context.Background(), "plain", "g1", "add", []string{"m1"}); err == nil || fail != nil {
		t.Fatalf("unsupported adapter blacklist = %v, %v", fail, err)
	}
}
