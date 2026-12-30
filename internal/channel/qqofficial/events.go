package qqofficial

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"peanuts/internal/channel"
)

type dispatchFrame struct {
	Op int             `json:"op"`
	S  *int64          `json:"s"`
	T  string          `json:"t"`
	D  json.RawMessage `json:"d"`
}

type msgAuthor struct {
	ID           string `json:"id"`
	UserOpenid   string `json:"user_openid"`
	MemberOpenid string `json:"member_openid"`
	UnionOpenid  string `json:"union_openid"`
	Username     string `json:"username"`
}

type msgAttachment struct {
	ContentType  string `json:"content_type"`
	Filename     string `json:"filename"`
	Size         int64  `json:"size"`
	URL          string `json:"url"`
	ASRReferText string `json:"asr_refer_text"`
	VoiceWavURL  string `json:"voice_wav_url"`
}

type messageEvent struct {
	ID          string          `json:"id"`
	Content     string          `json:"content"`
	GroupOpenid string          `json:"group_openid"`
	Author      msgAuthor       `json:"author"`
	Attachments []msgAttachment `json:"attachments"`
	Mentions    []struct {
		ID       string `json:"id"`
		Nickname string `json:"nickname"`
		Username string `json:"username"`
		IsYou    bool   `json:"is_you"`
		Bot      bool   `json:"bot"`
	} `json:"mentions"`
	MessageReference *struct {
		MessageID string `json:"message_id"`
	} `json:"message_reference"`
	MessageScene *messageScene `json:"message_scene"`
}

type messageScene struct {
	Source string   `json:"source"`
	Ext    []string `json:"ext"`
}

// sceneMsgIdx extracts msg_idx (REFIDX_...) from message_scene.ext entries of
// the form "key=value".
func sceneMsgIdx(scene *messageScene) string {
	if scene == nil {
		return ""
	}
	for _, item := range scene.Ext {
		k, v, ok := strings.Cut(item, "=")
		if ok && strings.TrimSpace(k) == "msg_idx" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

type interactionEvent struct {
	ID                string          `json:"id"`
	Type              int             `json:"type"`
	UserOpenid        string          `json:"user_openid"`
	GroupOpenid       string          `json:"group_openid"`
	GroupMemberOpenid string          `json:"group_member_openid"`
	Data              json.RawMessage `json:"data"`
}

type interactionData struct {
	Type       int    `json:"type"`
	ButtonData string `json:"button_data"`
	Resolved   *struct {
		ButtonData string `json:"button_data"`
		ButtonID   string `json:"button_id"`
	} `json:"resolved"`
}

type noticeEvent struct {
	ID             string `json:"id"`
	GroupOpenid    string `json:"group_openid"`
	UserOpenid     string `json:"user_openid"`
	OpMemberOpenid string `json:"op_member_openid"`
	MemberOpenid   string `json:"member_openid"`
}

var noticeEvents = map[string]bool{
	"GROUP_ADD_ROBOT":                true,
	"GROUP_DEL_ROBOT":                true,
	"GROUP_BOT_RECV_SCOPE_CHANGE":    true,
	"GROUP_BOT_PROACTIVE_MSG_CHANGE": true,
	"GROUP_MEMBER_ADD":               true,
	"GROUP_MEMBER_REMOVE":            true,
	"GROUP_JOIN_REQUEST":             true,
	"GROUP_MEMBER_ROLE_CHANGE":       true,
	"GROUP_BOT_PERMISSION_CHANGE":    true,
	"FRIEND_ADD":                     true,
	"FRIEND_DEL":                     true,
	"C2C_MSG_REJECT":                 true,
	"C2C_MSG_RECEIVE":                true,
	"SUBSCRIBE_MESSAGE_STATUS":       true,
}

// normalizeDispatch maps a QQ dispatch frame to the normalized channel.Event.
// It returns false for events that do not map to an inbound event (unknown
// types or lifecycle events handled by the gateway).
func normalizeDispatch(channelID string, frame dispatchFrame, now time.Time) (channel.Event, bool) {
	switch frame.T {
	case "C2C_MESSAGE_CREATE":
		var d messageEvent
		if err := json.Unmarshal(frame.D, &d); err != nil {
			return channel.Event{}, false
		}
		sender := d.Author.UserOpenid
		if sender == "" {
			sender = d.Author.ID
		}
		if sender == "" {
			return channel.Event{}, false
		}
		ev := channel.Event{
			ID:          eventID(channelID, d.ID, frame, now),
			Kind:        channel.KindMessage,
			ChannelID:   channelID,
			Scope:       channel.ScopeC2C,
			PeerID:      sender,
			SenderID:    sender,
			SenderName:  d.Author.Username,
			Text:        strings.TrimSpace(d.Content),
			Attachments: mapAttachments(d.Attachments),
			ReplyRef:    &channel.ReplyRef{MsgID: d.ID},
			ReceivedAt:  now,
			Raw:         frame.D,
			AtBot:       true,
			RawType:     frame.T,
			MsgIdx:      sceneMsgIdx(d.MessageScene),
		}
		if d.ID == "" {
			ev.ReplyRef = nil
		}
		return ev, true

	case "GROUP_AT_MESSAGE_CREATE", "GROUP_MESSAGE_CREATE":
		var d messageEvent
		if err := json.Unmarshal(frame.D, &d); err != nil {
			return channel.Event{}, false
		}
		sender := d.Author.MemberOpenid
		if sender == "" {
			sender = d.Author.ID
		}
		if d.GroupOpenid == "" || sender == "" {
			return channel.Event{}, false
		}
		atBot := frame.T == "GROUP_AT_MESSAGE_CREATE"
		for _, m := range d.Mentions {
			if m.IsYou {
				atBot = true
			}
		}
		// MsgIdx carries the message_scene quote index for quoting replies.
		ev := channel.Event{
			ID:          eventID(channelID, d.ID, frame, now),
			Kind:        channel.KindMessage,
			ChannelID:   channelID,
			Scope:       channel.ScopeGroup,
			PeerID:      d.GroupOpenid,
			SenderID:    sender,
			SenderName:  d.Author.Username,
			Text:        strings.TrimSpace(d.Content),
			Attachments: mapAttachments(d.Attachments),
			ReplyRef:    &channel.ReplyRef{MsgID: d.ID},
			ReceivedAt:  now,
			Raw:         frame.D,
			AtBot:       atBot,
			RawType:     frame.T,
			Mentions:    mapMentions(d.Mentions),
			MsgIdx:      sceneMsgIdx(d.MessageScene),
		}
		if d.ID == "" {
			ev.ReplyRef = nil
		}
		return ev, true

	case "INTERACTION_CREATE":
		var d interactionEvent
		if err := json.Unmarshal(frame.D, &d); err != nil {
			return channel.Event{}, false
		}
		var data interactionData
		_ = json.Unmarshal(d.Data, &data)
		buttonData := data.ButtonData
		buttonID := ""
		if data.Resolved != nil {
			if data.Resolved.ButtonData != "" {
				buttonData = data.Resolved.ButtonData
			}
			buttonID = data.Resolved.ButtonID
		}
		ev := channel.Event{
			ID:          eventID(channelID, d.ID, frame, now),
			Kind:        channel.KindInteraction,
			ChannelID:   channelID,
			ReceivedAt:  now,
			Raw:         frame.D,
			Interaction: &channel.Interaction{ID: d.ID, ButtonID: buttonID, ButtonData: buttonData},
		}
		if d.GroupOpenid != "" {
			ev.Scope = channel.ScopeGroup
			ev.PeerID = d.GroupOpenid
			ev.SenderID = firstNonEmpty(d.GroupMemberOpenid, d.UserOpenid)
		} else if d.UserOpenid != "" {
			ev.Scope = channel.ScopeC2C
			ev.PeerID = d.UserOpenid
			ev.SenderID = d.UserOpenid
		}
		if d.ID != "" {
			ev.ReplyRef = &channel.ReplyRef{EventID: d.ID}
		}
		return ev, true
	}

	if noticeEvents[frame.T] {
		var d noticeEvent
		_ = json.Unmarshal(frame.D, &d) // notices are best-effort
		ev := channel.Event{
			ID:         noticeID(d.ID, frame, now),
			Kind:       channel.KindNotice,
			ChannelID:  channelID,
			PeerID:     firstNonEmpty(d.GroupOpenid, d.UserOpenid),
			SenderID:   firstNonEmpty(d.OpMemberOpenid, d.MemberOpenid, d.UserOpenid),
			ReceivedAt: now,
			Raw:        frame.D,
		}
		if d.GroupOpenid != "" {
			ev.Scope = channel.ScopeGroup
		} else {
			ev.Scope = channel.ScopeC2C
		}
		if d.ID != "" {
			ev.ReplyRef = &channel.ReplyRef{EventID: d.ID}
		}
		ev.Text = frame.T
		return ev, true
	}
	return channel.Event{}, false
}

func eventID(channelID, platformID string, frame dispatchFrame, now time.Time) string {
	if platformID != "" {
		return channelID + ":" + platformID
	}
	return noticeID("", frame, now)
}

func noticeID(id string, frame dispatchFrame, now time.Time) string {
	if id != "" {
		return id
	}
	if frame.S != nil {
		return fmt.Sprintf("%s:%d", frame.T, *frame.S)
	}
	h := fnv.New32a()
	_, _ = h.Write(frame.D)
	return fmt.Sprintf("%s:%d:%x", frame.T, now.Unix(), h.Sum32())
}

func mapAttachments(in []msgAttachment) []channel.Attachment {
	if len(in) == 0 {
		return nil
	}
	out := make([]channel.Attachment, 0, len(in))
	for _, a := range in {
		kind := "file"
		ct := strings.ToLower(a.ContentType)
		switch {
		case strings.HasPrefix(ct, "image/"):
			kind = "image"
		case strings.HasPrefix(ct, "audio/"), strings.HasPrefix(ct, "voice/"):
			kind = "voice"
		case strings.HasPrefix(ct, "video/"):
			kind = "video"
		}
		url := a.URL
		if url == "" && kind == "voice" {
			url = a.VoiceWavURL
		}
		out = append(out, channel.Attachment{
			Kind:     kind,
			URL:      url,
			Filename: a.Filename,
			Size:     a.Size,
			MIME:     a.ContentType,
			ASRText:  a.ASRReferText,
		})
	}
	return out
}

func mapMentions(in []struct {
	ID       string `json:"id"`
	Nickname string `json:"nickname"`
	Username string `json:"username"`
	IsYou    bool   `json:"is_you"`
	Bot      bool   `json:"bot"`
}) []channel.Mention {
	if len(in) == 0 {
		return nil
	}
	out := make([]channel.Mention, 0, len(in))
	for _, m := range in {
		out = append(out, channel.Mention{
			ID:       m.ID,
			Nickname: m.Nickname,
			Username: m.Username,
			IsYou:    m.IsYou,
			Bot:      m.Bot,
		})
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
