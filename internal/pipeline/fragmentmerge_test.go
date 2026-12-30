package pipeline

import (
	"encoding/base64"
	"strings"
	"testing"

	"peanuts/internal/channel"
)

func fmMsg(id, group, sender, senderName, text string, atts ...channel.Attachment) *Message {
	ev := groupEvent(id, group, sender, text, false)
	ev.SenderName = senderName
	ev.Attachments = atts
	return &Message{Ev: ev, ReceivedAt: baseTime}
}

func TestMergeFragmentsSingleUnchanged(t *testing.T) {
	only := fmMsg("a", "g1", "u1", "甲", "  就一句话  ")
	only.TriggerText = "  就一句话  "
	got := MergeFragments([]*Message{only})
	if got != only {
		t.Fatal("single fragment must be returned as-is")
	}
	if only.Fragments != nil {
		t.Fatalf("single fragment must not get a fragment view: %+v", only.Fragments)
	}
	if only.Ev.Text != "  就一句话  " || only.TriggerText != "  就一句话  " {
		t.Fatalf("single fragment mutated: %+v", only.Ev.Text)
	}
	if MergeFragments(nil) != nil {
		t.Fatal("empty batch must return nil")
	}
}

func TestMergeFragmentsSurvivorAndViews(t *testing.T) {
	a := fmMsg("a", "g1", "u1", "阿肥", "  第一片  ")
	b := fmMsg("b", "g1", "u1", "阿肥", "第二片")
	c := fmMsg("c", "g1", "u1", "", "第三片")

	got := MergeFragments([]*Message{a, b, c})
	if got != c {
		t.Fatal("survivor must be the last fragment")
	}
	if len(c.Fragments) != 3 {
		t.Fatalf("fragments = %+v", c.Fragments)
	}
	wantTexts := []string{"第一片", "第二片", "第三片"}
	for i, v := range c.Fragments {
		if v.Text != wantTexts[i] || v.SenderID != "u1" {
			t.Errorf("view[%d] = %+v", i, v)
		}
	}
	if c.Fragments[0].SenderName != "阿肥" || c.Fragments[2].SenderName != "" {
		t.Errorf("sender names = %+v", c.Fragments)
	}
	if c.TriggerText != "第一片\n第二片\n第三片" || c.Ev.Text != c.TriggerText {
		t.Fatalf("trigger text = %q / %q", c.TriggerText, c.Ev.Text)
	}
}

func TestMergeFragmentsSkipsEmptyText(t *testing.T) {
	a := fmMsg("a", "g1", "u1", "", "一")
	b := fmMsg("b", "g1", "u1", "", "")
	c := fmMsg("c", "g1", "u1", "", "三")
	MergeFragments([]*Message{a, b, c})
	if c.TriggerText != "一\n三" {
		t.Fatalf("trigger text = %q", c.TriggerText)
	}
	if len(c.Fragments) != 3 || c.Fragments[1].Text != "" {
		t.Fatalf("views = %+v", c.Fragments)
	}
}

func TestMergeFragmentsAttachmentsAggregated(t *testing.T) {
	a := fmMsg("a", "g1", "u1", "", "看这个", channel.Attachment{Kind: "image", Filename: "a.jpg"})
	b := fmMsg("b", "g1", "u1", "", "", channel.Attachment{Kind: "image", Filename: "b.jpg"}, channel.Attachment{Kind: "image", Filename: "c.jpg"})
	c := fmMsg("c", "g1", "u1", "", "嗯", channel.Attachment{Kind: "image", Filename: "d.jpg"})
	MergeFragments([]*Message{a, b, c})
	var names []string
	for _, att := range c.Ev.Attachments {
		names = append(names, att.Filename)
	}
	if got := strings.Join(names, ","); got != "a.jpg,b.jpg,c.jpg,d.jpg" {
		t.Fatalf("attachments = %s", got)
	}

	x := fmMsg("x", "g1", "u1", "", "一")
	y := fmMsg("y", "g1", "u1", "", "二")
	MergeFragments([]*Message{x, y})
	if y.Ev.Attachments != nil {
		t.Fatalf("no attachments must stay nil, got %+v", y.Ev.Attachments)
	}
}

func TestMergeFragmentsAnchorsFirstFragment(t *testing.T) {
	a := fmMsg("a", "g1", "u1", "", "第一片")
	b := fmMsg("b", "g1", "u1", "", "第二片")
	MergeFragments([]*Message{a, b})
	if b.ReplyRef == nil || b.ReplyRef.MsgID != "pm-a" {
		t.Fatalf("reply anchor = %+v, want first fragment pm-a", b.ReplyRef)
	}
	if b.Ev.ReplyRef == nil || b.Ev.ReplyRef.MsgID != "pm-b" {
		t.Fatalf("survivor event reply ref mutated: %+v", b.Ev.ReplyRef)
	}

	// Explicit ReplyRef on the first fragment wins over Ev.ReplyRef.
	a2 := fmMsg("a2", "g1", "u1", "", "第一片")
	a2.ReplyRef = &channel.ReplyRef{MsgID: "explicit-anchor", EventID: "ev-1"}
	b2 := fmMsg("b2", "g1", "u1", "", "第二片")
	MergeFragments([]*Message{a2, b2})
	if b2.ReplyRef == nil || b2.ReplyRef.MsgID != "explicit-anchor" {
		t.Fatalf("explicit anchor = %+v", b2.ReplyRef)
	}
}

func TestMergeFragmentsAbsorbsEarlyHistory(t *testing.T) {
	a := fmMsg("a", "g1", "u1", "", "第一片")
	b := fmMsg("b", "g1", "u1", "", "第二片")
	c := fmMsg("c", "g1", "u1", "", "第三片")
	c.History = []HistoryItem{
		{SenderID: "u1", MsgID: "pm-a", Text: "第一片"},
		{SenderID: "u1", MsgID: "pm-b", Text: "第二片"},
		{SenderID: "u2", MsgID: "older", Text: "更早的一句"},
	}
	MergeFragments([]*Message{a, b, c})
	if len(c.History) != 1 || c.History[0].MsgID != "older" {
		t.Fatalf("survivor history = %+v, want only older", c.History)
	}
}

func TestSanitizeHistoryContent(t *testing.T) {
	ext := base64.StdEncoding.EncodeToString([]byte(`{"text":"微笑"}`))
	raw := `<faceType=1,faceId="14",ext="` + ext + `"> 你好 [<face,id=5/>] 世界`
	if got := sanitizeHistoryContent(raw); got != "【表情: 微笑】 你好  世界" {
		t.Fatalf("sanitize = %q", got)
	}
	if got := sanitizeHistoryContent(`<faceType=1,faceId="14",ext="!!!notbase64">x`); got != "x" {
		t.Fatalf("bad base64 = %q", got)
	}
	badJSON := base64.StdEncoding.EncodeToString([]byte(`not-json`))
	if got := sanitizeHistoryContent(`<faceType=1,faceId="14",ext="` + badJSON + `">x`); got != "x" {
		t.Fatalf("bad json = %q", got)
	}
	emptyExt := base64.StdEncoding.EncodeToString([]byte(`{"text":""}`))
	if got := sanitizeHistoryContent(`<faceType=1,faceId="14",ext="` + emptyExt + `">x`); got != "x" {
		t.Fatalf("empty face text = %q", got)
	}
	if got := cleanFragmentText("  <@!10000> 帮我看 [<face,id=5/>] 这张  "); got != "帮我看  这张" {
		t.Fatalf("cleanFragmentText = %q", got)
	}
}
