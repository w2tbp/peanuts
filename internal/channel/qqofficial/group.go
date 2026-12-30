package qqofficial

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"peanuts/internal/channel"
)

const (
	groupMuteBatchLimit      = 20
	groupBlacklistBatchLimit = 20
	groupBlacklistMaxLimit   = 100
)

var _ channel.GroupManager = (*Adapter)(nil)

func groupAPIPath(groupID, suffix string) string {
	return "/v2/groups/" + url.PathEscape(groupID) + suffix
}

func decodeGroupJSON[T any](raw json.RawMessage, what string) (T, error) {
	var out T
	if len(raw) == 0 {
		return out, fmt.Errorf("qq api: %s empty response", what)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("qq api: %s invalid response: %s", what, truncate(string(raw), 200))
	}
	return out, nil
}

type groupInfoResponse struct {
	GroupOpenID      string   `json:"group_openid"`
	GroupName        string   `json:"group_name"`
	GroupFingerMemo  string   `json:"group_finger_memo"`
	GroupClassText   string   `json:"group_class_text"`
	GroupTags        []string `json:"group_tags"`
	GroupMemberNum   int      `json:"group_member_num"`
	UnionGroupOpenID string   `json:"union_group_openid"`
	OwnerOpenID      string   `json:"owner_openid"`
	OwnerUnionOpenID string   `json:"owner_union_openid"`
}

func (c *Client) GroupInfo(ctx context.Context, groupID string) (channel.GroupInfo, error) {
	if strings.TrimSpace(groupID) == "" {
		return channel.GroupInfo{}, fmt.Errorf("qq api: group_openid is empty")
	}
	raw, err := c.do(ctx, http.MethodGet, groupAPIPath(groupID, "/info"), nil, nil)
	if err != nil {
		return channel.GroupInfo{}, err
	}
	r, err := decodeGroupJSON[groupInfoResponse](raw, "group info")
	if err != nil {
		return channel.GroupInfo{}, err
	}
	return channel.GroupInfo{
		GroupOpenID:      r.GroupOpenID,
		GroupName:        r.GroupName,
		GroupFingerMemo:  r.GroupFingerMemo,
		GroupClassText:   r.GroupClassText,
		GroupTags:        r.GroupTags,
		GroupMemberNum:   r.GroupMemberNum,
		UnionGroupOpenID: r.UnionGroupOpenID,
		OwnerOpenID:      r.OwnerOpenID,
		OwnerUnionOpenID: r.OwnerUnionOpenID,
	}, nil
}

type groupBotStateResponse struct {
	MemberOpenID      string `json:"member_openid"`
	JoinedAt          string `json:"joined_at"`
	AllowProactiveMsg bool   `json:"allow_proactive_msg"`
	RecvMsgSetting    string `json:"recv_msg_setting"`
	MemberRole        string `json:"member_role"`
	AdminPermissions  []struct {
		Permission      string `json:"permission"`
		GroupAuthorized bool   `json:"group_authorized"`
	} `json:"admin_permissions"`
}

func (c *Client) GroupBotState(ctx context.Context, groupID string) (channel.GroupBotState, error) {
	if strings.TrimSpace(groupID) == "" {
		return channel.GroupBotState{}, fmt.Errorf("qq api: group_openid is empty")
	}
	raw, err := c.do(ctx, http.MethodGet, groupAPIPath(groupID, "/bot_state"), nil, nil)
	if err != nil {
		return channel.GroupBotState{}, err
	}
	r, err := decodeGroupJSON[groupBotStateResponse](raw, "group bot state")
	if err != nil {
		return channel.GroupBotState{}, err
	}
	out := channel.GroupBotState{
		MemberOpenID:      r.MemberOpenID,
		JoinedAt:          r.JoinedAt,
		AllowProactiveMsg: r.AllowProactiveMsg,
		RecvMsgSetting:    r.RecvMsgSetting,
		MemberRole:        r.MemberRole,
		AdminPermissions:  make([]channel.GroupBotPermission, 0, len(r.AdminPermissions)),
	}
	for _, p := range r.AdminPermissions {
		out.AdminPermissions = append(out.AdminPermissions, channel.GroupBotPermission{
			Permission:      p.Permission,
			GroupAuthorized: p.GroupAuthorized,
		})
	}
	return out, nil
}

type groupMemberResponse struct {
	MemberOpenID string `json:"member_openid"`
	Username     string `json:"username"`
	MemberRole   string `json:"member_role"`
	Bot          bool   `json:"bot"`
	JoinedAt     string `json:"joined_at"`
	UnionOpenID  string `json:"union_openid"`
}

func toChannelGroupMember(r groupMemberResponse) channel.GroupMember {
	return channel.GroupMember{
		MemberOpenID: r.MemberOpenID,
		Username:     r.Username,
		MemberRole:   r.MemberRole,
		Bot:          r.Bot,
		JoinedAt:     r.JoinedAt,
		UnionOpenID:  r.UnionOpenID,
	}
}

func (c *Client) GroupMembers(ctx context.Context, groupID, cursor string) (channel.GroupMemberPage, error) {
	if strings.TrimSpace(groupID) == "" {
		return channel.GroupMemberPage{}, fmt.Errorf("qq api: group_openid is empty")
	}
	path := groupAPIPath(groupID, "/members")
	if cursor != "" {
		path += "?cursor=" + url.QueryEscape(cursor)
	}
	raw, err := c.do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return channel.GroupMemberPage{}, err
	}
	var r struct {
		Members    []groupMemberResponse `json:"members"`
		NextCursor string                `json:"next_cursor"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return channel.GroupMemberPage{}, fmt.Errorf("qq api: group members invalid response: %s", truncate(string(raw), 200))
	}
	out := channel.GroupMemberPage{
		Members:    make([]channel.GroupMember, 0, len(r.Members)),
		NextCursor: r.NextCursor,
	}
	for _, m := range r.Members {
		out.Members = append(out.Members, toChannelGroupMember(m))
	}
	return out, nil
}

func (c *Client) GroupMember(ctx context.Context, groupID, memberID string) (channel.GroupMember, error) {
	if strings.TrimSpace(groupID) == "" {
		return channel.GroupMember{}, fmt.Errorf("qq api: group_openid is empty")
	}
	if strings.TrimSpace(memberID) == "" {
		return channel.GroupMember{}, fmt.Errorf("qq api: member_openid is empty")
	}
	raw, err := c.do(ctx, http.MethodGet, groupAPIPath(groupID, "/members/"+url.PathEscape(memberID)), nil, nil)
	if err != nil {
		return channel.GroupMember{}, err
	}
	r, err := decodeGroupJSON[groupMemberResponse](raw, "group member")
	if err != nil {
		return channel.GroupMember{}, err
	}
	return toChannelGroupMember(r), nil
}

type groupRestrictResponse struct {
	GlobalRule struct {
		Mode          string `json:"mode"`
		ScheduleRules []struct {
			TaskID  string `json:"task_id"`
			StartAt string `json:"start_at"`
			EndAt   string `json:"end_at"`
			Enabled bool   `json:"enabled"`
		} `json:"schedule_rules"`
		RecurringRules []struct {
			TaskID    string `json:"task_id"`
			Weekdays  []int  `json:"weekdays"`
			StartTime string `json:"start_time"`
			EndTime   string `json:"end_time"`
			Enabled   bool   `json:"enabled"`
		} `json:"recurring_rules"`
	} `json:"global_rule"`
	Members []struct {
		MemberOpenID string `json:"member_openid"`
		MuteExpireAt string `json:"mute_expire_at"`
		Username     string `json:"username"`
		UnionOpenID  string `json:"union_openid"`
	} `json:"members"`
}

func (c *Client) GroupRestrictState(ctx context.Context, groupID string) (channel.GroupRestrictState, error) {
	if strings.TrimSpace(groupID) == "" {
		return channel.GroupRestrictState{}, fmt.Errorf("qq api: group_openid is empty")
	}
	raw, err := c.do(ctx, http.MethodGet, groupAPIPath(groupID, "/restrict_chat_setting"), nil, nil)
	if err != nil {
		return channel.GroupRestrictState{}, err
	}
	r, err := decodeGroupJSON[groupRestrictResponse](raw, "group restrict state")
	if err != nil {
		return channel.GroupRestrictState{}, err
	}
	out := channel.GroupRestrictState{
		GlobalRule: channel.GroupGlobalMuteRule{Mode: r.GlobalRule.Mode},
		Members:    make([]channel.GroupMutedMember, 0, len(r.Members)),
	}
	for _, sr := range r.GlobalRule.ScheduleRules {
		out.GlobalRule.ScheduleRules = append(out.GlobalRule.ScheduleRules, channel.GroupMuteScheduleRule{
			TaskID: sr.TaskID, StartAt: sr.StartAt, EndAt: sr.EndAt, Enabled: sr.Enabled,
		})
	}
	for _, rr := range r.GlobalRule.RecurringRules {
		out.GlobalRule.RecurringRules = append(out.GlobalRule.RecurringRules, channel.GroupMuteRecurringRule{
			TaskID: rr.TaskID, Weekdays: rr.Weekdays, StartTime: rr.StartTime, EndTime: rr.EndTime, Enabled: rr.Enabled,
		})
	}
	for _, m := range r.Members {
		out.Members = append(out.Members, channel.GroupMutedMember{
			MemberOpenID: m.MemberOpenID,
			MuteExpireAt: m.MuteExpireAt,
			Username:     m.Username,
			UnionOpenID:  m.UnionOpenID,
		})
	}
	return out, nil
}

type groupSetMuteMember struct {
	Op           string `json:"op"`
	MemberOpenID string `json:"member_openid"`
	MuteExpireAt string `json:"mute_expire_at"`
}

func (c *Client) SetGroupMembersMute(ctx context.Context, groupID string, ops []channel.GroupMuteOp) error {
	if strings.TrimSpace(groupID) == "" {
		return fmt.Errorf("qq api: group_openid is empty")
	}
	if len(ops) == 0 || len(ops) > groupMuteBatchLimit {
		return fmt.Errorf("qq api: mute ops count %d out of range (1-%d)", len(ops), groupMuteBatchLimit)
	}
	members := make([]groupSetMuteMember, 0, len(ops))
	for _, op := range ops {
		if op.Op != "add" && op.Op != "update" && op.Op != "del" {
			return fmt.Errorf("qq api: invalid mute op %q", op.Op)
		}
		if strings.TrimSpace(op.MemberOpenID) == "" {
			return fmt.Errorf("qq api: mute target member_openid is empty")
		}
		expire := op.MuteExpireAt
		if op.Op == "del" {
			expire = ""
		} else if strings.TrimSpace(expire) == "" {
			return fmt.Errorf("qq api: mute op %q requires mute_expire_at", op.Op)
		}
		members = append(members, groupSetMuteMember{
			Op:           op.Op,
			MemberOpenID: op.MemberOpenID,
			MuteExpireAt: expire,
		})
	}
	_, err := c.do(ctx, http.MethodPost, groupAPIPath(groupID, "/restrict_chat_setting"),
		map[string]any{"members": members}, nil)
	return err
}

func (c *Client) RecallGroupMessage(ctx context.Context, groupID, messageID string) error {
	if strings.TrimSpace(groupID) == "" {
		return fmt.Errorf("qq api: group_openid is empty")
	}
	if strings.TrimSpace(messageID) == "" {
		return fmt.Errorf("qq api: message_id is empty")
	}
	_, err := c.do(ctx, http.MethodDelete, groupAPIPath(groupID, "/messages/"+url.PathEscape(messageID)), nil, nil)
	return err
}

func (c *Client) GroupBlacklist(ctx context.Context, groupID, cursor string, limit int) (channel.GroupBlacklistPage, error) {
	if strings.TrimSpace(groupID) == "" {
		return channel.GroupBlacklistPage{}, fmt.Errorf("qq api: group_openid is empty")
	}
	if limit < 0 || limit > groupBlacklistMaxLimit {
		return channel.GroupBlacklistPage{}, fmt.Errorf("qq api: blacklist limit %d out of range (0-%d)", limit, groupBlacklistMaxLimit)
	}
	q := url.Values{}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := groupAPIPath(groupID, "/member_blacklist")
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	raw, err := c.do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return channel.GroupBlacklistPage{}, err
	}
	var r struct {
		Users []struct {
			UnionOpenID  string `json:"union_openid"`
			MemberOpenID string `json:"member_openid"`
			Username     string `json:"username"`
			BannedAt     string `json:"banned_at"`
			Bot          bool   `json:"bot"`
		} `json:"users"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return channel.GroupBlacklistPage{}, fmt.Errorf("qq api: group blacklist invalid response: %s", truncate(string(raw), 200))
	}
	out := channel.GroupBlacklistPage{
		Users:      make([]channel.GroupBlacklistUser, 0, len(r.Users)),
		NextCursor: r.NextCursor,
	}
	for _, u := range r.Users {
		out.Users = append(out.Users, channel.GroupBlacklistUser{
			UnionOpenID:  u.UnionOpenID,
			MemberOpenID: u.MemberOpenID,
			Username:     u.Username,
			BannedAt:     u.BannedAt,
			Bot:          u.Bot,
		})
	}
	return out, nil
}

func (c *Client) UpdateGroupBlacklist(ctx context.Context, groupID, op string, memberIDs []string) ([]string, error) {
	if strings.TrimSpace(groupID) == "" {
		return nil, fmt.Errorf("qq api: group_openid is empty")
	}
	if op != "add" && op != "del" {
		return nil, fmt.Errorf("qq api: invalid blacklist op %q", op)
	}
	if len(memberIDs) == 0 || len(memberIDs) > groupBlacklistBatchLimit {
		return nil, fmt.Errorf("qq api: blacklist target count %d out of range (1-%d)", len(memberIDs), groupBlacklistBatchLimit)
	}
	for _, id := range memberIDs {
		if strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("qq api: blacklist member_openid is empty")
		}
	}
	raw, err := c.do(ctx, http.MethodPost, groupAPIPath(groupID, "/member_blacklist"), map[string]any{
		"op":             op,
		"member_openids": memberIDs,
	}, nil)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var r struct {
		FailOpenIDs []string `json:"fail_openids"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("qq api: group blacklist op invalid response: %s", truncate(string(raw), 200))
	}
	return r.FailOpenIDs, nil
}

func (a *Adapter) GroupInfo(ctx context.Context, groupID string) (channel.GroupInfo, error) {
	return a.client.GroupInfo(ctx, groupID)
}

func (a *Adapter) GroupBotState(ctx context.Context, groupID string) (channel.GroupBotState, error) {
	return a.client.GroupBotState(ctx, groupID)
}

func (a *Adapter) GroupMembers(ctx context.Context, groupID, cursor string) (channel.GroupMemberPage, error) {
	return a.client.GroupMembers(ctx, groupID, cursor)
}

func (a *Adapter) GroupMember(ctx context.Context, groupID, memberID string) (channel.GroupMember, error) {
	return a.client.GroupMember(ctx, groupID, memberID)
}

func (a *Adapter) GroupRestrictState(ctx context.Context, groupID string) (channel.GroupRestrictState, error) {
	return a.client.GroupRestrictState(ctx, groupID)
}

func (a *Adapter) SetGroupMembersMute(ctx context.Context, groupID string, ops []channel.GroupMuteOp) error {
	return a.client.SetGroupMembersMute(ctx, groupID, ops)
}

func (a *Adapter) RecallGroupMessage(ctx context.Context, groupID, messageID string) error {
	return a.client.RecallGroupMessage(ctx, groupID, messageID)
}

func (a *Adapter) GroupBlacklist(ctx context.Context, groupID, cursor string, limit int) (channel.GroupBlacklistPage, error) {
	return a.client.GroupBlacklist(ctx, groupID, cursor, limit)
}

func (a *Adapter) UpdateGroupBlacklist(ctx context.Context, groupID, op string, memberIDs []string) ([]string, error) {
	return a.client.UpdateGroupBlacklist(ctx, groupID, op, memberIDs)
}
