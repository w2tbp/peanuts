package tool_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/media"
	"peanuts/internal/tool"
)

type fakeDescriber struct {
	calls  int
	path   string
	prompt string
	out    string
	err    error
}

func (f *fakeDescriber) Describe(ctx context.Context, imagePath, prompt string) (string, error) {
	f.calls++
	f.path = imagePath
	f.prompt = prompt
	return f.out, f.err
}

func execDescribe(t *testing.T, impl tool.DescribeImage, args any) (tool.Result, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return impl.Execute(context.Background(), tool.Call{
		ChannelID: "qq-main", Scope: channel.ScopeC2C, PeerID: "u1", SenderID: "u1",
		Tier: auth.TierMember, Args: raw,
	})
}

func TestDescribeImageMetadata(t *testing.T) {
	var impl tool.DescribeImage
	if impl.Name() != "describe_image" || impl.MinTier() != auth.TierMember {
		t.Fatalf("name=%q tier=%v", impl.Name(), impl.MinTier())
	}
	if scopes := impl.Scopes(); len(scopes) != 1 || scopes[0] != "both" {
		t.Fatalf("scopes = %v", scopes)
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	if err := json.Unmarshal(impl.Schema(), &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	if _, ok := schema.Properties["image"]; !ok {
		t.Fatalf("schema missing image: %+v", schema)
	}
	if _, ok := schema.Properties["prompt"]; !ok {
		t.Fatalf("schema missing prompt: %+v", schema)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "image" {
		t.Fatalf("required = %v", schema.Required)
	}
}

func TestDescribeImagePathRestrictionAndSuccess(t *testing.T) {
	root := t.TempDir()
	imgDir := filepath.Join(root, "qq-main", "20261230")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	img := filepath.Join(imgDir, "pic.png")
	if err := os.WriteFile(img, []byte("\x89PNG\r\n\x1a\nx"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, []byte("\x89PNG\r\n\x1a\nx"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	desc := &fakeDescriber{out: "图里有一只猫"}
	impl := tool.DescribeImage{MediaRoot: root, Describer: desc}

	// Relative path resolves under MediaRoot.
	res, err := execDescribe(t, impl, map[string]any{"image": "qq-main/20261230/pic.png", "prompt": "描述"})
	if err != nil || res.IsError || res.Text != "图里有一只猫" {
		t.Fatalf("relative result = %+v err=%v", res, err)
	}
	realImg, _ := filepath.EvalSymlinks(img)
	if desc.calls != 1 || desc.path != realImg || desc.prompt != "描述" {
		t.Fatalf("describer call = %+v, want path %s", desc, realImg)
	}

	// Absolute path inside MediaRoot is allowed too.
	res, err = execDescribe(t, impl, map[string]any{"image": img})
	if err != nil || res.IsError {
		t.Fatalf("absolute result = %+v err=%v", res, err)
	}
	if desc.calls != 2 || desc.prompt != "" {
		t.Fatalf("describer second call = %+v", desc)
	}

	// Outside paths, traversal and the root directory itself are rejected.
	for _, p := range []string{outside, "../secret.png", "qq-main/../../secret.png", root, "."} {
		before := desc.calls
		res, err = execDescribe(t, impl, map[string]any{"image": p})
		if err != nil || !res.IsError || !strings.Contains(res.Text, "媒体目录") {
			t.Fatalf("path %q result = %+v err=%v", p, res, err)
		}
		if desc.calls != before {
			t.Fatalf("path %q reached describer", p)
		}
		if strings.Contains(res.Text, root) || strings.Contains(res.Text, "secret") {
			t.Fatalf("path %q leaked details: %q", p, res.Text)
		}
	}

	if res, err = impl.Execute(context.Background(), tool.Call{Args: json.RawMessage(`{"image":"  "}`)}); err != nil || !res.IsError || !strings.Contains(res.Text, "不能为空") {
		t.Fatalf("empty image result = %+v err=%v", res, err)
	}
	if _, err = impl.Execute(context.Background(), tool.Call{Args: json.RawMessage(`{`)}); err == nil {
		t.Fatal("invalid JSON must error")
	}
	nilDesc := tool.DescribeImage{MediaRoot: root}
	if res, err = execDescribe(t, nilDesc, map[string]any{"image": "qq-main/20261230/pic.png"}); err != nil || !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Fatalf("nil describer result = %+v err=%v", res, err)
	}
}

func TestDescribeImageErrorMapping(t *testing.T) {
	root := t.TempDir()
	imgDir := filepath.Join(root, "qq-main")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "pic.png"), []byte("\x89PNG\r\n\x1a\nx"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cases := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: secret-path", media.ErrImageNotFound), "图片不存在"},
		{media.ErrImageNotFile, "普通图片文件"},
		{media.ErrImageEmpty, "为空"},
		{media.ErrImageTooLarge, "过大"},
		{media.ErrImageUnsupported, "不支持"},
		{media.ErrVisionUnavailable, "不可用"},
		{media.ErrVisionTimeout, "超时"},
		{media.ErrVisionEmpty, "没有返回内容"},
		{fmt.Errorf("%w: upstream 500 secret-key", media.ErrVisionCall), "调用失败"},
		{fmt.Errorf("%w: denied", media.ErrImageRead), "无法读取"},
		{fmt.Errorf("opaque secret-detail"), "分析失败"},
	}
	for _, tc := range cases {
		desc := &fakeDescriber{err: tc.err}
		impl := tool.DescribeImage{MediaRoot: root, Describer: desc}
		res, err := execDescribe(t, impl, map[string]any{"image": "qq-main/pic.png"})
		if err != nil {
			t.Fatalf("%v: unexpected error %v", tc.err, err)
		}
		if !res.IsError || !strings.Contains(res.Text, tc.want) {
			t.Errorf("%v: result = %+v, want %q", tc.err, res, tc.want)
		}
		if strings.Contains(res.Text, "secret") {
			t.Errorf("%v: leaked detail: %q", tc.err, res.Text)
		}
		if len(res.Deliver) != 0 {
			t.Errorf("%v: unexpected delivery", tc.err)
		}
	}
}
