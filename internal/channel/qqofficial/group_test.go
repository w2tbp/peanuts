package qqofficial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"peanuts/internal/channel"
)

type groupReq struct {
	method  string
	path    string
	escaped string
	query   string
	body    map[string]any
}

type groupRecorder struct {
	mu   sync.Mutex
	reqs []groupReq
}

func (r *groupRecorder) add(q groupReq) {
	r.mu.Lock()
	r.reqs = append(r.reqs, q)
	r.mu.Unlock()
}

func (r *groupRecorder) list() []groupReq {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]groupReq(nil), r.reqs...)
}

func newGroupClient(t *testing.T, api http.HandlerFunc) (*Client, *groupRecorder) {
	t.Helper()
	var calls atomic.Int32
	rec := &groupRecorder{}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", tokenHandler(&calls))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		rec.add(groupReq{method: r.Method, path: r.URL.Path, escaped: r.URL.EscapedPath(), query: r.URL.RawQuery, body: body})
		api(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ts := NewTokenSource("app1", "secret", srv.URL+"/token", srv.Client())
	return NewClient("app1", srv.URL, ts, srv.Client()), rec
}

func TestGroupInfoAndBotState(t *testing.T) {
	c, rec := newGroupClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/groups/g1/info":
			fmt.Fprint(w, `{"group_openid":"g1","group_name":"测试群","group_finger_memo":"一起聊天","group_class_text":"游戏","group_tags":["技术","闲聊"],"group_member_num":42,"union_group_openid":"ug1","owner_openid":"owner-1","owner_union_openid":"uowner"}`)
		case "/v2/groups/g1/bot_state":
			fmt.Fprint(w, `{"member_openid":"bot-1","joined_at":"2026-01-01T10:00:00+08:00","allow_proactive_msg":true,"recv_msg_setting":"mention_and_context","member_role":"admin","admin_permissions":[{"permission":"recall_others_message","group_authorized":true},{"permission":"remove_member","group_authorized":false}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	info, err := c.GroupInfo(ctx, "g1")
	if err != nil {
		t.Fatalf("GroupInfo: %v", err)
	}
	if info.GroupOpenID != "g1" || info.GroupName != "测试群" || info.GroupFingerMemo != "一起聊天" ||
		info.GroupClassText != "游戏" || len(info.GroupTags) != 2 || info.GroupMemberNum != 42 ||
		info.UnionGroupOpenID != "ug1" || info.OwnerOpenID != "owner-1" || info.OwnerUnionOpenID != "uowner" {
		t.Fatalf("GroupInfo = %+v", info)
	}

	state, err := c.GroupBotState(ctx, "g1")
	if err != nil {
		t.Fatalf("GroupBotState: %v", err)
	}
	if state.MemberOpenID != "bot-1" || state.JoinedAt != "2026-01-01T10:00:00+08:00" || !state.AllowProactiveMsg ||
		state.RecvMsgSetting != "mention_and_context" || state.MemberRole != "admin" || len(state.AdminPermissions) != 2 ||
		state.AdminPermissions[0].Permission != "recall_others_message" || !state.AdminPermissions[0].GroupAuthorized ||
		state.AdminPermissions[1].Permission != "remove_member" || state.AdminPermissions[1].GroupAuthorized {
		t.Fatalf("GroupBotState = %+v", state)
	}

	reqs := rec.list()
	if len(reqs) != 2 || reqs[0].method != http.MethodGet || reqs[0].path != "/v2/groups/g1/info" ||
		reqs[1].method != http.MethodGet || reqs[1].path != "/v2/groups/g1/bot_state" {
		t.Fatalf("requests = %+v", reqs)
	}

	if _, err := c.GroupInfo(ctx, " "); err == nil {
		t.Fatal("GroupInfo empty group should fail")
	}
	if _, err := c.GroupBotState(ctx, ""); err == nil {
		t.Fatal("GroupBotState empty group should fail")
	}
	if len(rec.list()) != 2 {
		t.Fatalf("invalid calls reached server: %+v", rec.list())
	}
}

func TestGroupMembersAndMember(t *testing.T) {
	c, rec := newGroupClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/groups/g1/members":
			fmt.Fprint(w, `{"members":[{"member_openid":"m1","username":"小明","member_role":"owner","bot":false,"joined_at":"2026-01-01T00:00:00+08:00","union_openid":"u1"},{"member_openid":"b1","username":"peanuts","member_role":"admin","bot":true}],"next_cursor":"cur/2"}`)
		case "/v2/groups/g1/members/m_1":
			fmt.Fprint(w, `{"member_openid":"m_1","username":"小红","member_role":"member","bot":false,"joined_at":"2026-02-02T00:00:00+08:00","union_openid":"u2"}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	page, err := c.GroupMembers(ctx, "g1", "")
	if err != nil {
		t.Fatalf("GroupMembers: %v", err)
	}
	if len(page.Members) != 2 || page.NextCursor != "cur/2" {
		t.Fatalf("page = %+v", page)
	}
	if page.Members[0].MemberOpenID != "m1" || page.Members[0].Username != "小明" || page.Members[0].MemberRole != "owner" ||
		page.Members[0].Bot || page.Members[0].UnionOpenID != "u1" || !page.Members[1].Bot {
		t.Fatalf("members = %+v", page.Members)
	}

	page2, err := c.GroupMembers(ctx, "g1", "cur/2")
	if err != nil {
		t.Fatalf("GroupMembers cursor: %v", err)
	}
	if len(page2.Members) != 2 {
		t.Fatalf("page2 = %+v", page2)
	}

	m, err := c.GroupMember(ctx, "g1", "m_1")
	if err != nil {
		t.Fatalf("GroupMember: %v", err)
	}
	if m.MemberOpenID != "m_1" || m.Username != "小红" || m.MemberRole != "member" || m.UnionOpenID != "u2" {
		t.Fatalf("member = %+v", m)
	}

	reqs := rec.list()
	if len(reqs) != 3 {
		t.Fatalf("requests = %+v", reqs)
	}
	if reqs[0].method != http.MethodGet || reqs[0].path != "/v2/groups/g1/members" || reqs[0].query != "" {
		t.Fatalf("first members req = %+v", reqs[0])
	}
	if reqs[1].path != "/v2/groups/g1/members" || reqs[1].query != "cursor=cur%2F2" {
		t.Fatalf("cursor req = %+v", reqs[1])
	}
	if reqs[2].path != "/v2/groups/g1/members/m_1" {
		t.Fatalf("member req = %+v", reqs[2])
	}

	if _, err := c.GroupMembers(ctx, "", ""); err == nil {
		t.Fatal("GroupMembers empty group should fail")
	}
	if _, err := c.GroupMember(ctx, "g1", " "); err == nil {
		t.Fatal("GroupMember empty member should fail")
	}
	if len(rec.list()) != 3 {
		t.Fatalf("invalid calls reached server: %+v", rec.list())
	}
}

func TestGroupRestrictStateAndMute(t *testing.T) {
	c, rec := newGroupClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v2/groups/g1/restrict_chat_setting":
			fmt.Fprint(w, `{"global_rule":{"mode":"schedule","schedule_rules":[{"task_id":"t1","start_at":"2026-01-01T00:00:00+08:00","end_at":"2026-01-01T12:00:00+08:00","enabled":true}],"recurring_rules":[{"task_id":"t2","weekdays":[1,7],"start_time":"23:00","end_time":"06:00","enabled":false}]},"members":[{"member_openid":"m1","mute_expire_at":"2026-01-02T00:00:00+08:00","username":"小明","union_openid":"u1"}]}`)
		case "POST /v2/groups/g1/restrict_chat_setting":
			fmt.Fprint(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	state, err := c.GroupRestrictState(ctx, "g1")
	if err != nil {
		t.Fatalf("GroupRestrictState: %v", err)
	}
	if state.GlobalRule.Mode != "schedule" || len(state.GlobalRule.ScheduleRules) != 1 ||
		state.GlobalRule.ScheduleRules[0].TaskID != "t1" || !state.GlobalRule.ScheduleRules[0].Enabled ||
		len(state.GlobalRule.RecurringRules) != 1 || len(state.GlobalRule.RecurringRules[0].Weekdays) != 2 ||
		state.GlobalRule.RecurringRules[0].Weekdays[1] != 7 || state.GlobalRule.RecurringRules[0].StartTime != "23:00" ||
		len(state.Members) != 1 || state.Members[0].MemberOpenID != "m1" || state.Members[0].Username != "小明" {
		t.Fatalf("restrict state = %+v", state)
	}

	ops := []channel.GroupMuteOp{
		{Op: "add", MemberOpenID: "m1", MuteExpireAt: "2026-01-02T00:00:00Z"},
		{Op: "update", MemberOpenID: "m2", MuteExpireAt: "2026-01-02T00:00:00Z"},
		{Op: "del", MemberOpenID: "m3", MuteExpireAt: "ignored"},
	}
	if err := c.SetGroupMembersMute(ctx, "g1", ops); err != nil {
		t.Fatalf("SetGroupMembersMute: %v", err)
	}
	reqs := rec.list()
	if len(reqs) != 2 || reqs[1].method != http.MethodPost || reqs[1].path != "/v2/groups/g1/restrict_chat_setting" {
		t.Fatalf("requests = %+v", reqs)
	}
	members, ok := reqs[1].body["members"].([]any)
	if !ok || len(members) != 3 {
		t.Fatalf("mute body = %+v", reqs[1].body)
	}
	want := []struct {
		op, id, expire string
	}{
		{"add", "m1", "2026-01-02T00:00:00Z"},
		{"update", "m2", "2026-01-02T00:00:00Z"},
		{"del", "m3", ""},
	}
	for i, w := range want {
		m := members[i].(map[string]any)
		if m["op"] != w.op || m["member_openid"] != w.id || m["mute_expire_at"] != w.expire {
			t.Errorf("member[%d] = %+v, want %+v", i, m, w)
		}
	}

	many := make([]channel.GroupMuteOp, 21)
	for i := range many {
		many[i] = channel.GroupMuteOp{Op: "add", MemberOpenID: fmt.Sprintf("m%d", i), MuteExpireAt: "2026-01-02T00:00:00Z"}
	}
	if err := c.SetGroupMembersMute(ctx, "g1", nil); err == nil {
		t.Fatal("empty ops should fail")
	}
	if err := c.SetGroupMembersMute(ctx, "g1", many); err == nil {
		t.Fatal("21 ops should fail")
	}
	if err := c.SetGroupMembersMute(ctx, "g1", []channel.GroupMuteOp{{Op: "kick", MemberOpenID: "m1", MuteExpireAt: "x"}}); err == nil {
		t.Fatal("invalid op should fail")
	}
	if err := c.SetGroupMembersMute(ctx, "g1", []channel.GroupMuteOp{{Op: "add", MemberOpenID: "m1"}}); err == nil {
		t.Fatal("add without expire should fail")
	}
	if err := c.SetGroupMembersMute(ctx, "g1", []channel.GroupMuteOp{{Op: "add", MuteExpireAt: "x"}}); err == nil {
		t.Fatal("empty member id should fail")
	}
	if err := c.SetGroupMembersMute(ctx, "", ops); err == nil {
		t.Fatal("empty group should fail")
	}
	if len(rec.list()) != 2 {
		t.Fatalf("invalid mute calls reached server: %+v", rec.list())
	}
}

func TestGroupRecallMessage(t *testing.T) {
	c, rec := newGroupClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/groups/g1/messages/msg_1":
			w.WriteHeader(http.StatusOK)
		case "/v2/groups/g1/messages/msg_old":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"code":40064004,"message":"消息已过期"}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	if err := c.RecallGroupMessage(ctx, "g1", "msg_1"); err != nil {
		t.Fatalf("RecallGroupMessage: %v", err)
	}
	err := c.RecallGroupMessage(ctx, "g1", "msg_old")
	if err == nil {
		t.Fatal("expected error for expired message")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err type = %T (%v)", err, err)
	}
	if apiErr.ErrorCode() != 40064004 || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("apiErr = %+v", apiErr)
	}

	reqs := rec.list()
	if len(reqs) != 2 || reqs[0].method != http.MethodDelete || reqs[0].path != "/v2/groups/g1/messages/msg_1" ||
		reqs[1].method != http.MethodDelete || reqs[1].path != "/v2/groups/g1/messages/msg_old" {
		t.Fatalf("requests = %+v", reqs)
	}
	if err := c.RecallGroupMessage(ctx, "", "msg_1"); err == nil {
		t.Fatal("empty group should fail")
	}
	if err := c.RecallGroupMessage(ctx, "g1", " "); err == nil {
		t.Fatal("empty message id should fail")
	}
	if len(rec.list()) != 2 {
		t.Fatalf("invalid recalls reached server: %+v", rec.list())
	}
}

func TestGroupBlacklist(t *testing.T) {
	c, rec := newGroupClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v2/groups/g1/member_blacklist":
			fmt.Fprint(w, `{"users":[{"union_openid":"u1","member_openid":"m1","username":"捣乱者","banned_at":"2026-01-01T00:00:00+08:00","bot":false}],"next_cursor":"next1"}`)
		case "POST /v2/groups/g1/member_blacklist":
			fmt.Fprint(w, `{"fail_openids":["m2"]}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	page, err := c.GroupBlacklist(ctx, "g1", "", 0)
	if err != nil {
		t.Fatalf("GroupBlacklist: %v", err)
	}
	if len(page.Users) != 1 || page.Users[0].MemberOpenID != "m1" || page.Users[0].Username != "捣乱者" ||
		page.Users[0].UnionOpenID != "u1" || page.NextCursor != "next1" {
		t.Fatalf("blacklist page = %+v", page)
	}
	if _, err := c.GroupBlacklist(ctx, "g1", "c1", 50); err != nil {
		t.Fatalf("GroupBlacklist with query: %v", err)
	}

	fail, err := c.UpdateGroupBlacklist(ctx, "g1", "add", []string{"m1", "m2"})
	if err != nil {
		t.Fatalf("UpdateGroupBlacklist add: %v", err)
	}
	if len(fail) != 1 || fail[0] != "m2" {
		t.Fatalf("fail_openids = %v", fail)
	}
	fail, err = c.UpdateGroupBlacklist(ctx, "g1", "del", []string{"m3"})
	if err != nil || len(fail) != 1 || fail[0] != "m2" {
		t.Fatalf("UpdateGroupBlacklist del = %v, %v", fail, err)
	}

	reqs := rec.list()
	if len(reqs) != 4 {
		t.Fatalf("requests = %+v", reqs)
	}
	if reqs[0].query != "" || reqs[1].query != "cursor=c1&limit=50" {
		t.Fatalf("blacklist queries = %+v", reqs)
	}
	if reqs[2].method != http.MethodPost || reqs[2].body["op"] != "add" {
		t.Fatalf("blacklist add req = %+v", reqs[2])
	}
	ids, ok := reqs[2].body["member_openids"].([]any)
	if !ok || len(ids) != 2 || ids[0] != "m1" || ids[1] != "m2" {
		t.Fatalf("blacklist add ids = %+v", reqs[2].body)
	}
	if reqs[3].body["op"] != "del" {
		t.Fatalf("blacklist del req = %+v", reqs[3])
	}

	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf("m%d", i)
	}
	if _, err := c.GroupBlacklist(ctx, "g1", "", 101); err == nil {
		t.Fatal("limit 101 should fail")
	}
	if _, err := c.UpdateGroupBlacklist(ctx, "g1", "kick", []string{"m1"}); err == nil {
		t.Fatal("invalid blacklist op should fail")
	}
	if _, err := c.UpdateGroupBlacklist(ctx, "g1", "add", nil); err == nil {
		t.Fatal("empty blacklist targets should fail")
	}
	if _, err := c.UpdateGroupBlacklist(ctx, "g1", "add", many); err == nil {
		t.Fatal("21 blacklist targets should fail")
	}
	if _, err := c.UpdateGroupBlacklist(ctx, "g1", "add", []string{" "}); err == nil {
		t.Fatal("blank blacklist target should fail")
	}
	if _, err := c.UpdateGroupBlacklist(ctx, "", "add", []string{"m1"}); err == nil {
		t.Fatal("empty group should fail")
	}
	if len(rec.list()) != 4 {
		t.Fatalf("invalid blacklist calls reached server: %+v", rec.list())
	}
}

func TestGroupBlacklistEmptyPostResponse(t *testing.T) {
	c, _ := newGroupClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v2/groups/g1/member_blacklist" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	})
	fail, err := c.UpdateGroupBlacklist(context.Background(), "g1", "del", []string{"m1"})
	if err != nil || len(fail) != 0 {
		t.Fatalf("empty 2xx blacklist response = %v, %v", fail, err)
	}
}

func TestAdapterGroupDelegation(t *testing.T) {
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/token", tokenHandler(&calls))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v2/groups/g1/info":
			fmt.Fprint(w, `{"group_openid":"g1","group_name":"适配器群","group_member_num":3}`)
		case "DELETE /v2/groups/g1/messages/msg_1":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	a := NewAdapter(Options{
		ChannelID:  "qq-main",
		AppID:      "app1",
		AppSecret:  "secret",
		BaseURL:    srv.URL,
		TokenURL:   srv.URL + "/token",
		HTTPClient: srv.Client(),
		Logger:     discardLogger(),
	})
	var gm channel.GroupManager = a
	info, err := gm.GroupInfo(context.Background(), "g1")
	if err != nil || info.GroupName != "适配器群" || info.GroupMemberNum != 3 {
		t.Fatalf("adapter GroupInfo = %+v, %v", info, err)
	}
	if err := gm.RecallGroupMessage(context.Background(), "g1", "msg_1"); err != nil {
		t.Fatalf("adapter RecallGroupMessage: %v", err)
	}
}
