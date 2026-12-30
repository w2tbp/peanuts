package pipeline

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"

	"peanuts/internal/channel"
)

// FragmentView is one fragment of a merged quietwindow batch, in arrival order.
type FragmentView struct {
	SenderID   string
	SenderName string
	Text       string
}

var reFaceExt = regexp.MustCompile(`<faceType=\d+,faceId="[^"]*",ext="([^"]*)">`)

// sanitizeHistoryContent strips QQ face markup from a plain-text copy of a
// message. New-style tags carry their label as base64 JSON in ext; old-style
// [<face,id=N/>] tags are removed outright (ported from akane history-buffer).
func sanitizeHistoryContent(content string) string {
	out := reFaceExt.ReplaceAllStringFunc(content, func(tag string) string {
		m := reFaceExt.FindStringSubmatch(tag)
		if len(m) < 2 {
			return ""
		}
		if text := decodeFaceText(m[1]); text != "" {
			return "【表情: " + text + "】"
		}
		return ""
	})
	out = reFaceTag1.ReplaceAllString(out, "")
	return strings.TrimSpace(out)
}

func decodeFaceText(ext string) string {
	raw := strings.TrimSpace(ext)
	if raw == "" {
		return ""
	}
	dec, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		dec, err = base64.RawStdEncoding.DecodeString(raw)
	}
	if err != nil {
		return ""
	}
	var payload struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(dec, &payload) != nil {
		return ""
	}
	return payload.Text
}

// cleanFragmentText removes @ markers and face tags before a fragment's text
// enters the merged prompt or fragment view.
func cleanFragmentText(content string) string {
	return sanitizeHistoryContent(reAtMarker.ReplaceAllString(content, ""))
}

func effectiveReplyRef(m *Message) *channel.ReplyRef {
	if m.ReplyRef != nil {
		return m.ReplyRef
	}
	return m.Ev.ReplyRef
}

func messageMsgID(m *Message) string {
	if ref := effectiveReplyRef(m); ref != nil {
		return ref.MsgID
	}
	return ""
}

// MergeFragments folds a quietwindow batch into one message. A single-fragment
// batch is returned unchanged without a fragment view. Multi-fragment batches
// keep the last fragment as survivor, clean and join every fragment's text in
// arrival order, aggregate attachments in arrival order, anchor the reply on
// the first fragment's message id (DESIGN §5.3), and drop absorbed early
// fragments from the survivor's history snapshot.
func MergeFragments(held []*Message) *Message {
	if len(held) == 0 {
		return nil
	}
	if len(held) == 1 {
		return held[0]
	}
	survivor := held[len(held)-1]
	views := make([]FragmentView, 0, len(held))
	parts := make([]string, 0, len(held))
	absorbed := make(map[string]struct{})
	var atts []channel.Attachment
	for i, m := range held {
		text := strings.TrimSpace(cleanFragmentText(m.Ev.Text))
		views = append(views, FragmentView{
			SenderID:   m.Ev.SenderID,
			SenderName: m.Ev.SenderName,
			Text:       text,
		})
		if text != "" {
			parts = append(parts, text)
		}
		atts = append(atts, m.Ev.Attachments...)
		if i < len(held)-1 {
			if id := messageMsgID(m); id != "" {
				absorbed[id] = struct{}{}
			}
		}
	}
	joined := strings.Join(parts, "\n")
	survivor.Fragments = views
	survivor.Ev.Text = joined
	survivor.TriggerText = joined
	if len(atts) > 0 {
		survivor.Ev.Attachments = atts
	}
	if anchor := effectiveReplyRef(held[0]); anchor != nil {
		survivor.ReplyRef = anchor.Clone()
	}
	if len(absorbed) > 0 && len(survivor.History) > 0 {
		filtered := make([]HistoryItem, 0, len(survivor.History))
		for _, it := range survivor.History {
			if _, ok := absorbed[it.MsgID]; ok {
				continue
			}
			filtered = append(filtered, it)
		}
		survivor.History = filtered
	}
	return survivor
}

// FragmentMerge is the chain stage after quietwindow. Merging itself happens in
// MergeFragments when a quietwindow batch flushes; with quietwindow disabled
// this stage passes the message straight through (chain order is unchanged).
type FragmentMerge struct{}

func NewFragmentMerge() *FragmentMerge { return &FragmentMerge{} }

func (*FragmentMerge) Name() string { return "fragmentmerge" }

func (*FragmentMerge) Handle(ctx context.Context, m *Message, next Next) error {
	return next(ctx, m)
}
