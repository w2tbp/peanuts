package tool_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/tool"
)

func writeTestFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func execSendFile(t *testing.T, impl tool.SendFile, path string) tool.Result {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"path": path})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	res, err := impl.Execute(context.Background(), tool.Call{
		ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1", SenderID: "u1",
		Tier: auth.TierMember, Args: raw,
	})
	if err != nil {
		t.Fatalf("Execute(%q): %v", path, err)
	}
	return res
}

func TestSendFileMetadata(t *testing.T) {
	var impl tool.SendFile
	if impl.Name() != "send_file" || impl.MinTier() != auth.TierMember {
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
	if _, ok := schema.Properties["path"]; !ok || len(schema.Required) != 1 || schema.Required[0] != "path" {
		t.Fatalf("schema = %+v", schema)
	}
}

func TestSendFilePathWhitelistAndKinds(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	extra := t.TempDir()
	outside := t.TempDir()
	img := writeTestFile(t, root, "pic.png", "PNG")
	doc := writeTestFile(t, root, filepath.Join("sub", "report.pdf"), "PDFDATA")
	clip := writeTestFile(t, root, "clip.mp4", "VIDEO")
	voice := writeTestFile(t, root, "voice.ogg", "AUDIO")
	extraFile := writeTestFile(t, extra, "allowed.txt", "ALLOWED")
	secret := writeTestFile(t, outside, "secret.txt", "SECRET")
	empty := writeTestFile(t, root, "empty.txt", "")

	impl := tool.SendFile{MediaRoot: root, ExtraRoots: []string{extra}}

	cases := []struct {
		path     string
		wantKind string
		wantName string
	}{
		{img, "image", "pic.png"},
		{doc, "file", "report.pdf"},
		{filepath.Join("sub", "report.pdf"), "file", "report.pdf"},
		{clip, "video", "clip.mp4"},
		{voice, "voice", "voice.ogg"},
		{extraFile, "file", "allowed.txt"},
	}
	for _, tc := range cases {
		res := execSendFile(t, impl, tc.path)
		if res.IsError {
			t.Errorf("%s unexpected error: %q", tc.path, res.Text)
			continue
		}
		if len(res.Deliver) != 1 {
			t.Errorf("%s deliveries = %d", tc.path, len(res.Deliver))
			continue
		}
		out := res.Deliver[0]
		if out.Scope != channel.ScopeGroup || out.PeerID != "g1" || out.Kind != channel.OutKindMedia || out.Media == nil {
			t.Errorf("%s outbound = %+v", tc.path, out)
			continue
		}
		if out.Media.Kind != tc.wantKind || out.Media.Filename != tc.wantName {
			t.Errorf("%s media = %+v, want kind=%s name=%s", tc.path, out.Media, tc.wantKind, tc.wantName)
		}
		if !filepath.IsAbs(out.Media.Path) {
			t.Errorf("%s media path not absolute: %q", tc.path, out.Media.Path)
		}
		if !strings.Contains(res.Text, tc.wantName) {
			t.Errorf("%s text = %q", tc.path, res.Text)
		}
	}

	if res := execSendFile(t, impl, secret); !res.IsError || !strings.Contains(res.Text, "允许的目录") || len(res.Deliver) != 0 {
		t.Fatalf("outside path result = %+v", res)
	}
	if res := execSendFile(t, impl, "missing.txt"); !res.IsError || !strings.Contains(res.Text, "文件不存在") {
		t.Fatalf("missing file result = %+v", res)
	}
	if res := execSendFile(t, impl, root); !res.IsError || !strings.Contains(res.Text, "普通文件") {
		t.Fatalf("directory result = %+v", res)
	}
	if res := execSendFile(t, impl, empty); !res.IsError || !strings.Contains(res.Text, "为空") {
		t.Fatalf("empty file result = %+v", res)
	}

	// Disabling path restriction allows arbitrary files.
	open := tool.SendFile{MediaRoot: root, AllowAnyPath: true}
	if res := execSendFile(t, open, secret); res.IsError || len(res.Deliver) != 1 {
		t.Fatalf("allow-any-path result = %+v", res)
	}

	// Zero-value SendFile has no allowed roots and rejects everything.
	if res := execSendFile(t, tool.SendFile{}, img); !res.IsError || !strings.Contains(res.Text, "允许的目录") {
		t.Fatalf("zero-value whitelist result = %+v", res)
	}

	// Argument validation.
	if res, err := impl.Execute(ctx, tool.Call{Args: json.RawMessage(`{}`)}); err != nil || !res.IsError || !strings.Contains(res.Text, "不能为空") {
		t.Fatalf("empty path result = %+v err=%v", res, err)
	}
	if _, err := impl.Execute(ctx, tool.Call{Args: json.RawMessage(`{`)}); err == nil {
		t.Fatal("invalid json args must error")
	}
}
