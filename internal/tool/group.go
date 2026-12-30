package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
)

const (
	groupAdminBatchLimit = 20

	qqCodeGroupNoAccess = 11253
	qqCodeGroupNotFound = 40011028
	qqCodeGroupNoPerm   = 40062003
	qqCodeRecallExpired = 40064004
	qqCodeRecallByOther = 40064009
	qqCodeRecallByBot   = 40064010
	qqCodeRecallFailed  = 50065001
	qqCodeInvalidParam  = 40061001
)

var groupMemberIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// GroupService is the consumer-defined bridge to the active channel adapter's
// optional group capability, routed by channel ID.
type GroupService interface {
	GroupInfo(ctx context.Context, channelID, groupID string) (channel.GroupInfo, error)
	GroupBotState(ctx context.Context, channelID, groupID string) (channel.GroupBotState, error)
	GroupMembers(ctx context.Context, channelID, groupID, cursor string) (channel.GroupMemberPage, error)
	GroupMember(ctx context.Context, channelID, groupID, memberID string) (channel.GroupMember, error)
	GroupRestrictState(ctx context.Context, channelID, groupID string) (channel.GroupRestrictState, error)
	SetGroupMembersMute(ctx context.Context, channelID, groupID string, ops []channel.GroupMuteOp) error
	RecallGroupMessage(ctx context.Context, channelID, groupID, messageID string) error
	GroupBlacklist(ctx context.Context, channelID, groupID, cursor string, limit int) (channel.GroupBlacklistPage, error)
	UpdateGroupBlacklist(ctx context.Context, channelID, groupID, op string, memberIDs []string) ([]string, error)
}

func requireGroupCall(call Call) error {
	if call.Scope != channel.ScopeGroup {
		return errors.New("该工具只能在群聊中使用。")
	}
	if strings.TrimSpace(call.PeerID) == "" {
		return errors.New("缺少群 ID，无法执行群操作。")
	}
	return nil
}

func groupErrorCode(err error) int {
	var ce interface{ ErrorCode() int }
	if errors.As(err, &ce) {
		return ce.ErrorCode()
	}
	return 0
}

func mapGroupError(prefix string, err error) string {
	switch groupErrorCode(err) {
	case qqCodeGroupNoAccess:
		return prefix + "：应用未开通群成员/黑名单等内邀白名单能力（错误码 11253）。"
	case qqCodeGroupNotFound:
		return prefix + "：机器人不在该群或群不存在（错误码 40011028）。"
	case qqCodeGroupNoPerm:
		return prefix + "：机器人没有管理员权限，或目标不是普通成员（错误码 40062003）。"
	case qqCodeRecallExpired:
		return prefix + "：消息发送已超过 2 分钟，无法撤回（错误码 40064004）。"
	case qqCodeRecallByOther:
		return prefix + "：该消息已被其他成员撤回（错误码 40064009）。"
	case qqCodeRecallByBot:
		return prefix + "：该消息已被本机器人撤回（错误码 40064010）。"
	case qqCodeInvalidParam:
		return prefix + "：请求参数无效（错误码 40061001）。"
	case qqCodeRecallFailed:
		return prefix + "：平台撤回失败，请稍后重试（错误码 50065001）。"
	}
	text := strings.TrimSpace(err.Error())
	if utf8.RuneCountInString(text) > 200 {
		text = string([]rune(text)[:200]) + "…"
	}
	if text == "" {
		return prefix + "。"
	}
	return prefix + "：" + text
}

func groupRoleLabel(role string) string {
	switch role {
	case "owner":
		return "群主"
	case "admin":
		return "管理员"
	case "member":
		return "普通成员"
	}
	if strings.TrimSpace(role) == "" {
		return "未知"
	}
	return role
}

func groupRecvSettingLabel(v string) string {
	switch v {
	case "all":
		return "接收全部消息"
	case "only_mention":
		return "仅接收 @ 消息"
	case "mention_and_context":
		return "接收 @ 消息及上下文"
	}
	if strings.TrimSpace(v) == "" {
		return "未知"
	}
	return v
}

func groupPermissionLabel(perm string) string {
	switch perm {
	case "remove_member":
		return "移除成员"
	case "recall_others_message":
		return "撤回他人消息"
	case "at_all_members":
		return "@全体成员"
	}
	return perm
}

func orPlaceholder(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// GroupInfo reports the current group's basic information and the bot's own
// membership state (role, permissions, proactive/receive settings).
type GroupInfo struct {
	Service GroupService
}

func (GroupInfo) Name() string { return "group_info" }

func (GroupInfo) Description() string {
	return "查询当前群聊的基本信息（群名、群主、成员数、分类、标签、简介）以及机器人在本群的身份、角色与管理员权限。仅在群聊中可用。"
}

func (GroupInfo) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

func (GroupInfo) MinTier() auth.Tier { return auth.TierMember }
func (GroupInfo) Scopes() []string   { return []string{"group"} }

func (g GroupInfo) Execute(ctx context.Context, call Call) (Result, error) {
	if err := requireGroupCall(call); err != nil {
		return Result{Text: err.Error(), IsError: true}, nil
	}
	if g.Service == nil {
		return Result{Text: "群管理功能不可用。", IsError: true}, nil
	}
	info, err := g.Service.GroupInfo(ctx, call.ChannelID, call.PeerID)
	if err != nil {
		return Result{Text: mapGroupError("获取群信息失败", err), IsError: true}, nil
	}
	var b strings.Builder
	b.WriteString("群信息：\n")
	fmt.Fprintf(&b, "群名称：%s\n", orPlaceholder(info.GroupName, "（未设置）"))
	fmt.Fprintf(&b, "群 OpenID：%s\n", orPlaceholder(info.GroupOpenID, call.PeerID))
	if info.OwnerOpenID != "" {
		fmt.Fprintf(&b, "群主 OpenID：%s\n", info.OwnerOpenID)
	} else if info.OwnerUnionOpenID != "" {
		fmt.Fprintf(&b, "群主 UnionID：%s\n", info.OwnerUnionOpenID)
	}
	fmt.Fprintf(&b, "成员数：%d\n", info.GroupMemberNum)
	if strings.TrimSpace(info.GroupClassText) != "" {
		fmt.Fprintf(&b, "群分类：%s\n", info.GroupClassText)
	}
	if len(info.GroupTags) > 0 {
		fmt.Fprintf(&b, "群标签：%s\n", strings.Join(info.GroupTags, "、"))
	}
	if strings.TrimSpace(info.GroupFingerMemo) != "" {
		fmt.Fprintf(&b, "群简介：%s\n", info.GroupFingerMemo)
	}
	if strings.TrimSpace(info.UnionGroupOpenID) != "" {
		fmt.Fprintf(&b, "关联群 OpenID：%s\n", info.UnionGroupOpenID)
	}

	bot, berr := g.Service.GroupBotState(ctx, call.ChannelID, call.PeerID)
	if berr != nil {
		fmt.Fprintf(&b, "\n机器人状态：暂时无法获取（%s）", mapGroupError("查询失败", berr))
		return Result{Text: b.String()}, nil
	}
	b.WriteString("\n机器人状态：\n")
	fmt.Fprintf(&b, "身份角色：%s\n", groupRoleLabel(bot.MemberRole))
	fmt.Fprintf(&b, "机器人 OpenID：%s\n", orPlaceholder(bot.MemberOpenID, "未知"))
	if strings.TrimSpace(bot.JoinedAt) != "" {
		fmt.Fprintf(&b, "入群时间：%s\n", bot.JoinedAt)
	}
	fmt.Fprintf(&b, "主动消息：%s\n", yesNo(bot.AllowProactiveMsg, "允许", "不允许"))
	fmt.Fprintf(&b, "接收消息设置：%s\n", groupRecvSettingLabel(bot.RecvMsgSetting))
	if len(bot.AdminPermissions) == 0 {
		b.WriteString("管理员权限：无\n")
	} else {
		items := make([]string, 0, len(bot.AdminPermissions))
		for _, p := range bot.AdminPermissions {
			state := "未授权"
			if p.GroupAuthorized {
				state = "已授权"
			}
			items = append(items, fmt.Sprintf("%s（%s）", groupPermissionLabel(p.Permission), state))
		}
		fmt.Fprintf(&b, "管理员权限：%s\n", strings.Join(items, "、"))
	}
	return Result{Text: strings.TrimRight(b.String(), "\n")}, nil
}

func yesNo(v bool, yes, no string) string {
	if v {
		return yes
	}
	return no
}

// GroupMember looks up a single group member or lists the member directory
// page by page.
type GroupMember struct {
	Service GroupService
}

func (GroupMember) Name() string { return "group_member" }

func (GroupMember) Description() string {
	return "查询当前群聊的成员信息：传入 member_id 查看单个成员；不传则分页列出群成员（每页最多 30 人，可用 cursor 翻页）。仅在群聊中可用。"
}

func (GroupMember) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"member_id":{"type":"string","description":"要查询的群成员 openid；留空则列出群成员名单"},"cursor":{"type":"string","description":"分页游标，使用上次返回的下一页游标；仅列出成员时使用"}}}`)
}

func (GroupMember) MinTier() auth.Tier { return auth.TierMember }
func (GroupMember) Scopes() []string   { return []string{"group"} }

func validateGroupMemberID(id string) bool {
	return groupMemberIDPattern.MatchString(id)
}

func normalizeGroupMemberIDs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("member_ids 不能为空")
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		id := strings.TrimSpace(v)
		if id == "" {
			return nil, errors.New("member_ids 不能包含空值")
		}
		if !validateGroupMemberID(id) {
			return nil, fmt.Errorf("member_id %q 格式无效", id)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) > groupAdminBatchLimit {
		return nil, fmt.Errorf("单次最多操作 %d 名成员", groupAdminBatchLimit)
	}
	return out, nil
}

func formatGroupMember(m channel.GroupMember) string {
	var b strings.Builder
	fmt.Fprintf(&b, "昵称：%s\n", orPlaceholder(m.Username, "（未设置昵称）"))
	fmt.Fprintf(&b, "OpenID：%s\n", orPlaceholder(m.MemberOpenID, "未知"))
	fmt.Fprintf(&b, "角色：%s\n", groupRoleLabel(m.MemberRole))
	if m.Bot {
		b.WriteString("机器人：是\n")
	}
	if strings.TrimSpace(m.JoinedAt) != "" {
		fmt.Fprintf(&b, "入群时间：%s\n", m.JoinedAt)
	}
	if strings.TrimSpace(m.UnionOpenID) != "" {
		fmt.Fprintf(&b, "UnionID：%s\n", m.UnionOpenID)
	}
	return strings.TrimRight(b.String(), "\n")
}

func (g GroupMember) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		MemberID string `json:"member_id"`
		Cursor   string `json:"cursor"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("group_member: invalid args: %w", err)
	}
	if err := requireGroupCall(call); err != nil {
		return Result{Text: err.Error(), IsError: true}, nil
	}
	if g.Service == nil {
		return Result{Text: "群管理功能不可用。", IsError: true}, nil
	}
	memberID := strings.TrimSpace(args.MemberID)
	if memberID != "" {
		if !validateGroupMemberID(memberID) {
			return Result{Text: "member_id 格式无效。", IsError: true}, nil
		}
		m, err := g.Service.GroupMember(ctx, call.ChannelID, call.PeerID, memberID)
		if err != nil {
			return Result{Text: mapGroupError("获取群成员失败", err), IsError: true}, nil
		}
		return Result{Text: formatGroupMember(m)}, nil
	}
	cursor := strings.TrimSpace(args.Cursor)
	if utf8.RuneCountInString(cursor) > 256 {
		return Result{Text: "cursor 过长，请使用上次返回的游标。", IsError: true}, nil
	}
	page, err := g.Service.GroupMembers(ctx, call.ChannelID, call.PeerID, cursor)
	if err != nil {
		return Result{Text: mapGroupError("获取群成员列表失败", err), IsError: true}, nil
	}
	if len(page.Members) == 0 {
		return Result{Text: "当前没有可查询的群成员（可能未开通成员列表能力或群内暂无成员）。"}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "群成员（本页 %d 人）：\n", len(page.Members))
	for i, m := range page.Members {
		line := fmt.Sprintf("%d. %s｜%s｜openid=%s", i+1, orPlaceholder(m.Username, "（未设置昵称）"), groupRoleLabel(m.MemberRole), m.MemberOpenID)
		if m.Bot {
			line += "｜机器人"
		}
		if strings.TrimSpace(m.JoinedAt) != "" {
			line += "｜入群=" + m.JoinedAt
		}
		b.WriteString(line + "\n")
	}
	if page.NextCursor != "" {
		fmt.Fprintf(&b, "下一页游标（cursor）：%s\n", page.NextCursor)
	} else {
		b.WriteString("没有更多成员。\n")
	}
	return Result{Text: strings.TrimRight(b.String(), "\n")}, nil
}
