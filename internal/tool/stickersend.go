package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/sticker"
)

// StickerCatalog resolves stickers by 1-based index or tag query.
type StickerCatalog interface {
	Resolve(index int, tag string) (sticker.Item, error)
}

// StickerSend lets the model send one image from the local sticker library.
type StickerSend struct {
	Catalog StickerCatalog
}

func (StickerSend) Name() string { return "sticker_send" }

func (StickerSend) Description() string {
	return "从本地梗图库按序号（index）或标签（tag）发送一张梗图到当前聊天。不确定序号时先用 tag 关键词匹配。"
}

func (StickerSend) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"index":{"type":"integer","description":"梗图序号（从 1 开始）；已知序号时优先使用"},"tag":{"type":"string","description":"标签、分类或文件名关键词；当 index 未提供时用于匹配"}}}`)
}

func (StickerSend) MinTier() auth.Tier { return auth.TierMember }
func (StickerSend) Scopes() []string   { return []string{"both"} }

func (s StickerSend) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Index int    `json:"index"`
		Tag   string `json:"tag"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("sticker_send: invalid args: %w", err)
	}
	tag := strings.TrimSpace(args.Tag)
	if args.Index <= 0 && tag == "" {
		return Result{Text: sticker.ErrInvalidArgs.Error(), IsError: true}, nil
	}
	if s.Catalog == nil {
		return Result{Text: "梗图库不可用", IsError: true}, nil
	}
	item, err := s.Catalog.Resolve(args.Index, tag)
	if err != nil {
		var amb *sticker.AmbiguousError
		if errors.As(err, &amb) {
			return Result{Text: ambiguousStickerText(amb), IsError: true}, nil
		}
		return Result{Text: err.Error(), IsError: true}, nil
	}
	return Result{
		Text: fmt.Sprintf("已发送梗图 #%d（%s/%s）", item.Index, item.Category, item.Name),
		Deliver: []channel.Outbound{{
			Scope:  call.Scope,
			PeerID: call.PeerID,
			Kind:   channel.OutKindMedia,
			Media: &channel.OutMedia{
				Kind:     "image",
				Path:     item.Path,
				Filename: item.File,
			},
		}},
	}, nil
}

func ambiguousStickerText(amb *sticker.AmbiguousError) string {
	const maxCandidates = 8
	parts := make([]string, 0, min(len(amb.Candidates), maxCandidates))
	for i, c := range amb.Candidates {
		if i >= maxCandidates {
			break
		}
		parts = append(parts, fmt.Sprintf("%d（%s/%s）", c.Index, c.Category, c.Name))
	}
	text := "匹配到多张梗图，请用 index 指定：" + strings.Join(parts, "、")
	if len(amb.Candidates) > maxCandidates {
		text += fmt.Sprintf(" 等 %d 张", len(amb.Candidates))
	}
	return text
}
