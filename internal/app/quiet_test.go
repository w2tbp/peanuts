package app

import (
	"strings"
	"testing"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

func TestGroupQuietWindowMergesFragments(t *testing.T) {
	env := newTestEnv(t, func(u string) string {
		base := baseConfigYAML(u)
		quietOff := "rules:\n  quiet_window:\n    idle_ms: 0"
		quietOn := `rules:
  wake:
    enabled: true
    strong: ["akane"]
  quiet_window:
    idle_ms: 30
    empty_shell_ms: 0
    max_wait_ms: 500
    max_fragments: 4`
		return strings.Replace(base, quietOff, quietOn, 1)
	})
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	// Three consecutive fragments from one member: only the first has a wake
	// word, the rest ride the active quietwindow batch via wake's Active check.
	env.adapter.events <- groupEvent("e1", "g1", "u1", "member-u1", "akane 帮我看", false, "gm1")
	env.adapter.events <- groupEvent("e2", "g1", "u1", "member-u1", "这个文件", false, "gm2")
	env.adapter.events <- groupEvent("e3", "g1", "u1", "member-u1", "挺急的", false, "gm3")
	expectNoOutbound(t, env.adapter, 15*time.Millisecond)

	out := waitOutbound(t, env.adapter)
	if out.Text != "回复:akane 帮我看\n这个文件\n挺急的" {
		t.Fatalf("merged reply = %q", out.Text)
	}
	if out.Scope != channel.ScopeGroup || out.PeerID != "g1" {
		t.Fatalf("outbound = %+v", out)
	}
	// Reply anchors on the first fragment's msg_id (DESIGN §5.3).
	if out.ReplyTo == nil || out.ReplyTo.MsgID != "gm1" || out.ReplyTo.Seq != 1 {
		t.Fatalf("reply anchor = %+v, want gm1", out.ReplyTo)
	}
	expectNoOutbound(t, env.adapter, 120*time.Millisecond)

	calls := env.llm.callsCopy()
	if len(calls) != 1 {
		t.Fatalf("llm calls = %d, want 1", len(calls))
	}
	if got := lastUserText(calls[0].Messages); got != "akane 帮我看\n这个文件\n挺急的" {
		t.Fatalf("llm user text = %q", got)
	}

	// Merged turn persisted once as a user row with the joined text.
	groupKey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}
	gsess, err := env.app.sessions.Get(t.Context(), groupKey)
	if err != nil {
		t.Fatalf("group session: %v", err)
	}
	gmsgs, err := env.app.db.RecentMessages(t.Context(), gsess.ID, gsess.Epoch, 50)
	if err != nil {
		t.Fatalf("group messages: %v", err)
	}
	var userRows, assistantRows int
	for _, m := range gmsgs {
		switch m.Role {
		case "user":
			userRows++
			if m.Content != "akane 帮我看\n这个文件\n挺急的" {
				t.Fatalf("user row content = %q", m.Content)
			}
		case "assistant":
			assistantRows++
		}
	}
	if userRows != 1 || assistantRows != 1 {
		t.Fatalf("transcript rows user=%d assistant=%d: %+v", userRows, assistantRows, gmsgs)
	}

	// After the window flushes, a plain group message no longer triggers wake.
	env.adapter.events <- groupEvent("e4", "g1", "u1", "member-u1", "闲聊一句", false, "gm4")
	expectNoOutbound(t, env.adapter, 120*time.Millisecond)

	// Explicit @ still works (it opens a fresh window and replies after idle).
	env.adapter.events <- groupEvent("e5", "g1", "u1", "member-u1", "在吗", true, "gm5")
	out = waitOutbound(t, env.adapter)
	if out.Text != "回复:在吗" {
		t.Fatalf("explicit trigger reply = %q", out.Text)
	}
	if out.ReplyTo == nil || out.ReplyTo.MsgID != "gm5" {
		t.Fatalf("explicit trigger anchor = %+v", out.ReplyTo)
	}
}
