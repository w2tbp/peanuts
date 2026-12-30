package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"peanuts/internal/auth"
	"peanuts/internal/media"
)

// ImageDescriber describes one local image with a vision model; *media.Vision
// implements it.
type ImageDescriber interface {
	Describe(ctx context.Context, imagePath, prompt string) (string, error)
}

// DescribeImage lets the model inspect an image cached in the media directory.
type DescribeImage struct {
	MediaRoot string
	Describer ImageDescriber
}

func (DescribeImage) Name() string { return "describe_image" }

func (DescribeImage) Description() string {
	return "查看媒体目录内的一张图片并调用视觉模型理解内容。适用于识别图片、转写或翻译图中文字、读取截图/图表/照片细节；图片路径来自系统提示中的附件本地路径。"
}

func (DescribeImage) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"image":{"type":"string","description":"媒体目录内的图片路径（相对媒体目录或绝对路径）"},"prompt":{"type":"string","description":"对图片的具体指令，例如“转写图片中的全部文字”或“描述画面内容”；不填则使用默认描述"}},"required":["image"]}`)
}

func (DescribeImage) MinTier() auth.Tier { return auth.TierMember }
func (DescribeImage) Scopes() []string   { return []string{"both"} }

func (d DescribeImage) Execute(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Image  string `json:"image"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return Result{}, fmt.Errorf("describe_image: invalid args: %w", err)
	}
	raw := strings.TrimSpace(args.Image)
	if raw == "" {
		return Result{Text: "图片路径不能为空", IsError: true}, nil
	}
	path, ok := d.resolveImage(raw)
	if !ok {
		return Result{Text: "无法读取：只能查看媒体目录内的图片", IsError: true}, nil
	}
	if d.Describer == nil {
		return Result{Text: "视觉理解不可用（未配置视觉模型）", IsError: true}, nil
	}
	text, err := d.Describer.Describe(ctx, path, args.Prompt)
	if err != nil {
		return Result{Text: describeImageErrorText(err, path), IsError: true}, nil
	}
	return Result{Text: text}, nil
}

func (d DescribeImage) resolveImage(raw string) (string, bool) {
	root := strings.TrimSpace(d.MediaRoot)
	if root == "" {
		return "", false
	}
	target := raw
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	if !withinRoot(realPath(root), realPath(target)) {
		return "", false
	}
	target = realPath(target)
	if target == realPath(root) {
		return "", false
	}
	return target, true
}

func withinRoot(realRoot, target string) bool {
	rel, err := filepath.Rel(realRoot, target)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func describeImageErrorText(err error, path string) string {
	switch {
	case errors.Is(err, media.ErrImageNotFound):
		return "图片不存在：" + filepath.Base(path)
	case errors.Is(err, media.ErrImageNotFile):
		return "只能查看普通图片文件"
	case errors.Is(err, media.ErrImageEmpty):
		return "图片文件为空"
	case errors.Is(err, media.ErrImageTooLarge):
		return "图片过大，无法分析"
	case errors.Is(err, media.ErrImageUnsupported):
		return "不支持的图片格式（仅支持 PNG/JPEG/GIF/WEBP）"
	case errors.Is(err, media.ErrVisionUnavailable):
		return "视觉理解不可用（未配置视觉模型）"
	case errors.Is(err, media.ErrVisionTimeout):
		return "视觉模型响应超时，请稍后再试"
	case errors.Is(err, media.ErrVisionEmpty):
		return "视觉模型没有返回内容"
	case errors.Is(err, media.ErrVisionCall):
		return "视觉模型调用失败，请稍后再试"
	case errors.Is(err, media.ErrImageRead):
		return "无法读取图片"
	default:
		return "图片分析失败，请稍后再试"
	}
}
