package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
)

// SendFile lets the model send a local file (image, video, voice or generic
// file) to the current peer. Paths are restricted to MediaRoot and ExtraRoots
// unless AllowAnyPath is set.
type SendFile struct {
	MediaRoot    string
	ExtraRoots   []string
	AllowAnyPath bool
}

func (SendFile) Name() string { return "send_file" }

func (SendFile) Description() string {
	return "把本地文件（图片、视频、语音或普通文件）发送给当前聊天对象。路径需在允许目录内（默认媒体目录与管理员配置的额外目录）。"
}

func (SendFile) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"要发送的本地文件路径；相对路径基于媒体目录"}},"required":["path"]}`)
}

func (SendFile) MinTier() auth.Tier { return auth.TierMember }
func (SendFile) Scopes() []string   { return []string{"both"} }

func (s SendFile) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("send_file: invalid args: %w", err)
	}
	raw := strings.TrimSpace(args.Path)
	if raw == "" {
		return Result{Text: "文件路径不能为空", IsError: true}, nil
	}
	abs := s.resolvePath(raw)
	if !s.allowed(abs) {
		return Result{Text: "无法发送：路径不在允许的目录内", IsError: true}, nil
	}
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Result{Text: "文件不存在：" + filepath.Base(abs), IsError: true}, nil
		}
		return Result{Text: "无法读取文件：" + err.Error(), IsError: true}, nil
	}
	if !info.Mode().IsRegular() {
		return Result{Text: "只能发送普通文件", IsError: true}, nil
	}
	if info.Size() <= 0 {
		return Result{Text: "文件为空，无法发送", IsError: true}, nil
	}
	name := filepath.Base(abs)
	return Result{
		Text: fmt.Sprintf("已发送文件 %s（%d 字节）", name, info.Size()),
		Deliver: []channel.Outbound{{
			Scope:  call.Scope,
			PeerID: call.PeerID,
			Kind:   channel.OutKindMedia,
			Media: &channel.OutMedia{
				Kind:     mediaKindForFile(abs),
				Path:     abs,
				Filename: name,
			},
		}},
	}, nil
}

func (s SendFile) resolvePath(p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	base := s.MediaRoot
	if strings.TrimSpace(base) == "" {
		base = "."
	}
	return filepath.Clean(filepath.Join(base, p))
}

func (s SendFile) allowed(filePath string) bool {
	if s.AllowAnyPath {
		return true
	}
	roots := make([]string, 0, len(s.ExtraRoots)+1)
	if strings.TrimSpace(s.MediaRoot) != "" {
		roots = append(roots, s.MediaRoot)
	}
	roots = append(roots, s.ExtraRoots...)
	if len(roots) == 0 {
		return false
	}
	target := realPath(filePath)
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		realRoot := realPath(root)
		rel, err := filepath.Rel(realRoot, target)
		if err != nil || filepath.IsAbs(rel) {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return true
		}
	}
	return false
}

func realPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		if abs, aerr := filepath.Abs(resolved); aerr == nil {
			return abs
		}
		return resolved
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return filepath.Clean(p)
}

func mediaKindForFile(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp":
		return "image"
	case ".mp4", ".mov", ".avi", ".mkv", ".webm":
		return "video"
	case ".mp3", ".wav", ".ogg", ".aac", ".silk", ".amr":
		return "voice"
	default:
		return "file"
	}
}
