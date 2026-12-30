package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/interaction"
	"peanuts/internal/tool"
)

type testAPIError struct {
	code int
	msg  string
}

func (e *testAPIError) Error() string {
	return fmt.Sprintf("qq api: code %d: %s", e.code, e.msg)
}

func (e *testAPIError) ErrorCode() int { return e.code }

type fakeGroupService struct {
	info    channel.GroupInfo
	infoErr error
	bot     channel.GroupBotState
	botErr  error

	page    channel.GroupMemberPage
	pageErr error
	member  channel.GroupMember
	memErr  error

	restrict    channel.GroupRestrictState
	restrictErr error
	setMuteErr  error
	recallErr   error

	blacklistPage channel.GroupBlacklistPage
	blacklistErr  error
	updateFail    []string
	updateErr     error

	channelID string
	groupID   string
	memberID  string
	cursor    string

	lastMuteOps      []channel.GroupMuteOp
	lastRecallID     string
	lastBlacklistOp  string
	lastBlacklistIDs []string
	blacklistCursor  string
	blacklistLimit   int

	infoCalls      int
	botCalls       int
	membersCalls   int
	memberCalls    int
	restrictCalls  int
	setMuteCalls   int
	recallCalls    int
	blacklistCalls int
	updateCalls    int
}

func (f *fakeGroupService) GroupInfo(_ context.Context, channelID, groupID string) (channel.GroupInfo, error) {
	f.channelID, f.groupID = channelID, groupID
	f.infoCalls++
	return f.info, f.infoErr
}

func (f *fakeGroupService) GroupBotState(_ context.Context, channelID, groupID string) (channel.GroupBotState, error) {
	f.channelID, f.groupID = channelID, groupID
	f.botCalls++
	return f.bot, f.botErr
}

func (f *fakeGroupService) GroupMembers(_ context.Context, channelID, groupID, cursor string) (channel.GroupMemberPage, error) {
	f.channelID, f.groupID, f.cursor = channelID, groupID, cursor
	f.membersCalls++
	return f.page, f.pageErr
}

func (f *fakeGroupService) GroupMember(_ context.Context, channelID, groupID, memberID string) (channel.GroupMember, error) {
	f.channelID, f.groupID, f.memberID = channelID, groupID, memberID
	f.memberCalls++
	return f.member, f.memErr
}

func (f *fakeGroupService) GroupRestrictState(_ context.Context, channelID, groupID string) (channel.GroupRestrictState, error) {
	f.channelID, f.groupID = channelID, groupID
	f.restrictCalls++
	return f.restrict, f.restrictErr
}

func (f *fakeGroupService) SetGroupMembersMute(_ context.Context, channelID, groupID string, ops []channel.GroupMuteOp) error {
	f.channelID, f.groupID = channelID, groupID
	f.setMuteCalls++
	f.lastMuteOps = append([]channel.GroupMuteOp(nil), ops...)
	return f.setMuteErr
}

func (f *fakeGroupService) RecallGroupMessage(_ context.Context, channelID, groupID, messageID string) error {
	f.channelID, f.groupID = channelID, groupID
	f.recallCalls++
	f.lastRecallID = messageID
	return f.recallErr
}

func (f *fakeGroupService) GroupBlacklist(_ context.Context, channelID, groupID, cursor string, limit int) (channel.GroupBlacklistPage, error) {
	f.channelID, f.groupID = channelID, groupID
	f.blacklistCalls++
	f.blacklistCursor, f.blacklistLimit = cursor, limit
	return f.blacklistPage, f.blacklistErr
}

func (f *fakeGroupService) UpdateGroupBlacklist(_ context.Context, channelID, groupID, op string, memberIDs []string) ([]string, error) {
	f.channelID, f.groupID = channelID, groupID
	f.updateCalls++
	f.lastBlacklistOp = op
	f.lastBlacklistIDs = append([]string(nil), memberIDs...)
	return f.updateFail, f.updateErr
}

func (f *fakeGroupService) writes() int {
	return f.restrictCalls + f.setMuteCalls + f.recallCalls + f.updateCalls
}

func execGroupTool(t *testing.T, impl tool.Tool, args any, call tool.Call) (tool.Result, error) {
	t.Helper()
	if args == nil {
		if len(call.Args) == 0 {
			call.Args = json.RawMessage(`{}`)
		}
	} else {
		b, err := json.Marshal(args)
		if err != nil {
			t.Fatalf("marshal args: %v", err)
		}
		call.Args = b
	}
	if call.Tier == 0 {
		call.Tier = impl.MinTier()
	}
	if call.ChannelID == "" {
		call.ChannelID = "qq-main"
	}
	if call.Scope == "" {
		call.Scope = channel.ScopeGroup
	}
	if call.PeerID == "" {
		call.PeerID = "g1"
	}
	if call.SenderID == "" {
		call.SenderID = "owner-1"
	}
	return impl.Execute(context.Background(), call)
}

func groupCall() tool.Call {
	return tool.Call{
		ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1",
		SenderID: "owner-1", Tier: auth.TierOwner, MsgID: "msg-trigger",
	}
}

func TestGroupToolsVisibilityAndMetadata(t *testing.T) {
	reg := tool.NewRegistry()
	svc := &fakeGroupService{}
	reg.Register(tool.GroupInfo{Service: svc})
	reg.Register(tool.GroupMember{Service: svc})
	reg.Register(tool.GroupAdmin{Service: svc, Approver: &fakeApprover{outcome: interaction.ApprovalAllowed}})

	names := func(ts []tool.Tool) string {
		out := make([]string, 0, len(ts))
		for _, tt := range ts {
			out = append(out, tt.Name())
		}
		return strings.Join(out, ",")
	}
	if got := names(reg.ForTier(auth.TierMember, channel.ScopeGroup)); got != "group_info,group_member" {
		t.Fatalf("member group tools = %q", got)
	}
	if got := names(reg.ForTier(auth.TierOwner, channel.ScopeGroup)); got != "group_admin,group_info,group_member" {
		t.Fatalf("owner group tools = %q", got)
	}
	if got := names(reg.ForTier(auth.TierMember, channel.ScopeC2C)); got != "" {
		t.Fatalf("member c2c tools = %q", got)
	}
	if got := names(reg.ForTier(auth.TierOwner, channel.ScopeC2C)); got != "" {
		t.Fatalf("owner c2c tools = %q", got)
	}

	ctx := context.Background()
	if _, err := reg.Execute(ctx, "group_admin", tool.Call{
		ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1", Tier: auth.TierMember, Args: json.RawMessage(`{}`),
	}); !errors.Is(err, tool.ErrPermission) {
		t.Fatalf("member group_admin err = %v", err)
	}
	if _, err := reg.Execute(ctx, "group_info", tool.Call{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", Tier: auth.TierOwner, Args: json.RawMessage(`{}`),
	}); !errors.Is(err, tool.ErrPermission) {
		t.Fatalf("c2c group_info err = %v", err)
	}

	if (tool.GroupInfo{}).MinTier() != auth.TierMember || (tool.GroupMember{}).MinTier() != auth.TierMember || (tool.GroupAdmin{}).MinTier() != auth.TierOwner {
		t.Fatal("unexpected MinTier")
	}
	for _, impl := range []tool.Tool{tool.GroupInfo{}, tool.GroupMember{}, tool.GroupAdmin{}} {
		if scopes := impl.Scopes(); len(scopes) != 1 || scopes[0] != "group" {
			t.Errorf("%s scopes = %v", impl.Name(), scopes)
		}
		if !json.Valid(impl.Schema()) {
			t.Errorf("%s schema is not valid json: %s", impl.Name(), impl.Schema())
		}
		if impl.Description() == "" {
			t.Errorf("%s description empty", impl.Name())
		}
	}
}

func TestGroupInfoTool(t *testing.T) {
	svc := &fakeGroupService{
		info: channel.GroupInfo{
			GroupOpenID: "g1", GroupName: "测试群", GroupFingerMemo: "一起聊天",
			GroupClassText: "游戏", GroupTags: []string{"技术", "闲聊"}, GroupMemberNum: 42,
			UnionGroupOpenID: "ug1", OwnerOpenID: "owner-1",
		},
		bot: channel.GroupBotState{
			MemberOpenID: "bot-1", JoinedAt: "2026-01-01T10:00:00+08:00", AllowProactiveMsg: true,
			RecvMsgSetting: "mention_and_context", MemberRole: "admin",
			AdminPermissions: []channel.GroupBotPermission{
				{Permission: "recall_others_message", GroupAuthorized: true},
				{Permission: "remove_member", GroupAuthorized: false},
			},
		},
	}
	impl := tool.GroupInfo{Service: svc}
	res, err := execGroupTool(t, impl, nil, groupCall())
	if err != nil || res.IsError {
		t.Fatalf("GroupInfo result = %+v, %v", res, err)
	}
	for _, want := range []string{
		"群名称：测试群", "群 OpenID：g1", "群主 OpenID：owner-1", "成员数：42",
		"群分类：游戏", "群标签：技术、闲聊", "群简介：一起聊天", "关联群 OpenID：ug1",
		"身份角色：管理员", "机器人 OpenID：bot-1", "入群时间：2026-01-01T10:00:00+08:00",
		"主动消息：允许", "接收消息设置：接收 @ 消息及上下文",
		"撤回他人消息（已授权）", "移除成员（未授权）",
	} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("group_info missing %q:\n%s", want, res.Text)
		}
	}
	if svc.channelID != "qq-main" || svc.groupID != "g1" || svc.infoCalls != 1 || svc.botCalls != 1 {
		t.Fatalf("service calls = %+v", svc)
	}

	// Non-group scope is rejected before calling the service.
	bad := groupCall()
	bad.Scope = channel.ScopeC2C
	if res, _ := execGroupTool(t, impl, nil, bad); !res.IsError || !strings.Contains(res.Text, "只能在群聊") {
		t.Fatalf("c2c result = %+v", res)
	}
	if svc.infoCalls != 1 {
		t.Fatalf("c2c call reached service: %+v", svc)
	}

	// Nil service is reported, not panicked.
	if res, _ := execGroupTool(t, tool.GroupInfo{}, nil, groupCall()); !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Fatalf("nil service result = %+v", res)
	}

	// Bot state failure degrades to group info plus a note.
	svc2 := &fakeGroupService{info: svc.info, botErr: &testAPIError{code: 40011028, msg: "bot not in group"}}
	res, err = execGroupTool(t, tool.GroupInfo{Service: svc2}, nil, groupCall())
	if err != nil || res.IsError {
		t.Fatalf("degraded result = %+v, %v", res, err)
	}
	if !strings.Contains(res.Text, "群名称：测试群") || !strings.Contains(res.Text, "机器人状态：暂时无法获取") || !strings.Contains(res.Text, "40011028") {
		t.Fatalf("degraded text = %q", res.Text)
	}
}

func TestGroupInfoToolErrorMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"whitelist", &testAPIError{code: 11253, msg: "no access"}, "内邀白名单"},
		{"not found", &testAPIError{code: 40011028, msg: "no group"}, "机器人不在该群"},
		{"other", errors.New("boom"), "boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &fakeGroupService{infoErr: tc.err}
			res, err := execGroupTool(t, tool.GroupInfo{Service: svc}, nil, groupCall())
			if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) || !strings.Contains(res.Text, "获取群信息失败") {
				t.Fatalf("result = %+v, %v", res, err)
			}
		})
	}
}

func TestGroupMemberTool(t *testing.T) {
	svc := &fakeGroupService{
		member: channel.GroupMember{
			MemberOpenID: "m1", Username: "小明", MemberRole: "owner",
			JoinedAt: "2026-01-01T00:00:00+08:00", UnionOpenID: "u1",
		},
		page: channel.GroupMemberPage{
			Members: []channel.GroupMember{
				{MemberOpenID: "m1", Username: "小明", MemberRole: "owner", JoinedAt: "2026-01-01T00:00:00+08:00"},
				{MemberOpenID: "b1", Username: "peanuts", MemberRole: "admin", Bot: true},
			},
			NextCursor: "cur2",
		},
	}
	impl := tool.GroupMember{Service: svc}

	// Single member lookup.
	res, err := execGroupTool(t, impl, map[string]any{"member_id": "m1"}, groupCall())
	if err != nil || res.IsError {
		t.Fatalf("GroupMember single = %+v, %v", res, err)
	}
	for _, want := range []string{"昵称：小明", "OpenID：m1", "角色：群主", "入群时间：2026-01-01T00:00:00+08:00", "UnionID：u1"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("member text missing %q:\n%s", want, res.Text)
		}
	}
	if svc.memberCalls != 1 || svc.memberID != "m1" || svc.channelID != "qq-main" || svc.groupID != "g1" {
		t.Fatalf("member service calls = %+v", svc)
	}

	// List page.
	res, err = execGroupTool(t, impl, map[string]any{}, groupCall())
	if err != nil || res.IsError {
		t.Fatalf("GroupMember list = %+v, %v", res, err)
	}
	for _, want := range []string{
		"群成员（本页 2 人）：", "1. 小明｜群主｜openid=m1｜入群=2026-01-01T00:00:00+08:00",
		"2. peanuts｜管理员｜openid=b1｜机器人", "下一页游标（cursor）：cur2",
	} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("member list missing %q:\n%s", want, res.Text)
		}
	}
	if svc.membersCalls != 1 || svc.cursor != "" {
		t.Fatalf("list service calls = %+v", svc)
	}

	// Next page passes the cursor.
	svc.page = channel.GroupMemberPage{Members: []channel.GroupMember{{MemberOpenID: "m3", Username: "小红", MemberRole: "member"}}}
	res, err = execGroupTool(t, impl, map[string]any{"cursor": "cur2"}, groupCall())
	if err != nil || res.IsError || !strings.Contains(res.Text, "没有更多成员。") || !strings.Contains(res.Text, "普通成员") {
		t.Fatalf("next page = %+v, %v", res, err)
	}
	if svc.cursor != "cur2" || svc.membersCalls != 2 {
		t.Fatalf("cursor not forwarded: %+v", svc)
	}

	// Empty page.
	svc.page = channel.GroupMemberPage{}
	res, err = execGroupTool(t, impl, map[string]any{}, groupCall())
	if err != nil || res.IsError || !strings.Contains(res.Text, "当前没有可查询的群成员") {
		t.Fatalf("empty page = %+v, %v", res, err)
	}

	// Validation errors never call the service.
	before := svc.memberCalls + svc.membersCalls
	if res, _ := execGroupTool(t, impl, map[string]any{"member_id": "bad id"}, groupCall()); !res.IsError || !strings.Contains(res.Text, "member_id 格式无效") {
		t.Fatalf("bad member_id result = %+v", res)
	}
	if res, _ := execGroupTool(t, impl, map[string]any{"cursor": strings.Repeat("x", 257)}, groupCall()); !res.IsError || !strings.Contains(res.Text, "cursor 过长") {
		t.Fatalf("long cursor result = %+v", res)
	}
	if svc.memberCalls+svc.membersCalls != before {
		t.Fatalf("validation failure reached service: %+v", svc)
	}

	// Scope check.
	bad := groupCall()
	bad.Scope = channel.ScopeC2C
	if res, _ := execGroupTool(t, impl, nil, bad); !res.IsError || !strings.Contains(res.Text, "只能在群聊") {
		t.Fatalf("c2c result = %+v", res)
	}

	// Invalid JSON args return an error.
	call := groupCall()
	call.Args = json.RawMessage(`{bad`)
	if _, err := impl.Execute(context.Background(), call); err == nil {
		t.Fatal("invalid json args should error")
	}

	// Platform error mapping.
	svcErr := &fakeGroupService{pageErr: &testAPIError{code: 11253, msg: "no access"}}
	res, err = execGroupTool(t, tool.GroupMember{Service: svcErr}, map[string]any{}, groupCall())
	if err != nil || !res.IsError || !strings.Contains(res.Text, "11253") || !strings.Contains(res.Text, "内邀白名单") {
		t.Fatalf("list error = %+v, %v", res, err)
	}
	svcMemErr := &fakeGroupService{memErr: &testAPIError{code: 11253, msg: "no access"}}
	res, err = execGroupTool(t, tool.GroupMember{Service: svcMemErr}, map[string]any{"member_id": "m1"}, groupCall())
	if err != nil || !res.IsError || !strings.Contains(res.Text, "获取群成员失败") {
		t.Fatalf("member error = %+v, %v", res, err)
	}
}

func groupAdminActions(msgID string) []map[string]any {
	return []map[string]any{
		{"action": "mute", "member_ids": []string{"m1"}, "duration_minutes": 5, "reason": "测试"},
		{"action": "unmute", "member_ids": []string{"m1"}},
		{"action": "recall", "message_id": "current"},
		{"action": "blacklist_add", "member_ids": []string{"m1"}},
		{"action": "blacklist_remove", "member_ids": []string{"m1"}},
	}
}

func TestGroupAdminApprovalFailClosed(t *testing.T) {
	outcomes := []interaction.ApprovalOutcome{
		interaction.ApprovalRejected,
		interaction.ApprovalTimeout,
		interaction.ApprovalCancelled,
		interaction.ApprovalUnavailable,
		interaction.ApprovalOutcome("weird"),
	}
	for _, outcome := range outcomes {
		for _, args := range groupAdminActions("msg-trigger") {
			svc := &fakeGroupService{
				restrict: channel.GroupRestrictState{Members: []channel.GroupMutedMember{{MemberOpenID: "m1"}}},
			}
			ap := &fakeApprover{outcome: outcome}
			impl := tool.GroupAdmin{Service: svc, Approver: ap}
			res, err := execGroupTool(t, impl, args, groupCall())
			if err != nil {
				t.Fatalf("action %v failed: %v", args["action"], err)
			}
			if !res.IsError || !strings.Contains(res.Text, "未执行任何操作") {
				t.Fatalf("outcome %q action %v result = %+v", outcome, args["action"], res)
			}
			if ap.calls != 1 {
				t.Fatalf("outcome %q action %v approver calls = %d, want 1", outcome, args["action"], ap.calls)
			}
			if ap.req.Tool != "group_admin" || ap.req.ChannelID != "qq-main" || ap.req.Scope != channel.ScopeGroup ||
				ap.req.PeerID != "g1" || ap.req.SenderID != "owner-1" || ap.req.Command == "" {
				t.Fatalf("approval request = %+v", ap.req)
			}
			if svc.writes() != 0 || svc.restrictCalls != 0 {
				t.Fatalf("outcome %q action %v wrote without approval: %+v", outcome, args["action"], svc)
			}
		}
	}

	// Approver errors are fail-closed too.
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"canceled", context.Canceled, "审批已取消"},
		{"failed", errors.New("boom"), "审批失败"},
	} {
		svc := &fakeGroupService{}
		ap := &fakeApprover{err: tc.err}
		res, err := execGroupTool(t, tool.GroupAdmin{Service: svc, Approver: ap}, map[string]any{
			"action": "mute", "member_ids": []string{"m1"}, "duration_minutes": 5,
		}, groupCall())
		if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) {
			t.Fatalf("%s result = %+v, %v", tc.name, res, err)
		}
		if svc.writes() != 0 {
			t.Fatalf("%s wrote without approval: %+v", tc.name, svc)
		}
	}

	// Nil approver fails closed without any write or service read.
	svc := &fakeGroupService{}
	res, err := execGroupTool(t, tool.GroupAdmin{Service: svc}, map[string]any{
		"action": "mute", "member_ids": []string{"m1"}, "duration_minutes": 5,
	}, groupCall())
	if err != nil || !res.IsError || !strings.Contains(res.Text, "审批功能不可用") {
		t.Fatalf("nil approver result = %+v, %v", res, err)
	}
	if svc.writes() != 0 || svc.restrictCalls != 0 {
		t.Fatalf("nil approver reached service: %+v", svc)
	}
}

func TestGroupAdminValidationBeforeApproval(t *testing.T) {
	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf("m%d", i)
	}
	cases := []struct {
		name  string
		args  map[string]any
		msgID string
		want  string
	}{
		{"empty action", map[string]any{}, "msg-trigger", "action 不能为空"},
		{"unknown action", map[string]any{"action": "kick", "member_ids": []string{"m1"}}, "msg-trigger", "不支持的操作"},
		{"mute no members", map[string]any{"action": "mute", "duration_minutes": 5}, "msg-trigger", "member_ids 不能为空"},
		{"mute bad member", map[string]any{"action": "mute", "member_ids": []string{"bad id"}, "duration_minutes": 5}, "msg-trigger", "格式无效"},
		{"mute too many", map[string]any{"action": "mute", "member_ids": many, "duration_minutes": 5}, "msg-trigger", "最多操作 20"},
		{"mute duration zero", map[string]any{"action": "mute", "member_ids": []string{"m1"}, "duration_minutes": 0}, "msg-trigger", "duration_minutes"},
		{"mute duration too long", map[string]any{"action": "mute", "member_ids": []string{"m1"}, "duration_minutes": 43201}, "msg-trigger", "duration_minutes"},
		{"unmute no members", map[string]any{"action": "unmute"}, "msg-trigger", "member_ids 不能为空"},
		{"recall no message id", map[string]any{"action": "recall"}, "msg-trigger", "message_id 不能为空"},
		{"recall current without msgid", map[string]any{"action": "recall", "message_id": "current"}, "", "没有可用的消息 ID"},
		{"recall bad message id", map[string]any{"action": "recall", "message_id": "bad id"}, "msg-trigger", "message_id 格式无效"},
		{"recall too long message id", map[string]any{"action": "recall", "message_id": strings.Repeat("x", 257)}, "msg-trigger", "message_id 格式无效"},
		{"blacklist no members", map[string]any{"action": "blacklist_add"}, "msg-trigger", "member_ids 不能为空"},
		{"reason too long", map[string]any{"action": "blacklist_add", "member_ids": []string{"m1"}, "reason": strings.Repeat("长", 201)}, "msg-trigger", "reason 过长"},
		{"mute_all unsupported", map[string]any{"action": "mute_all"}, "msg-trigger", "全员禁言"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &fakeGroupService{}
			ap := &fakeApprover{outcome: interaction.ApprovalAllowed}
			impl := tool.GroupAdmin{Service: svc, Approver: ap}
			call := groupCall()
			call.MsgID = tc.msgID
			res, err := execGroupTool(t, impl, tc.args, call)
			if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) {
				t.Fatalf("result = %+v, %v (want %q)", res, err, tc.want)
			}
			if ap.calls != 0 {
				t.Fatalf("validation failure requested approval: %d", ap.calls)
			}
			if svc.infoCalls+svc.botCalls+svc.membersCalls+svc.memberCalls+svc.blacklistCalls+svc.writes() != 0 {
				t.Fatalf("validation failure reached service: %+v", svc)
			}
		})
	}
}

func TestGroupAdminMuteAllowed(t *testing.T) {
	fixed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	svc := &fakeGroupService{
		restrict: channel.GroupRestrictState{Members: []channel.GroupMutedMember{{MemberOpenID: "m1"}}},
	}
	ap := &fakeApprover{outcome: interaction.ApprovalAllowed}
	impl := tool.GroupAdmin{Service: svc, Approver: ap, Now: func() time.Time { return fixed }}

	res, err := execGroupTool(t, impl, map[string]any{
		"action": "mute", "member_ids": []string{"m1", "m2", "m2"}, "duration_minutes": 10, "reason": "刷屏",
	}, groupCall())
	if err != nil || res.IsError {
		t.Fatalf("mute result = %+v, %v", res, err)
	}
	for _, want := range []string{"已禁言 2 名成员", "2026-01-01T00:10:00Z", "新增 1 人", "更新 1 人"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("mute text missing %q: %q", want, res.Text)
		}
	}
	if ap.calls != 1 || !strings.Contains(ap.req.Command, "禁言成员：m1、m2") || !strings.Contains(ap.req.Command, "10 分钟") || ap.req.Reason != "刷屏" {
		t.Fatalf("approval req = %+v", ap.req)
	}
	if svc.restrictCalls != 1 || svc.setMuteCalls != 1 || svc.channelID != "qq-main" || svc.groupID != "g1" {
		t.Fatalf("service calls = %+v", svc)
	}
	if len(svc.lastMuteOps) != 2 {
		t.Fatalf("mute ops = %+v", svc.lastMuteOps)
	}
	if svc.lastMuteOps[0] != (channel.GroupMuteOp{Op: "update", MemberOpenID: "m1", MuteExpireAt: "2026-01-01T00:10:00Z"}) ||
		svc.lastMuteOps[1] != (channel.GroupMuteOp{Op: "add", MemberOpenID: "m2", MuteExpireAt: "2026-01-01T00:10:00Z"}) {
		t.Fatalf("mute ops = %+v", svc.lastMuteOps)
	}

	// State read failure after approval must not write.
	svcStateErr := &fakeGroupService{restrictErr: &testAPIError{code: 40062003, msg: "no perm"}}
	res, err = execGroupTool(t, tool.GroupAdmin{Service: svcStateErr, Approver: &fakeApprover{outcome: interaction.ApprovalAllowed}, Now: func() time.Time { return fixed }},
		map[string]any{"action": "mute", "member_ids": []string{"m1"}, "duration_minutes": 10}, groupCall())
	if err != nil || !res.IsError || !strings.Contains(res.Text, "未执行任何操作") || !strings.Contains(res.Text, "40062003") {
		t.Fatalf("state error result = %+v, %v", res, err)
	}
	if svcStateErr.setMuteCalls != 0 {
		t.Fatalf("state error still wrote: %+v", svcStateErr)
	}

	// Platform write error is mapped.
	svcWriteErr := &fakeGroupService{setMuteErr: &testAPIError{code: 40062003, msg: "no perm"}}
	res, err = execGroupTool(t, tool.GroupAdmin{Service: svcWriteErr, Approver: &fakeApprover{outcome: interaction.ApprovalAllowed}, Now: func() time.Time { return fixed }},
		map[string]any{"action": "mute", "member_ids": []string{"m1"}, "duration_minutes": 10}, groupCall())
	if err != nil || !res.IsError || !strings.Contains(res.Text, "40062003") || !strings.Contains(res.Text, "管理员权限") {
		t.Fatalf("write error result = %+v, %v", res, err)
	}
	if svcWriteErr.setMuteCalls != 1 {
		t.Fatalf("write error calls = %+v", svcWriteErr)
	}

	// Nil service fails before approval.
	apNil := &fakeApprover{outcome: interaction.ApprovalAllowed}
	res, err = execGroupTool(t, tool.GroupAdmin{Approver: apNil}, map[string]any{
		"action": "mute", "member_ids": []string{"m1"}, "duration_minutes": 10,
	}, groupCall())
	if err != nil || !res.IsError || !strings.Contains(res.Text, "群管理功能不可用") || apNil.calls != 0 {
		t.Fatalf("nil service result = %+v, %v, calls=%d", res, err, apNil.calls)
	}
}

func TestGroupAdminUnmuteAllowed(t *testing.T) {
	svc := &fakeGroupService{}
	ap := &fakeApprover{outcome: interaction.ApprovalAllowed}
	res, err := execGroupTool(t, tool.GroupAdmin{Service: svc, Approver: ap}, map[string]any{
		"action": "unmute", "member_ids": []string{"m1", "m2"}, "reason": "解禁",
	}, groupCall())
	if err != nil || res.IsError || !strings.Contains(res.Text, "已解除 2 名成员的禁言") {
		t.Fatalf("unmute result = %+v, %v", res, err)
	}
	if !strings.Contains(ap.req.Command, "解除禁言成员：m1、m2") || ap.req.Reason != "解禁" {
		t.Fatalf("approval req = %+v", ap.req)
	}
	if svc.setMuteCalls != 1 || len(svc.lastMuteOps) != 2 ||
		svc.lastMuteOps[0] != (channel.GroupMuteOp{Op: "del", MemberOpenID: "m1"}) ||
		svc.lastMuteOps[1] != (channel.GroupMuteOp{Op: "del", MemberOpenID: "m2"}) {
		t.Fatalf("unmute service = %+v", svc)
	}
}

func TestGroupAdminRecallAllowedAndErrors(t *testing.T) {
	t.Run("current allowed", func(t *testing.T) {
		svc := &fakeGroupService{}
		ap := &fakeApprover{outcome: interaction.ApprovalAllowed}
		res, err := execGroupTool(t, tool.GroupAdmin{Service: svc, Approver: ap}, map[string]any{
			"action": "recall", "message_id": "current", "reason": "广告",
		}, groupCall())
		if err != nil || res.IsError || !strings.Contains(res.Text, "已撤回消息") || !strings.Contains(res.Text, "msg-trigger") {
			t.Fatalf("recall result = %+v, %v", res, err)
		}
		if svc.recallCalls != 1 || svc.lastRecallID != "msg-trigger" {
			t.Fatalf("recall service = %+v", svc)
		}
		if !strings.Contains(ap.req.Command, "撤回当前触发消息") || !strings.Contains(ap.req.Command, "msg-trigger") || ap.req.Reason != "广告" {
			t.Fatalf("approval req = %+v", ap.req)
		}
	})

	t.Run("explicit id allowed", func(t *testing.T) {
		svc := &fakeGroupService{}
		ap := &fakeApprover{outcome: interaction.ApprovalAllowed}
		res, err := execGroupTool(t, tool.GroupAdmin{Service: svc, Approver: ap}, map[string]any{
			"action": "recall", "message_id": "msg-other",
		}, groupCall())
		if err != nil || res.IsError || !strings.Contains(res.Text, "msg-other") {
			t.Fatalf("recall result = %+v, %v", res, err)
		}
		if svc.lastRecallID != "msg-other" || !strings.Contains(ap.req.Command, "撤回消息（message_id：msg-other）") {
			t.Fatalf("recall service=%+v req=%+v", svc, ap.req)
		}
	})

	cases := []struct {
		code int
		want string
	}{
		{11253, "内邀白名单"},
		{40011028, "机器人不在该群"},
		{40062003, "管理员权限"},
		{40064004, "2 分钟"},
		{40064009, "其他成员撤回"},
		{40064010, "本机器人撤回"},
		{40061001, "参数无效"},
		{50065001, "撤回失败"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("code %d", tc.code), func(t *testing.T) {
			svc := &fakeGroupService{recallErr: &testAPIError{code: tc.code, msg: "platform error"}}
			ap := &fakeApprover{outcome: interaction.ApprovalAllowed}
			res, err := execGroupTool(t, tool.GroupAdmin{Service: svc, Approver: ap}, map[string]any{
				"action": "recall", "message_id": "msg-9",
			}, groupCall())
			if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) || !strings.Contains(res.Text, fmt.Sprintf("%d", tc.code)) {
				t.Fatalf("result = %+v, %v", res, err)
			}
			if svc.recallCalls != 1 {
				t.Fatalf("recall calls = %d", svc.recallCalls)
			}
		})
	}
}

func TestGroupAdminBlacklistAllowed(t *testing.T) {
	// Partial failure surfaces the failed targets and flags the result.
	svc := &fakeGroupService{updateFail: []string{"m2"}}
	ap := &fakeApprover{outcome: interaction.ApprovalAllowed}
	res, err := execGroupTool(t, tool.GroupAdmin{Service: svc, Approver: ap}, map[string]any{
		"action": "blacklist_add", "member_ids": []string{"m1", "m2"}, "reason": "清理",
	}, groupCall())
	if err != nil || !res.IsError || !strings.Contains(res.Text, "部分失败") || !strings.Contains(res.Text, "m2") || !strings.Contains(res.Text, "成功 1 人") {
		t.Fatalf("partial fail result = %+v, %v", res, err)
	}
	if svc.updateCalls != 1 || svc.lastBlacklistOp != "add" || len(svc.lastBlacklistIDs) != 2 ||
		!strings.Contains(ap.req.Command, "加入群黑名单：m1、m2") || !strings.Contains(ap.req.Command, "目标当前不在群中") || ap.req.Reason != "清理" {
		t.Fatalf("add service=%+v req=%+v", svc, ap.req)
	}

	// Full success for removal.
	svc2 := &fakeGroupService{}
	ap2 := &fakeApprover{outcome: interaction.ApprovalAllowed}
	res, err = execGroupTool(t, tool.GroupAdmin{Service: svc2, Approver: ap2}, map[string]any{
		"action": "blacklist_remove", "member_ids": []string{"m1", "m2"},
	}, groupCall())
	if err != nil || res.IsError || !strings.Contains(res.Text, "已将 2 名成员移出群黑名单。") {
		t.Fatalf("remove result = %+v, %v", res, err)
	}
	if svc2.lastBlacklistOp != "del" || !strings.Contains(ap2.req.Command, "移出群黑名单：m1、m2") ||
		strings.Contains(ap2.req.Command, "目标当前不在群中") {
		t.Fatalf("remove service=%+v req=%+v", svc2, ap2.req)
	}

	// Platform error mapping.
	svcErr := &fakeGroupService{updateErr: &testAPIError{code: 11253, msg: "no access"}}
	res, err = execGroupTool(t, tool.GroupAdmin{Service: svcErr, Approver: &fakeApprover{outcome: interaction.ApprovalAllowed}}, map[string]any{
		"action": "blacklist_add", "member_ids": []string{"m1"},
	}, groupCall())
	if err != nil || !res.IsError || !strings.Contains(res.Text, "加入群黑名单失败") || !strings.Contains(res.Text, "11253") || !strings.Contains(res.Text, "内邀白名单") {
		t.Fatalf("update error result = %+v, %v", res, err)
	}
}
