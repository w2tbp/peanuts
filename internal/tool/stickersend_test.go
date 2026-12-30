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
	"peanuts/internal/sticker"
	"peanuts/internal/tool"
)

type emptyStickerCatalog struct{}

func (emptyStickerCatalog) Resolve(int, string) (sticker.Item, error) {
	return sticker.Item{}, sticker.ErrEmpty
}

func execSticker(t *testing.T, impl tool.StickerSend, args any) (tool.Result, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return impl.Execute(context.Background(), tool.Call{
		ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1", SenderID: "u1",
		Tier: auth.TierMember, Args: raw,
	})
}

func TestStickerSendMetadata(t *testing.T) {
	var impl tool.StickerSend
	if impl.Name() != "sticker_send" || impl.MinTier() != auth.TierMember {
		t.Fatalf("name=%q tier=%v", impl.Name(), impl.MinTier())
	}
	if scopes := impl.Scopes(); len(scopes) != 1 || scopes[0] != "both" {
		t.Fatalf("scopes = %v", scopes)
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(impl.Schema(), &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	if _, ok := schema.Properties["index"]; !ok {
		t.Fatalf("schema missing index: %+v", schema)
	}
	if _, ok := schema.Properties["tag"]; !ok {
		t.Fatalf("schema missing tag: %+v", schema)
	}
}

func TestStickerSendExecute(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write(filepath.Join("开心", "笑.png"), "PNG")
	write(filepath.Join("开心", "笑.tags"), "笑死")
	write(filepath.Join("开心", "无语.jpg"), "JPG")
	write(filepath.Join("动物", "猫.png"), "PNG")
	impl := tool.StickerSend{Catalog: sticker.New(root)}

	// Send by index (1 = 动物/猫.png after category sort).
	res, err := execSticker(t, impl, map[string]any{"index": 1})
	if err != nil {
		t.Fatalf("Execute index: %v", err)
	}
	if res.IsError || len(res.Deliver) != 1 {
		t.Fatalf("index result = %+v", res)
	}
	out := res.Deliver[0]
	if out.Scope != channel.ScopeGroup || out.PeerID != "g1" || out.Kind != channel.OutKindMedia || out.Media == nil {
		t.Fatalf("outbound = %+v", out)
	}
	if out.Media.Kind != "image" || out.Media.Filename != "猫.png" || !filepath.IsAbs(out.Media.Path) {
		t.Fatalf("media = %+v", out.Media)
	}
	if !strings.Contains(res.Text, "#1") || !strings.Contains(res.Text, "动物/猫") {
		t.Fatalf("text = %q", res.Text)
	}

	// Send by exact sidecar tag.
	res, err = execSticker(t, impl, map[string]any{"tag": "笑死"})
	if err != nil || res.IsError || len(res.Deliver) != 1 {
		t.Fatalf("tag result = %+v err=%v", res, err)
	}
	if res.Deliver[0].Media.Filename != "笑.png" {
		t.Fatalf("tag sent %s", res.Deliver[0].Media.Filename)
	}

	// Ambiguous tag returns candidate indices and sends nothing.
	res, err = execSticker(t, impl, map[string]any{"tag": "开心"})
	if err != nil || !res.IsError || len(res.Deliver) != 0 {
		t.Fatalf("ambiguous result = %+v err=%v", res, err)
	}
	if !strings.Contains(res.Text, "匹配到多张梗图") || !strings.Contains(res.Text, "开心/无语") || !strings.Contains(res.Text, "开心/笑") {
		t.Fatalf("ambiguous text = %q", res.Text)
	}
	if strings.Contains(res.Text, root) {
		t.Fatalf("ambiguous text leaks path: %q", res.Text)
	}

	// Out of range, unknown tag, missing args, nil catalog and bad JSON.
	if res, err = execSticker(t, impl, map[string]any{"index": 99}); err != nil || !res.IsError || !strings.Contains(res.Text, "序号不存在") {
		t.Fatalf("out of range = %+v err=%v", res, err)
	}
	if res, err = execSticker(t, impl, map[string]any{"tag": "不存在"}); err != nil || !res.IsError || !strings.Contains(res.Text, "没有找到") {
		t.Fatalf("not found = %+v err=%v", res, err)
	}
	if res, err = execSticker(t, impl, map[string]any{}); err != nil || !res.IsError || !strings.Contains(res.Text, "index") {
		t.Fatalf("missing args = %+v err=%v", res, err)
	}
	if res, err = execSticker(t, tool.StickerSend{}, map[string]any{"index": 1}); err != nil || !res.IsError || !strings.Contains(res.Text, "不可用") {
		t.Fatalf("nil catalog = %+v err=%v", res, err)
	}
	if res, err = execSticker(t, tool.StickerSend{Catalog: emptyStickerCatalog{}}, map[string]any{"index": 1}); err != nil || !res.IsError || !strings.Contains(res.Text, "为空") {
		t.Fatalf("empty library = %+v err=%v", res, err)
	}
	if _, err = impl.Execute(ctx, tool.Call{Args: json.RawMessage(`{`)}); err == nil {
		t.Fatal("invalid JSON must error")
	}
}
