package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/tool"
)

type fakeTool struct {
	name     string
	minTier  auth.Tier
	scopes   []string
	res      tool.Result
	err      error
	lastCall tool.Call
}

func (f *fakeTool) Name() string            { return f.name }
func (f *fakeTool) Description() string     { return "fake " + f.name }
func (f *fakeTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (f *fakeTool) MinTier() auth.Tier      { return f.minTier }
func (f *fakeTool) Scopes() []string        { return f.scopes }
func (f *fakeTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	f.lastCall = call
	return f.res, f.err
}

func TestRegistryForTierAndScope(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&fakeTool{name: "zeta", minTier: auth.TierMember, scopes: []string{"both"}})
	reg.Register(&fakeTool{name: "alpha", minTier: auth.TierMember, scopes: []string{"both"}})
	reg.Register(&fakeTool{name: "owner_only", minTier: auth.TierOwner, scopes: []string{"both"}})
	reg.Register(&fakeTool{name: "group_only", minTier: auth.TierMember, scopes: []string{"group"}})
	reg.Register(&fakeTool{name: "c2c_only", minTier: auth.TierMember, scopes: []string{"c2c"}})
	reg.Register(nil)
	reg.Register(&fakeTool{name: ""})

	names := func(list []tool.Tool) []string {
		out := make([]string, len(list))
		for i, x := range list {
			out[i] = x.Name()
		}
		return out
	}

	got := names(reg.ForTier(auth.TierStranger, channel.ScopeGroup))
	if len(got) != 0 {
		t.Fatalf("stranger tools = %v", got)
	}
	got = names(reg.ForTier(auth.TierMember, channel.ScopeGroup))
	want := []string{"alpha", "group_only", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("group member tools = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("group member tools = %v, want %v", got, want)
		}
	}
	got = names(reg.ForTier(auth.TierOwner, channel.ScopeC2C))
	want = []string{"alpha", "c2c_only", "owner_only", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("c2c owner tools = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("c2c owner tools = %v, want %v", got, want)
		}
	}
}

func TestRegistryExecuteChecksPermission(t *testing.T) {
	reg := tool.NewRegistry()
	ft := &fakeTool{name: "echo", minTier: auth.TierMember, scopes: []string{"c2c"}, res: tool.Result{Text: "ok"}}
	reg.Register(ft)
	ctx := context.Background()

	res, err := reg.Execute(ctx, "echo", tool.Call{Tier: auth.TierMember, Scope: channel.ScopeC2C})
	if err != nil || res.Text != "ok" {
		t.Fatalf("execute = %+v, %v", res, err)
	}
	if _, err := reg.Execute(ctx, "echo", tool.Call{Tier: auth.TierStranger, Scope: channel.ScopeC2C}); !errors.Is(err, tool.ErrPermission) {
		t.Fatalf("stranger err = %v, want ErrPermission", err)
	}
	if _, err := reg.Execute(ctx, "echo", tool.Call{Tier: auth.TierMember, Scope: channel.ScopeGroup}); !errors.Is(err, tool.ErrPermission) {
		t.Fatalf("bad scope err = %v, want ErrPermission", err)
	}
	if _, err := reg.Execute(ctx, "missing", tool.Call{Tier: auth.TierOwner}); !errors.Is(err, tool.ErrNotFound) {
		t.Fatalf("missing err = %v, want ErrNotFound", err)
	}
}

func TestQQSend(t *testing.T) {
	ctx := context.Background()
	var send tool.QQSend
	if send.MinTier() != auth.TierMember {
		t.Fatalf("min tier = %v", send.MinTier())
	}
	res, err := send.Execute(ctx, tool.Call{
		Scope:  channel.ScopeGroup,
		PeerID: "group-1",
		Args:   json.RawMessage(`{"content":"大家好"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("execute = %+v, %v", res, err)
	}
	if len(res.Deliver) != 1 || res.Deliver[0].Text != "大家好" || res.Deliver[0].PeerID != "group-1" || res.Deliver[0].Scope != channel.ScopeGroup {
		t.Fatalf("deliver = %+v", res.Deliver)
	}
	if r, err := send.Execute(ctx, tool.Call{Args: json.RawMessage(`{"content":"  "}`)}); err != nil || !r.IsError {
		t.Fatalf("empty content = %+v, %v", r, err)
	}
	if _, err := send.Execute(ctx, tool.Call{Args: json.RawMessage(`not-json`)}); err == nil {
		t.Fatal("bad json should fail")
	}
}

func qqSendArgs(t *testing.T, v map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestQQSendQuoteAndMentions(t *testing.T) {
	ctx := context.Background()
	var send tool.QQSend

	// Group text: quote + sender mention + explicit members, dedup/invalid/
	// reserved dropped, capped at 5.
	res, err := send.Execute(ctx, tool.Call{
		Scope:    channel.ScopeGroup,
		PeerID:   "g1",
		SenderID: "mem-1",
		MsgIdx:   "REFIDX_9",
		Args: qqSendArgs(t, map[string]any{
			"content":  "收到",
			"quote":    true,
			"mentions": []string{"sender", "member-2", "member-2", "bad id", "all", "everyone", "m3", "m4", "m5", "m6"},
		}),
	})
	if err != nil || res.IsError {
		t.Fatalf("group execute = %+v err=%v", res, err)
	}
	if len(res.Deliver) != 1 {
		t.Fatalf("deliver = %+v", res.Deliver)
	}
	out := res.Deliver[0]
	if want := "<@mem-1> <@member-2> <@m3> <@m4> <@m5> 收到"; out.Text != want {
		t.Fatalf("text = %q, want %q", out.Text, want)
	}
	if out.Kind != channel.OutKindText || out.QuoteID != "REFIDX_9" || out.Scope != channel.ScopeGroup || out.PeerID != "g1" {
		t.Fatalf("outbound = %+v", out)
	}

	// Mentions are group-only; c2c keeps the plain text but still quotes.
	res, err = send.Execute(ctx, tool.Call{
		Scope: channel.ScopeC2C, PeerID: "u1", SenderID: "u1", MsgIdx: "REFIDX_x",
		Args: qqSendArgs(t, map[string]any{"content": "你好", "quote": true, "mentions": []string{"sender"}}),
	})
	if err != nil || res.IsError || res.Deliver[0].Text != "你好" || res.Deliver[0].QuoteID != "REFIDX_x" {
		t.Fatalf("c2c execute = %+v err=%v", res, err)
	}

	// quote without MsgIdx is silently ignored; system sender is not mentioned.
	res, err = send.Execute(ctx, tool.Call{
		Scope: channel.ScopeGroup, PeerID: "g1", SenderID: "system",
		Args: qqSendArgs(t, map[string]any{"content": "在吗", "quote": true, "mentions": []string{"sender"}}),
	})
	if err != nil || res.IsError || res.Deliver[0].Text != "在吗" || res.Deliver[0].QuoteID != "" {
		t.Fatalf("no MsgIdx execute = %+v err=%v", res, err)
	}
}

func TestQQSendMedia(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	mediaDir := filepath.Join(root, "allowed")
	outside := filepath.Join(root, "outside")
	for _, dir := range []string{mediaDir, outside, filepath.Join(mediaDir, "subdir")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string][]byte{
		filepath.Join(mediaDir, "pic.png"):   []byte("PNG"),
		filepath.Join(mediaDir, "doc.pdf"):   []byte("PDF"),
		filepath.Join(mediaDir, "clip.mp4"):  []byte("MP4"),
		filepath.Join(mediaDir, "voice.amr"): []byte("AMR"),
		filepath.Join(mediaDir, "empty.png"): nil,
		filepath.Join(outside, "secret.png"): []byte("SECRET"),
	}
	for name, body := range files {
		if err := os.WriteFile(name, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	send := tool.QQSend{MediaRoot: mediaDir}

	// Local relative path, kind inferred, content becomes caption, quote kept.
	res, err := send.Execute(ctx, tool.Call{
		Scope: channel.ScopeC2C, PeerID: "u1", MsgIdx: "REFIDX_m",
		Args: qqSendArgs(t, map[string]any{
			"content": "看图",
			"quote":   true,
			"media":   map[string]any{"path": "pic.png"},
		}),
	})
	if err != nil || res.IsError {
		t.Fatalf("local media = %+v err=%v", res, err)
	}
	out := res.Deliver[0]
	if out.Kind != channel.OutKindMedia || out.Text != "看图" || out.QuoteID != "REFIDX_m" || out.Media == nil {
		t.Fatalf("local outbound = %+v media=%+v", out, out.Media)
	}
	wantPath := filepath.Join(mediaDir, "pic.png")
	if out.Media.Kind != "image" || out.Media.Filename != "pic.png" || out.Media.Path != wantPath {
		t.Fatalf("local media = %+v", out.Media)
	}

	// Extension inference for file/video/voice.
	for path, wantKind := range map[string]string{"doc.pdf": "file", "clip.mp4": "video", "voice.amr": "voice"} {
		res, err := send.Execute(ctx, tool.Call{
			Scope: channel.ScopeC2C, PeerID: "u1",
			Args: qqSendArgs(t, map[string]any{"media": map[string]any{"path": path}}),
		})
		if err != nil || res.IsError || res.Deliver[0].Media.Kind != wantKind || res.Deliver[0].Text != "" {
			t.Errorf("infer %s = %+v err=%v", path, res, err)
		}
	}

	// Remote URLs infer kind from the URL path; explicit audio normalizes to voice.
	res, err = send.Execute(ctx, tool.Call{
		Scope: channel.ScopeGroup, PeerID: "g1",
		Args: qqSendArgs(t, map[string]any{"media": map[string]any{"url": "https://cdn.example.com/a/b.png", "filename": "封面"}}),
	})
	if err != nil || res.IsError || res.Deliver[0].Media.Kind != "image" || res.Deliver[0].Media.URL != "https://cdn.example.com/a/b.png" || res.Deliver[0].Media.Filename != "封面" || res.Deliver[0].Media.Path != "" {
		t.Fatalf("url image = %+v err=%v", res, err)
	}
	res, err = send.Execute(ctx, tool.Call{
		Scope: channel.ScopeC2C, PeerID: "u1",
		Args: qqSendArgs(t, map[string]any{"media": map[string]any{"url": "https://cdn.example.com/sound.bin", "kind": "audio"}}),
	})
	if err != nil || res.IsError || res.Deliver[0].Media.Kind != "voice" {
		t.Fatalf("audio kind = %+v err=%v", res, err)
	}

	// Policy: ExtraRoots and AllowAnyPath widen access; default rejects outside.
	if res, _ := send.Execute(ctx, tool.Call{
		Scope: channel.ScopeC2C, PeerID: "u1",
		Args: qqSendArgs(t, map[string]any{"media": map[string]any{"path": filepath.Join(outside, "secret.png")}}),
	}); !res.IsError || !strings.Contains(res.Text, "路径不在允许的目录内") {
		t.Fatalf("outside = %+v", res)
	}
	if res, _ := send.Execute(ctx, tool.Call{
		Scope: channel.ScopeC2C, PeerID: "u1",
		Args: qqSendArgs(t, map[string]any{"media": map[string]any{"path": "../outside/secret.png"}}),
	}); !res.IsError || !strings.Contains(res.Text, "路径不在允许的目录内") {
		t.Fatalf("traversal = %+v", res)
	}
	extra := tool.QQSend{MediaRoot: mediaDir, ExtraRoots: []string{outside}}
	if res, err := extra.Execute(ctx, tool.Call{
		Scope: channel.ScopeC2C, PeerID: "u1",
		Args: qqSendArgs(t, map[string]any{"media": map[string]any{"path": filepath.Join(outside, "secret.png")}}),
	}); err != nil || res.IsError || res.Deliver[0].Media.Kind != "image" {
		t.Fatalf("extra root = %+v err=%v", res, err)
	}
	anyPath := tool.QQSend{MediaRoot: mediaDir, AllowAnyPath: true}
	if res, err := anyPath.Execute(ctx, tool.Call{
		Scope: channel.ScopeC2C, PeerID: "u1",
		Args: qqSendArgs(t, map[string]any{"media": map[string]any{"path": filepath.Join(outside, "secret.png")}}),
	}); err != nil || res.IsError {
		t.Fatalf("allow any path = %+v err=%v", res, err)
	}

	// Media argument validation.
	badCases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"both path and url", map[string]any{"media": map[string]any{"path": "pic.png", "url": "https://e/a.png"}}, "二选一"},
		{"neither", map[string]any{"media": map[string]any{"kind": "image"}}, "path 或 url"},
		{"bad kind", map[string]any{"media": map[string]any{"path": "pic.png", "kind": "gif"}}, "媒体类型无效"},
		{"missing file", map[string]any{"media": map[string]any{"path": "missing.png"}}, "文件不存在：missing.png"},
		{"empty file", map[string]any{"media": map[string]any{"path": "empty.png"}}, "文件为空"},
		{"directory", map[string]any{"media": map[string]any{"path": "subdir"}}, "只能发送普通文件"},
		{"bad url scheme", map[string]any{"media": map[string]any{"url": "ftp://e/a.png"}}, "http:// 或 https://"},
		{"not url", map[string]any{"media": map[string]any{"url": "not a url"}}, "http:// 或 https://"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := send.Execute(ctx, tool.Call{Scope: channel.ScopeC2C, PeerID: "u1", Args: qqSendArgs(t, tc.args)})
			if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) {
				t.Fatalf("res = %+v err=%v, want contains %q", res, err, tc.want)
			}
		})
	}
}

func TestQQSendCard(t *testing.T) {
	ctx := context.Background()
	var send tool.QQSend
	validCard := map[string]any{
		"title":       "标题",
		"description": "描述",
		"url":         "https://example.com/a",
		"pic_url":     "https://example.com/p.png",
	}

	res, err := send.Execute(ctx, tool.Call{
		Scope: channel.ScopeGroup, PeerID: "g1", MsgIdx: "REFIDX_c",
		Args: qqSendArgs(t, map[string]any{"quote": true, "card": validCard}),
	})
	if err != nil || res.IsError {
		t.Fatalf("card execute = %+v err=%v", res, err)
	}
	out := res.Deliver[0]
	if out.Kind != channel.OutKindCard || out.Card == nil || out.Text != "" || out.QuoteID != "REFIDX_c" {
		t.Fatalf("card outbound = %+v card=%+v", out, out.Card)
	}
	if out.Card.Title != "标题" || out.Card.Desc != "描述" || out.Card.URL != "https://example.com/a" || out.Card.CoverURL != "https://example.com/p.png" {
		t.Fatalf("card = %+v", out.Card)
	}

	cardWith := func(over map[string]any) map[string]any {
		c := map[string]any{}
		for k, v := range validCard {
			c[k] = v
		}
		for k, v := range over {
			c[k] = v
		}
		return c
	}
	badCases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing description", map[string]any{"card": map[string]any{"title": "T", "url": "https://e", "pic_url": "https://c"}}, "description 不能为空"},
		{"title too long", map[string]any{"card": cardWith(map[string]any{"title": strings.Repeat("字", 51)})}, "title 最多 50 字"},
		{"desc too long", map[string]any{"card": cardWith(map[string]any{"description": strings.Repeat("字", 201)})}, "description 最多 200 字"},
		{"http url", map[string]any{"card": cardWith(map[string]any{"url": "http://example.com/a"})}, "https://"},
		{"card with text", map[string]any{"content": "hi", "card": validCard}, "不能与文本或媒体同时发送"},
		{"card with media", map[string]any{"media": map[string]any{"url": "https://e/a.png"}, "card": validCard}, "不能与文本或媒体同时发送"},
		{"empty args", map[string]any{}, "消息内容不能为空"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := send.Execute(ctx, tool.Call{Scope: channel.ScopeC2C, PeerID: "u1", Args: qqSendArgs(t, tc.args)})
			if err != nil || !res.IsError || !strings.Contains(res.Text, tc.want) {
				t.Fatalf("res = %+v err=%v, want contains %q", res, err, tc.want)
			}
		})
	}
}
