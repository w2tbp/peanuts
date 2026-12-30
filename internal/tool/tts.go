package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/tts"
)

// VoiceSynthesizer turns text into a stored audio file; *tts.Service
// implements it.
type VoiceSynthesizer interface {
	Synthesize(ctx context.Context, text string) (tts.File, error)
}

// TTSSend lets the model synthesize speech for a text and deliver it as a
// voice message to the current chat peer.
type TTSSend struct {
	Synth VoiceSynthesizer
}

func (TTSSend) Name() string { return "tts_send" }

func (TTSSend) Description() string {
	return "把一段文字合成为语音并发送给当前聊天对象。适合语音回复、朗读或配音；需要管理员在设置中开启语音合成并配置提供方。"
}

func (TTSSend) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"要合成语音的文字内容"}},"required":["text"]}`)
}

func (TTSSend) MinTier() auth.Tier { return auth.TierMember }
func (TTSSend) Scopes() []string   { return []string{"both"} }

func (t TTSSend) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("tts_send: invalid args: %w", err)
	}
	if strings.TrimSpace(args.Text) == "" {
		return Result{Text: "合成文本不能为空", IsError: true}, nil
	}
	if t.Synth == nil {
		return Result{Text: "语音合成不可用（管理员尚未开启或配置）", IsError: true}, nil
	}
	file, err := t.Synth.Synthesize(ctx, args.Text)
	if err != nil {
		return Result{Text: ttsErrorText(err), IsError: true}, nil
	}
	return Result{
		Text: fmt.Sprintf("已发送语音（%s，%d 字节）", file.Filename, file.Size),
		Deliver: []channel.Outbound{{
			Scope:  call.Scope,
			PeerID: call.PeerID,
			Kind:   channel.OutKindMedia,
			Media: &channel.OutMedia{
				Kind:     "voice",
				Path:     file.Path,
				Filename: file.Filename,
				MIMEType: file.MIME,
			},
		}},
	}, nil
}

func ttsErrorText(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "语音合成已取消"
	case errors.Is(err, context.DeadlineExceeded):
		return "语音合成超时，请稍后再试"
	case errors.Is(err, tts.ErrDisabled):
		return "语音合成未开启（请联系管理员在管理台开启）"
	case errors.Is(err, tts.ErrEmptyText):
		return "合成文本不能为空"
	case errors.Is(err, tts.ErrTextTooLong):
		return "合成文本过长，请精简后再试"
	case errors.Is(err, tts.ErrNoProvider):
		return "语音合成不可用（未配置提供方）"
	case errors.Is(err, tts.ErrUnavailable):
		return "语音合成不可用（提供方不可用）"
	case errors.Is(err, tts.ErrUnsupportedFormat):
		return "语音合成格式配置无效"
	case errors.Is(err, tts.ErrTimeout):
		return "语音合成超时，请稍后再试"
	case errors.Is(err, tts.ErrEmptyAudio):
		return "语音合成服务没有返回音频"
	case errors.Is(err, tts.ErrAudioTooLarge):
		return "语音合成结果过大"
	case errors.Is(err, tts.ErrCallFailed):
		return "语音合成服务调用失败，请稍后再试"
	case errors.Is(err, tts.ErrWrite):
		return "语音文件保存失败"
	default:
		return "语音合成失败，请稍后再试"
	}
}
