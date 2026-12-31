package app

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDescribeImageToolEndToEnd(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n" + "vision-payload")
	env := newTestEnv(t, func(u string) string {
		base := baseConfigYAML(u)
		base = strings.Replace(base, "  providers:\n    fake:\n",
			"  providers:\n    vis:\n      type: openai-compatible\n      base_url: "+u+"/v1\n      api_key: vision-key\n      models: [vision-model]\n    fake:\n", 1)
		return base + "media:\n  vision:\n    enabled: true\n    provider: vis\n    model: vision-model\n"
	})
	if _, err := env.app.providerMgr.Named("vis"); err != nil {
		t.Fatalf("expected a dedicated vision provider: %v", err)
	}
	imgPath := filepath.Join(env.dir, "media", "qq-main", "20261230", "pic.png")
	if err := os.MkdirAll(filepath.Dir(imgPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(imgPath, png, 0o644); err != nil {
		t.Fatalf("write image: %v", err)
	}
	args, err := json.Marshal(map[string]string{"image": imgPath, "prompt": "转写文字"})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		if call.Model != "fake-model" {
			return fakeToolCall{}, false
		}
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "describe_image", Args: string(args)}, true
	}
	env.llm.mu.Unlock()

	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "看看图", "m1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:看看图" {
		t.Fatalf("reply = %q", out.Text)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 3 {
		t.Fatalf("llm calls = %d, want 3", len(calls))
	}
	if !strings.Contains(string(calls[0].Tools), `"describe_image"`) {
		t.Fatalf("describe_image missing from tool specs: %s", calls[0].Tools)
	}
	vision := calls[1]
	if vision.Model != "vision-model" {
		t.Fatalf("vision call model = %q", vision.Model)
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(vision.Messages[0].Content, &parts); err != nil {
		t.Fatalf("decode vision content parts: %v (%s)", err, vision.Messages[0].Content)
	}
	wantDataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	var gotText bool
	var gotImage bool
	for _, part := range parts {
		if part.Type == "text" && part.Text == "转写文字" {
			gotText = true
		}
		if part.Type == "image_url" && part.ImageURL != nil && part.ImageURL.URL == wantDataURL {
			gotImage = true
		}
	}
	if !gotText || !gotImage {
		t.Fatalf("vision parts = %+v", parts)
	}
	var toolReply string
	var toolName string
	for _, m := range calls[2].Messages {
		if m.Role == "tool" {
			toolName = m.Name
			toolReply = m.text()
		}
	}
	if toolName != "describe_image" || !strings.Contains(toolReply, "转写文字") {
		t.Fatalf("tool message name=%q content=%q", toolName, toolReply)
	}
}

func TestDescribeImageNotRegisteredWhenVisionDisabled(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	env.adapter.events <- c2cEvent("e1", "u1", "u1", "小明", "在吗", "m1")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:在吗" {
		t.Fatalf("reply = %q", out.Text)
	}
	calls := env.llm.callsCopy()
	if len(calls) == 0 {
		t.Fatal("no llm call recorded")
	}
	if strings.Contains(string(calls[0].Tools), `"describe_image"`) {
		t.Fatalf("describe_image registered while vision disabled: %s", calls[0].Tools)
	}
	if _, err := env.app.providerMgr.Named("vis"); err == nil {
		t.Fatal("vision provider should not be created when disabled")
	}
}
