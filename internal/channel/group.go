package channel

import "context"

// GroupInfo is the basic information of one group chat.
type GroupInfo struct {
	GroupOpenID      string
	GroupName        string
	GroupFingerMemo  string
	GroupClassText   string
	GroupTags        []string
	GroupMemberNum   int
	UnionGroupOpenID string
	OwnerOpenID      string
	OwnerUnionOpenID string
}

// GroupBotPermission is one administrator permission item of the bot inside
// a group. Permission values: remove_member, recall_others_message,
// at_all_members.
type GroupBotPermission struct {
	Permission      string
	GroupAuthorized bool
}

// GroupBotState is the bot's own membership state inside one group.
type GroupBotState struct {
	MemberOpenID      string
	JoinedAt          string
	AllowProactiveMsg bool
	RecvMsgSetting    string // all | only_mention | mention_and_context
	MemberRole        string // member | owner | admin
	AdminPermissions  []GroupBotPermission
}

// GroupMember is one member of a group.
type GroupMember struct {
	MemberOpenID string
	Username     string
	MemberRole   string // member | owner | admin
	Bot          bool
	JoinedAt     string
	UnionOpenID  string
}

// GroupMemberPage is one page of group members (at most 30 per page).
type GroupMemberPage struct {
	Members    []GroupMember
	NextCursor string
}

// GroupMuteOp is one member mute operation. Op is add, update or del;
// MuteExpireAt is an RFC3339 timestamp and is ignored (sent empty) for del.
type GroupMuteOp struct {
	Op           string
	MemberOpenID string
	MuteExpireAt string
}

// GroupMuteScheduleRule is a one-off global mute rule.
type GroupMuteScheduleRule struct {
	TaskID  string
	StartAt string
	EndAt   string
	Enabled bool
}

// GroupMuteRecurringRule is a recurring weekly global mute rule.
type GroupMuteRecurringRule struct {
	TaskID    string
	Weekdays  []int
	StartTime string
	EndTime   string
	Enabled   bool
}

// GroupGlobalMuteRule is the group-wide mute rule of a group. Mode is none,
// always or schedule.
type GroupGlobalMuteRule struct {
	Mode           string
	ScheduleRules  []GroupMuteScheduleRule
	RecurringRules []GroupMuteRecurringRule
}

// GroupMutedMember is one currently muted member.
type GroupMutedMember struct {
	MemberOpenID string
	MuteExpireAt string
	Username     string
	UnionOpenID  string
}

// GroupRestrictState is the group mute state: the global rule plus currently
// muted members.
type GroupRestrictState struct {
	GlobalRule GroupGlobalMuteRule
	Members    []GroupMutedMember
}

// GroupBlacklistUser is one entry of a group blacklist.
type GroupBlacklistUser struct {
	UnionOpenID  string
	MemberOpenID string
	Username     string
	BannedAt     string
	Bot          bool
}

// GroupBlacklistPage is one page of a group blacklist.
type GroupBlacklistPage struct {
	Users      []GroupBlacklistUser
	NextCursor string
}

// GroupManager is an optional adapter capability for group info and
// management. Adapters for platforms without group support simply do not
// implement it; upper layers report the capability as unavailable.
type GroupManager interface {
	GroupInfo(ctx context.Context, groupID string) (GroupInfo, error)
	GroupBotState(ctx context.Context, groupID string) (GroupBotState, error)
	GroupMembers(ctx context.Context, groupID, cursor string) (GroupMemberPage, error)
	GroupMember(ctx context.Context, groupID, memberID string) (GroupMember, error)
	GroupRestrictState(ctx context.Context, groupID string) (GroupRestrictState, error)
	SetGroupMembersMute(ctx context.Context, groupID string, ops []GroupMuteOp) error
	RecallGroupMessage(ctx context.Context, groupID, messageID string) error
	GroupBlacklist(ctx context.Context, groupID, cursor string, limit int) (GroupBlacklistPage, error)
	UpdateGroupBlacklist(ctx context.Context, groupID, op string, memberIDs []string) (failOpenIDs []string, err error)
}
