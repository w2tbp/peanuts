package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
)

// QQSend lets the model send an independent text, media or tuwen card message
// to the current peer. Optional quote/mentions enrich text messages.
type QQSend struct {
	MediaRoot    string
	ExtraRoots   []string
	AllowAnyPath bool
}

func (QQSend) Name() string { return "qq_send" }

func (QQSend) Description() string {
	return "主动发送一条独立消息给当前聊天对象（与最终回复分开）。一次调用发送一条消息：文本（content）、媒体（media）或图文卡片（card）。群聊文本可用 mentions 在正文前 @ 成员（填 sender 表示当前发言人，或成员 openid）；quote 为 true 时引用当前消息。"
}

func (QQSend) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "content": {"type": "string", "description": "文本内容；与 media 同用时作为附带文字；与 card 互斥"},
    "quote": {"type": "boolean", "description": "是否引用当前消息（作为 message_reference 发送）"},
    "mentions": {
      "type": "array",
      "items": {"type": "string"},
      "description": "仅群聊文本生效：要在正文前 @ 的成员，填 sender 表示当前发言人，或成员 openid；最多 5 个"
    },
    "media": {
      "type": "object",
      "description": "发送媒体文件（图片/视频/语音/普通文件）",
      "properties": {
        "path": {"type": "string", "description": "本地文件路径；相对路径基于媒体目录，需在允许目录内"},
        "url": {"type": "string", "description": "远程媒体链接（http/https）"},
        "kind": {"type": "string", "enum": ["image", "video", "voice", "file"], "description": "媒体类型；省略时按扩展名推断"},
        "filename": {"type": "string", "description": "展示文件名（可选）"}
      }
    },
    "card": {
      "type": "object",
      "description": "发送图文卡片（msg_type=8）；不能与 content 或 media 同时使用",
      "properties": {
        "title": {"type": "string", "description": "标题，1-50 字"},
        "description": {"type": "string", "description": "描述，1-200 字"},
        "url": {"type": "string", "description": "跳转链接，必须 https:// 开头，最多 1024 字符"},
        "pic_url": {"type": "string", "description": "封面图链接，必须 https:// 开头，最多 1024 字符"}
      },
      "required": ["title", "description", "url", "pic_url"]
    }
  }
}`)
}

func (QQSend) MinTier() auth.Tier { return auth.TierMember }
func (QQSend) Scopes() []string   { return []string{"both"} }

func (s QQSend) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Content  string   `json:"content"`
		Quote    bool     `json:"quote"`
		Mentions []string `json:"mentions"`
		Media    *struct {
			Path     string `json:"path"`
			URL      string `json:"url"`
			Kind     string `json:"kind"`
			Filename string `json:"filename"`
		} `json:"media"`
		Card *struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			URL         string `json:"url"`
			PicURL      string `json:"pic_url"`
		} `json:"card"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("qq_send: invalid args: %w", err)
	}
	content := strings.TrimSpace(args.Content)
	hasMedia := args.Media != nil
	hasCard := args.Card != nil

	if hasCard && (content != "" || hasMedia) {
		return Result{Text: "图文卡片不能与文本或媒体同时发送", IsError: true}, nil
	}
	if !hasCard && !hasMedia && content == "" {
		return Result{Text: "消息内容不能为空", IsError: true}, nil
	}

	out := channel.Outbound{Scope: call.Scope, PeerID: call.PeerID}
	switch {
	case hasCard:
		card := &channel.Card{
			Title:    strings.TrimSpace(args.Card.Title),
			Desc:     strings.TrimSpace(args.Card.Description),
			URL:      strings.TrimSpace(args.Card.URL),
			CoverURL: strings.TrimSpace(args.Card.PicURL),
		}
		if err := card.Validate(); err != nil {
			return Result{Text: "图文卡片参数无效：" + err.Error(), IsError: true}, nil
		}
		out.Kind = channel.OutKindCard
		out.Card = card

	case hasMedia:
		media, problem := s.buildMedia(args.Media.Path, args.Media.URL, args.Media.Kind, args.Media.Filename)
		if problem != "" {
			return Result{Text: problem, IsError: true}, nil
		}
		out.Kind = channel.OutKindMedia
		out.Media = media
		out.Text = content

	default:
		out.Kind = channel.OutKindText
		out.Text = content
		if call.Scope == channel.ScopeGroup && len(args.Mentions) > 0 {
			if prefix := mentionPrefix(args.Mentions, call.SenderID); prefix != "" {
				out.Text = prefix + out.Text
			}
		}
	}

	if args.Quote && strings.TrimSpace(call.MsgIdx) != "" {
		out.QuoteID = strings.TrimSpace(call.MsgIdx)
	}
	return Result{Text: "已发送", Deliver: []channel.Outbound{out}}, nil
}

func (s QQSend) buildMedia(rawPath, rawURL, rawKind, rawName string) (*channel.OutMedia, string) {
	p := strings.TrimSpace(rawPath)
	u := strings.TrimSpace(rawURL)
	if p != "" && u != "" {
		return nil, "媒体只能二选一：path 或 url，不能同时提供"
	}
	if p == "" && u == "" {
		return nil, "media 需要提供 path 或 url"
	}
	kind, ok := normalizeMediaKind(rawKind)
	if !ok {
		return nil, "媒体类型无效：" + strings.TrimSpace(rawKind) + "（可选 image、video、voice、file）"
	}
	name := strings.TrimSpace(rawName)
	if p != "" {
		abs := s.resolvePath(p)
		if !s.allowed(abs) {
			return nil, "无法发送：路径不在允许的目录内"
		}
		info, err := os.Stat(abs)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, "文件不存在：" + filepath.Base(abs)
			}
			return nil, "无法读取文件：" + err.Error()
		}
		if !info.Mode().IsRegular() {
			return nil, "只能发送普通文件"
		}
		if info.Size() <= 0 {
			return nil, "文件为空，无法发送"
		}
		if kind == "" {
			kind = mediaKindForFile(abs)
		}
		if name == "" {
			name = filepath.Base(abs)
		}
		return &channel.OutMedia{Kind: kind, Path: abs, Filename: name}, ""
	}
	parsed, err := url.Parse(u)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, "媒体链接必须是 http:// 或 https:// 开头的有效链接"
	}
	if kind == "" {
		kind = mediaKindForFile(parsed.Path)
	}
	return &channel.OutMedia{Kind: kind, URL: u, Filename: name}, ""
}

func normalizeMediaKind(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", true
	case "image":
		return "image", true
	case "video":
		return "video", true
	case "voice", "audio":
		return "voice", true
	case "file":
		return "file", true
	default:
		return "", false
	}
}

func (s QQSend) resolvePath(p string) string {
	return SendFile{MediaRoot: s.MediaRoot}.resolvePath(p)
}

func (s QQSend) allowed(filePath string) bool {
	return SendFile{MediaRoot: s.MediaRoot, ExtraRoots: s.ExtraRoots, AllowAnyPath: s.AllowAnyPath}.allowed(filePath)
}

// mentionPrefix builds "<@id> " prefixes for QQ group mentions. Only simple
// member ids are accepted; reserved targets (all/everyone) and duplicates are
// dropped, and at most 5 mentions are emitted.
func mentionPrefix(mentions []string, senderID string) string {
	seen := make(map[string]bool, len(mentions))
	var b strings.Builder
	count := 0
	for _, raw := range mentions {
		if count >= 5 {
			break
		}
		m := strings.TrimSpace(raw)
		if strings.EqualFold(m, "sender") {
			m = strings.TrimSpace(senderID)
		}
		if !validMentionID(m) {
			continue
		}
		lower := strings.ToLower(m)
		if lower == "all" || lower == "everyone" || lower == "system" {
			continue
		}
		if seen[m] {
			continue
		}
		seen[m] = true
		b.WriteString("<@")
		b.WriteString(m)
		b.WriteString("> ")
		count++
	}
	return b.String()
}

func validMentionID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}
