package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/interaction"
)

const (
	maxGroupMuteMinutes = 30 * 24 * 60 // 30 days
	maxGroupReasonRunes = 200
	maxGroupMessageID   = 256
)

// GroupAdmin performs high-risk group management actions. Every write first
// goes through an owner approval card; any non-allowed outcome is fail-closed
// and performs no network write.
type GroupAdmin struct {
	Service  GroupService
	Approver Approver
	// Now is injectable for tests; nil defaults to time.Now.
	Now func() time.Time
}

func (GroupAdmin) Name() string { return "group_admin" }

func (GroupAdmin) Description() string {
	return "执行群聊高风险管理操作（仅主人可用）。每次写操作前都会发送确认卡片等待主人点击允许，未获允许绝不执行。action 取值：mute 禁言成员（需 duration_minutes，1 分钟至 30 天，单次最多 20 人）；unmute 解除禁言；recall 撤回他人消息（message_id 填 current 表示当前触发消息，或填写历史消息后标注的 msg_id，仅 2 分钟内可撤回）；blacklist_add / blacklist_remove 增删群黑名单（单次最多 20 人，加入黑名单要求目标当前不在群中）；mute_all 暂不支持（官方未开放设置全员禁言的接口）。"
}

func (GroupAdmin) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["mute","unmute","recall","blacklist_add","blacklist_remove","mute_all"],"description":"要执行的管理操作"},"member_ids":{"type":"array","items":{"type":"string"},"description":"目标成员 openid 列表；mute、unmute、blacklist_add、blacklist_remove 必填，单次最多 20 个"},"duration_minutes":{"type":"integer","minimum":1,"maximum":43200,"description":"禁言时长（分钟），仅 mute 使用，范围 1-43200（最长 30 天）"},"message_id":{"type":"string","description":"要撤回的消息 ID，仅 recall 使用：填 current 撤回当前触发消息，或填写历史消息后标注的 msg_id"},"reason":{"type":"string","description":"操作原因（最多 200 字，会显示在确认卡片上）"}},"required":["action"]}`)
}

func (GroupAdmin) MinTier() auth.Tier { return auth.TierOwner }
func (GroupAdmin) Scopes() []string   { return []string{"group"} }

func (g GroupAdmin) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g GroupAdmin) approve(ctx context.Context, call Call, command, reason string) (bool, Result) {
	if g.Approver == nil {
		return false, Result{Text: "审批功能不可用，未执行任何操作。", IsError: true}
	}
	outcome, err := g.Approver.Approve(ctx, interaction.ApprovalRequest{
		ChannelID: call.ChannelID,
		Scope:     call.Scope,
		PeerID:    call.PeerID,
		SenderID:  call.SenderID,
		Tool:      "group_admin",
		Command:   command,
		Reason:    reason,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false, Result{Text: "审批已取消，未执行任何操作。", IsError: true}
		}
		return false, Result{Text: "审批失败，未执行任何操作。", IsError: true}
	}
	switch outcome {
	case interaction.ApprovalAllowed:
		return true, Result{}
	case interaction.ApprovalRejected:
		return false, Result{Text: "主人拒绝了本次操作，未执行任何操作。", IsError: true}
	case interaction.ApprovalTimeout:
		return false, Result{Text: "审批超时，未收到主人确认，已自动拒绝，未执行任何操作。", IsError: true}
	case interaction.ApprovalCancelled:
		return false, Result{Text: "审批已取消，未执行任何操作。", IsError: true}
	case interaction.ApprovalUnavailable:
		return false, Result{Text: "当前渠道不支持按钮审批，无法确认，未执行任何操作。", IsError: true}
	default:
		return false, Result{Text: "审批状态异常，未执行任何操作。", IsError: true}
	}
}

func validGroupMessageID(id string) bool {
	if id == "" || len(id) > maxGroupMessageID {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (g GroupAdmin) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Action          string   `json:"action"`
		MemberIDs       []string `json:"member_ids"`
		DurationMinutes int      `json:"duration_minutes"`
		MessageID       string   `json:"message_id"`
		Reason          string   `json:"reason"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("group_admin: invalid args: %w", err)
	}
	if err := requireGroupCall(call); err != nil {
		return Result{Text: err.Error(), IsError: true}, nil
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		return Result{Text: "action 不能为空，可选：mute、unmute、recall、blacklist_add、blacklist_remove、mute_all。", IsError: true}, nil
	}
	reason := strings.TrimSpace(args.Reason)
	if utf8.RuneCountInString(reason) > maxGroupReasonRunes {
		return Result{Text: fmt.Sprintf("reason 过长，请控制在 %d 字以内。", maxGroupReasonRunes), IsError: true}, nil
	}

	switch action {
	case "mute_all":
		return Result{Text: "官方 API 暂未开放设置全员禁言的接口（仅支持查询全员禁言配置和设置成员个体禁言），无法执行 mute_all，未做任何改动。", IsError: true}, nil

	case "mute":
		ids, verr := normalizeGroupMemberIDs(args.MemberIDs)
		if verr != nil {
			return Result{Text: verr.Error() + "。", IsError: true}, nil
		}
		if args.DurationMinutes < 1 || args.DurationMinutes > maxGroupMuteMinutes {
			return Result{Text: fmt.Sprintf("duration_minutes 必须在 1-%d 之间（最长 30 天）。", maxGroupMuteMinutes), IsError: true}, nil
		}
		if g.Service == nil {
			return Result{Text: "群管理功能不可用。", IsError: true}, nil
		}
		command := fmt.Sprintf("禁言成员：%s，时长 %d 分钟", strings.Join(ids, "、"), args.DurationMinutes)
		if ok, res := g.approve(ctx, call, command, reason); !ok {
			return res, nil
		}
		state, serr := g.Service.GroupRestrictState(ctx, call.ChannelID, call.PeerID)
		if serr != nil {
			return Result{Text: mapGroupError("读取群禁言状态失败，未执行任何操作", serr), IsError: true}, nil
		}
		muted := make(map[string]bool, len(state.Members))
		for _, m := range state.Members {
			muted[m.MemberOpenID] = true
		}
		expire := g.now().Add(time.Duration(args.DurationMinutes) * time.Minute).UTC().Format(time.RFC3339)
		ops := make([]channel.GroupMuteOp, 0, len(ids))
		added, updated := 0, 0
		for _, id := range ids {
			op := "add"
			if muted[id] {
				op = "update"
				updated++
			} else {
				added++
			}
			ops = append(ops, channel.GroupMuteOp{Op: op, MemberOpenID: id, MuteExpireAt: expire})
		}
		if err := g.Service.SetGroupMembersMute(ctx, call.ChannelID, call.PeerID, ops); err != nil {
			return Result{Text: mapGroupError("禁言操作失败", err), IsError: true}, nil
		}
		return Result{Text: fmt.Sprintf("已禁言 %d 名成员至 %s（新增 %d 人，更新 %d 人）。", len(ids), expire, added, updated)}, nil

	case "unmute":
		ids, verr := normalizeGroupMemberIDs(args.MemberIDs)
		if verr != nil {
			return Result{Text: verr.Error() + "。", IsError: true}, nil
		}
		if g.Service == nil {
			return Result{Text: "群管理功能不可用。", IsError: true}, nil
		}
		command := "解除禁言成员：" + strings.Join(ids, "、")
		if ok, res := g.approve(ctx, call, command, reason); !ok {
			return res, nil
		}
		ops := make([]channel.GroupMuteOp, 0, len(ids))
		for _, id := range ids {
			ops = append(ops, channel.GroupMuteOp{Op: "del", MemberOpenID: id})
		}
		if err := g.Service.SetGroupMembersMute(ctx, call.ChannelID, call.PeerID, ops); err != nil {
			return Result{Text: mapGroupError("解除禁言失败", err), IsError: true}, nil
		}
		return Result{Text: fmt.Sprintf("已解除 %d 名成员的禁言。", len(ids))}, nil

	case "recall":
		rawID := strings.TrimSpace(args.MessageID)
		if rawID == "" {
			return Result{Text: "message_id 不能为空：请填写 current（撤回当前触发消息）或历史消息后标注的 msg_id。", IsError: true}, nil
		}
		isCurrent := strings.EqualFold(rawID, "current")
		actual := rawID
		if isCurrent {
			actual = strings.TrimSpace(call.MsgID)
			if actual == "" {
				return Result{Text: "当前触发消息没有可用的消息 ID（可能是特殊事件），无法撤回；可改用历史消息的 msg_id。", IsError: true}, nil
			}
		}
		if !validGroupMessageID(actual) {
			return Result{Text: "message_id 格式无效。", IsError: true}, nil
		}
		if g.Service == nil {
			return Result{Text: "群管理功能不可用。", IsError: true}, nil
		}
		command := "撤回消息（message_id：" + actual + "）"
		if isCurrent {
			command = "撤回当前触发消息（message_id：" + actual + "）"
		}
		if ok, res := g.approve(ctx, call, command, reason); !ok {
			return res, nil
		}
		if err := g.Service.RecallGroupMessage(ctx, call.ChannelID, call.PeerID, actual); err != nil {
			return Result{Text: mapGroupError("撤回消息失败", err), IsError: true}, nil
		}
		return Result{Text: fmt.Sprintf("已撤回消息（message_id：%s）。", actual)}, nil

	case "blacklist_add", "blacklist_remove":
		ids, verr := normalizeGroupMemberIDs(args.MemberIDs)
		if verr != nil {
			return Result{Text: verr.Error() + "。", IsError: true}, nil
		}
		if g.Service == nil {
			return Result{Text: "群管理功能不可用。", IsError: true}, nil
		}
		op, verb, done := "add", "加入群黑名单", "加入群黑名单"
		if action == "blacklist_remove" {
			op, verb, done = "del", "移出群黑名单", "移出群黑名单"
		}
		command := verb + "：" + strings.Join(ids, "、")
		if op == "add" {
			command += "（注意：仅目标当前不在群中时才能加入群黑名单）"
		}
		if ok, res := g.approve(ctx, call, command, reason); !ok {
			return res, nil
		}
		fail, err := g.Service.UpdateGroupBlacklist(ctx, call.ChannelID, call.PeerID, op, ids)
		if err != nil {
			return Result{Text: mapGroupError(verb+"失败", err), IsError: true}, nil
		}
		if len(fail) > 0 {
			return Result{Text: fmt.Sprintf("%s部分失败：失败目标 %s，成功 %d 人。", verb, strings.Join(fail, "、"), len(ids)-len(fail)), IsError: true}, nil
		}
		return Result{Text: fmt.Sprintf("已将 %d 名成员%s。", len(ids), done)}, nil

	default:
		return Result{Text: fmt.Sprintf("不支持的操作 %q，可选：mute、unmute、recall、blacklist_add、blacklist_remove、mute_all。", action), IsError: true}, nil
	}
}
