package extension

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestQualifiedToolName(t *testing.T) {
	if got := QualifiedToolName("my-ext", "read_file"); got != "mcp_my-ext_read_file" {
		t.Fatalf("qualified = %q", got)
	}
	if got := QualifiedToolName("ext", "weird name/with:chars"); got != "mcp_ext_weird_name_with_chars" {
		t.Fatalf("sanitized = %q", got)
	}
	longTool := strings.Repeat("a", 80)
	got := QualifiedToolName("ext", longTool)
	if len(got) > 64 || !strings.HasPrefix(got, "mcp_ext_") {
		t.Fatalf("long qualified = %q (len %d)", got, len(got))
	}
	if got2 := QualifiedToolName("ext", longTool); got2 != got {
		t.Fatalf("hash suffix not stable: %q vs %q", got, got2)
	}
	if got3 := QualifiedToolName("ext", strings.Repeat("b", 80)); got3 == got {
		t.Fatalf("different long tools collided: %q", got3)
	}
	if got := QualifiedToolName("ext", "!!!"); got != "mcp_ext_x" {
		t.Fatalf("empty sanitized = %q", got)
	}
	used := map[string]bool{"mcp_ext_echo": true}
	alt := uniqueQualifiedName("ext", "echo", used)
	if alt == "mcp_ext_echo" || len(alt) > 64 {
		t.Fatalf("collision name = %q", alt)
	}
}

func TestNormalizeSpecValidation(t *testing.T) {
	valid := Spec{
		Name: "  my-ext ", Transport: " STDIO ", Command: " /usr/bin/tool ", Args: []string{"--x"},
		Env: map[string]string{"TOKEN": "${token}"},
		ConfigSchema: json.RawMessage(`{
			"type":"object",
			"properties":{
				"token":{"type":"string","title":"令牌","secret":true},
				"count":{"type":"integer","minimum":1,"maximum":3,"default":2},
				"mode":{"type":"string","enum":["a","b"],"default":"a"}
			},
			"required":["token"]
		}`),
		Config: map[string]any{"token": "abc", "count": float64(2)},
	}
	if err := normalizeSpec(&valid); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
	if valid.Name != "my-ext" {
		t.Fatalf("name not trimmed: %q", valid.Name)
	}
	if valid.Transport != TransportStdio || valid.Command != "/usr/bin/tool" {
		t.Fatalf("normalized = %+v", valid)
	}

	cases := []struct {
		name string
		spec Spec
		want string
	}{
		{"bad name", Spec{Name: "Bad Name", Transport: "stdio", Command: "x"}, "扩展名称"},
		{"bad transport", Spec{Name: "ok", Transport: "ws"}, "传输方式"},
		{"missing command", Spec{Name: "ok", Transport: "stdio"}, "启动命令"},
		{"bad env key", Spec{Name: "ok", Transport: "stdio", Command: "x", Env: map[string]string{"1BAD": "v"}}, "环境变量名"},
		{"bad url scheme", Spec{Name: "ok", Transport: "http", URL: "ftp://x"}, "URL"},
		{"missing url", Spec{Name: "ok", Transport: "http"}, "URL"},
		{"bad schema", Spec{Name: "ok", Transport: "http", URL: "http://x", ConfigSchema: json.RawMessage(`[]`)}, "配置 schema"},
		{"missing required", Spec{Name: "ok", Transport: "http", URL: "http://x", ConfigSchema: json.RawMessage(`{"properties":{"k":{"type":"string"}},"required":["k"]}`)}, "必填"},
		{"wrong type", Spec{Name: "ok", Transport: "http", URL: "http://x", ConfigSchema: json.RawMessage(`{"properties":{"k":{"type":"integer"}}}`), Config: map[string]any{"k": "abc"}}, "整数"},
		{"not integer", Spec{Name: "ok", Transport: "http", URL: "http://x", ConfigSchema: json.RawMessage(`{"properties":{"k":{"type":"integer"}}}`), Config: map[string]any{"k": 1.5}}, "整数"},
		{"too small", Spec{Name: "ok", Transport: "http", URL: "http://x", ConfigSchema: json.RawMessage(`{"properties":{"k":{"type":"integer","minimum":3}}}`), Config: map[string]any{"k": 2}}, "不能小于"},
		{"enum", Spec{Name: "ok", Transport: "http", URL: "http://x", ConfigSchema: json.RawMessage(`{"properties":{"k":{"type":"string","enum":["a"]}}}`), Config: map[string]any{"k": "b"}}, "之一"},
		{"bool type", Spec{Name: "ok", Transport: "http", URL: "http://x", ConfigSchema: json.RawMessage(`{"properties":{"k":{"type":"boolean"}}}`), Config: map[string]any{"k": "yes"}}, "布尔"},
		{"min length", Spec{Name: "ok", Transport: "http", URL: "http://x", ConfigSchema: json.RawMessage(`{"properties":{"k":{"type":"string","minLength":3}}}`), Config: map[string]any{"k": "ab"}}, "长度"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := normalizeSpec(&tc.spec)
			if err == nil || !IsInvalid(err) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want invalid containing %q", err, tc.want)
			}
		})
	}
}

func TestNormalizeConfigDefaultsAndMasking(t *testing.T) {
	schema := json.RawMessage(`{
		"type":"object",
		"properties":{
			"token":{"type":"string","title":"令牌","format":"password"},
			"name":{"type":"string","default":"bob"},
			"count":{"type":"integer","default":2,"minimum":1}
		},
		"required":["token"]
	}`)
	spec := Spec{Name: "ok", Transport: "http", URL: "http://x", ConfigSchema: schema, Config: map[string]any{"token": "abc"}}
	if err := normalizeSpec(&spec); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if spec.Config["name"] != "bob" {
		t.Fatalf("default not applied: %+v", spec.Config)
	}
	if v, ok := numberValue(spec.Config["count"]); !ok || v != 2 {
		t.Fatalf("numeric default not applied: %#v", spec.Config["count"])
	}
	doc, has, err := parseConfigSchema(schema)
	if err != nil || !has {
		t.Fatalf("parse schema: %v", err)
	}
	masked := maskConfig(doc, spec.Config)
	if masked["token"] != MaskedSecret || masked["name"] != "bob" {
		t.Fatalf("masked = %+v", masked)
	}
	if _, leaked := masked["tokens"]; leaked {
		t.Fatal("unexpected key")
	}
	merged := mergeMaskedConfig(doc, true, spec.Config, map[string]any{"token": MaskedSecret, "name": "alice"})
	if merged["token"] != "abc" || merged["name"] != "alice" {
		t.Fatalf("merged = %+v", merged)
	}
	removed := mergeMaskedConfig(doc, true, spec.Config, map[string]any{"name": "alice"})
	if removed["token"] != "abc" {
		t.Fatalf("missing secret not preserved: %+v", removed)
	}
	replaced := mergeMaskedConfig(doc, true, spec.Config, map[string]any{"token": "new"})
	if replaced["token"] != "new" {
		t.Fatalf("secret not replaced: %+v", replaced)
	}
}

func TestExpandPlaceholders(t *testing.T) {
	cfg := map[string]any{
		"token": "s3cret", "count": float64(3), "enabled": true, "name": "peanuts",
	}
	spec := Spec{
		Transport: TransportStdio,
		Command:   "${name}",
		Args:      []string{"--token", "${token}", "--count=${count}", "--on=${enabled}", "${missing}"},
		Env:       map[string]string{"TOKEN": "${token}", "PLAIN": "${name}-${missing}"},
		URL:       "http://x/${name}?n=${count}",
		Config:    cfg,
	}
	got := expandSpec(spec)
	if got.Command != "peanuts" {
		t.Fatalf("command = %q", got.Command)
	}
	wantArgs := []string{"--token", "s3cret", "--count=3", "--on=true", "${missing}"}
	for i, want := range wantArgs {
		if got.Args[i] != want {
			t.Fatalf("arg[%d] = %q, want %q", i, got.Args[i], want)
		}
	}
	if got.Env["TOKEN"] != "s3cret" || got.Env["PLAIN"] != "peanuts-${missing}" {
		t.Fatalf("env = %+v", got.Env)
	}
	if got.URL != "http://x/peanuts?n=3" {
		t.Fatalf("url = %q", got.URL)
	}
	if spec.Args[0] != "--token" || spec.Env["TOKEN"] != "${token}" {
		t.Fatal("expandSpec mutated original")
	}
}

func TestFormatToolResult(t *testing.T) {
	var res toolCallResult
	raw := `{"content":[
		{"type":"text","text":"first"},
		{"type":"image","mimeType":"image/png","data":"AAAA"},
		{"type":"audio"},
		{"type":"resource","resource":{"uri":"file://x","text":"res"}},
		{"type":"resource","resource":{"uri":"file://y"}},
		{"type":"resource_link","uri":"https://e/x","name":"link"},
		{"type":"resource_link","uri":"https://e/y"}
	]}`
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	text, isErr := formatToolResult(res)
	want := "first\n[图片 image/png]\n[音频]\nres\n[资源 file://y]\n[资源链接 link]\n[资源链接 https://e/y]"
	if text != want || isErr {
		t.Fatalf("format = %q, %v; want %q", text, isErr, want)
	}
	if text, isErr := formatToolResult(toolCallResult{}); text == "" || isErr {
		t.Fatalf("empty result = %q, %v", text, isErr)
	}
	if text, isErr := formatToolResult(toolCallResult{IsError: true}); !isErr || !strings.Contains(text, "错误") {
		t.Fatalf("error result = %q, %v", text, isErr)
	}
	long := strings.Repeat("字", maxToolResultRune+50)
	text, _ = formatToolResult(toolCallResult{Content: []toolContent{{Type: "text", Text: long}}})
	if !strings.Contains(text, "截断") {
		t.Fatal("long result not truncated")
	}
}
