package app

import (
	"context"
	"fmt"

	"peanuts/internal/channel"
	"peanuts/internal/tool"
)

// groupService routes group tool calls to the optional channel.GroupManager
// capability of the adapter that owns the session's channel.
type groupService struct{ a *App }

var _ tool.GroupService = groupService{}

func (g groupService) manager(channelID string) (channel.GroupManager, error) {
	cr := g.a.channelByID(channelID)
	if cr == nil {
		return nil, fmt.Errorf("渠道 %s 未启用或不存在", channelID)
	}
	gm, ok := cr.adapter.(channel.GroupManager)
	if !ok || gm == nil {
		return nil, fmt.Errorf("当前渠道不支持群信息与群管理能力")
	}
	return gm, nil
}

func (g groupService) GroupInfo(ctx context.Context, channelID, groupID string) (channel.GroupInfo, error) {
	m, err := g.manager(channelID)
	if err != nil {
		return channel.GroupInfo{}, err
	}
	return m.GroupInfo(ctx, groupID)
}

func (g groupService) GroupBotState(ctx context.Context, channelID, groupID string) (channel.GroupBotState, error) {
	m, err := g.manager(channelID)
	if err != nil {
		return channel.GroupBotState{}, err
	}
	return m.GroupBotState(ctx, groupID)
}

func (g groupService) GroupMembers(ctx context.Context, channelID, groupID, cursor string) (channel.GroupMemberPage, error) {
	m, err := g.manager(channelID)
	if err != nil {
		return channel.GroupMemberPage{}, err
	}
	return m.GroupMembers(ctx, groupID, cursor)
}

func (g groupService) GroupMember(ctx context.Context, channelID, groupID, memberID string) (channel.GroupMember, error) {
	m, err := g.manager(channelID)
	if err != nil {
		return channel.GroupMember{}, err
	}
	return m.GroupMember(ctx, groupID, memberID)
}

func (g groupService) GroupRestrictState(ctx context.Context, channelID, groupID string) (channel.GroupRestrictState, error) {
	m, err := g.manager(channelID)
	if err != nil {
		return channel.GroupRestrictState{}, err
	}
	return m.GroupRestrictState(ctx, groupID)
}

func (g groupService) SetGroupMembersMute(ctx context.Context, channelID, groupID string, ops []channel.GroupMuteOp) error {
	m, err := g.manager(channelID)
	if err != nil {
		return err
	}
	return m.SetGroupMembersMute(ctx, groupID, ops)
}

func (g groupService) RecallGroupMessage(ctx context.Context, channelID, groupID, messageID string) error {
	m, err := g.manager(channelID)
	if err != nil {
		return err
	}
	return m.RecallGroupMessage(ctx, groupID, messageID)
}

func (g groupService) GroupBlacklist(ctx context.Context, channelID, groupID, cursor string, limit int) (channel.GroupBlacklistPage, error) {
	m, err := g.manager(channelID)
	if err != nil {
		return channel.GroupBlacklistPage{}, err
	}
	return m.GroupBlacklist(ctx, groupID, cursor, limit)
}

func (g groupService) UpdateGroupBlacklist(ctx context.Context, channelID, groupID, op string, memberIDs []string) ([]string, error) {
	m, err := g.manager(channelID)
	if err != nil {
		return nil, err
	}
	return m.UpdateGroupBlacklist(ctx, groupID, op, memberIDs)
}
