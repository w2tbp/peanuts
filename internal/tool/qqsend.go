package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
)

// QQSend lets the model send an independent text message to the current peer.
type QQSend struct{}

func (QQSend) Name() string { return "qq_send" }

func (QQSend) Description() string {
	return "主动发送一条独立的文本消息给当前聊天对象（与最终回复分开）。一次调用发送一条消息。"
}

func (QQSend) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"content":{"type":"string","description":"要发送的消息文本"}},"required":["content"]}`)
}

func (QQSend) MinTier() auth.Tier { return auth.TierMember }
func (QQSend) Scopes() []string   { return []string{"both"} }

func (QQSend) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("qq_send: invalid args: %w", err)
	}
	if strings.TrimSpace(args.Content) == "" {
		return Result{Text: "消息内容不能为空", IsError: true}, nil
	}
	return Result{
		Text: "已发送",
		Deliver: []channel.Outbound{{
			Scope:  call.Scope,
			PeerID: call.PeerID,
			Kind:   channel.OutKindText,
			Text:   args.Content,
		}},
	}, nil
}
