package app

import (
	"encoding/base64"
	"strings"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

func TestGroupHistoryContextSanitizedWithAttachments(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := t.Context()

	ext := base64.StdEncoding.EncodeToString([]byte(`{"text":"微笑"}`))
	chat := groupEvent("e1", "g1", "u2", "member-u2", `<faceType=1,faceId="14",ext="`+ext+`"> 看图 [<face,id=5/>]`, false, "gm1")
	chat.Attachments = []channel.Attachment{
		{Kind: "image", URL: "https://example.invalid/a.jpg"},
		{Kind: "file", Filename: "report.pdf", Size: 2048},
	}
	env.adapter.events <- chat
	env.adapter.events <- groupEvent("e2", "g1", "u1", "member-u1", "在吗", true, "gm2")
	out := waitOutbound(t, env.adapter)
	if out.Text != "回复:在吗" {
		t.Fatalf("group reply = %q", out.Text)
	}

	want := "【表情: 微笑】 看图\n[图片]\n[文件: report.pdf (2.0 KB)]"
	groupKey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}
	gsess, err := env.app.sessions.Get(ctx, groupKey)
	if err != nil {
		t.Fatalf("group session: %v", err)
	}
	gmsgs, err := env.app.db.RecentMessages(ctx, gsess.ID, gsess.Epoch, 20)
	if err != nil {
		t.Fatalf("group messages: %v", err)
	}
	if len(gmsgs) != 3 || gmsgs[0].Role != "context" || gmsgs[0].Content != want {
		t.Fatalf("context row = %+v, want content %q", gmsgs, want)
	}

	calls := env.llm.callsCopy()
	if len(calls) != 1 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	seen := false
	for _, m := range calls[0].Messages {
		if m.Role == "user" && strings.Contains(m.text(), "[群聊背景] member-u2："+want) {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("group turn missing sanitized history with attachments: %+v", calls[0].Messages)
	}
}
