package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/server"
)

func ttsConfigYAML(llmURL string) string {
	return baseConfigYAML(llmURL) + `
tts:
  enabled: true
  provider: fake
  model: tts-1
  voice: alloy
  format: mp3
  speed: 1.0
  max_chars: 100
`
}

func appHasTool(a *App, name string) bool {
	for _, tl := range a.tools.All() {
		if tl.Name() == name {
			return true
		}
	}
	return false
}

func TestAppTTSSendToolEndToEnd(t *testing.T) {
	env := newTestEnv(t, ttsConfigYAML)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	if !appHasTool(env.app, "tts_send") {
		t.Fatal("tts_send should be registered when tts.enabled=true")
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		if lastUserText(call.Messages) == "用语音说" {
			return fakeToolCall{Name: "tts_send", Args: `{"text":"你好，我是语音"}`}, true
		}
		return fakeToolCall{}, false
	}
	env.llm.mu.Unlock()

	env.adapter.events <- c2cEvent("t1", "u1", "u1", "小明", "用语音说", "m1")
	out := waitOutbound(t, env.adapter)
	if out.Kind != channel.OutKindMedia || out.Media == nil {
		t.Fatalf("tts outbound = %+v", out)
	}
	if out.Media.Kind != "voice" || out.Media.MIMEType != "audio/mpeg" || !strings.HasSuffix(out.Media.Filename, ".mp3") {
		t.Fatalf("tts media = %+v", out.Media)
	}
	if out.Scope != channel.ScopeC2C || out.PeerID != "u1" {
		t.Fatalf("tts outbound target = %+v", out)
	}
	ttsRoot := filepath.Join(env.dir, "media", "tts") + string(filepath.Separator)
	if !strings.HasPrefix(out.Media.Path, ttsRoot) {
		t.Fatalf("tts path = %q, want under %q", out.Media.Path, ttsRoot)
	}
	data, err := os.ReadFile(out.Media.Path)
	if err != nil || string(data) != "ID3fake-tts-audio" {
		t.Fatalf("tts file = %q, %v", data, err)
	}
	ttsCalls := env.llm.ttsCallsCopy()
	if len(ttsCalls) != 1 {
		t.Fatalf("tts calls = %+v", ttsCalls)
	}
	call := ttsCalls[0]
	if call.Model != "tts-1" || call.Input != "你好，我是语音" || call.Voice != "alloy" || call.ResponseFormat != "mp3" || call.Speed != 1.0 {
		t.Fatalf("tts call = %+v", call)
	}
	if final := waitOutbound(t, env.adapter); final.Kind != channel.OutKindMarkdown || final.Text != "回复:用语音说" {
		t.Fatalf("final reply = %+v", final)
	}

	llmCalls := env.llm.callsCopy()
	if len(llmCalls) < 2 {
		t.Fatalf("llm calls = %d", len(llmCalls))
	}
	if !strings.Contains(string(llmCalls[0].Tools), `"tts_send"`) {
		t.Fatalf("tools schema missing tts_send: %s", llmCalls[0].Tools)
	}
	var toolText string
	for _, m := range llmCalls[1].Messages {
		if m.Role == "tool" {
			toolText = m.text()
		}
	}
	if !strings.Contains(toolText, "已发送语音") {
		t.Fatalf("tool result message = %q", toolText)
	}
}

func TestAppTTSDynamicToggle(t *testing.T) {
	env := newTestEnv(t, nil)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := context.Background()

	if appHasTool(env.app, "tts_send") {
		t.Fatal("tts_send should not be registered by default")
	}
	// A normal turn must not offer tts_send to the model while disabled.
	env.adapter.events <- c2cEvent("d0", "u1", "u1", "小明", "你好", "m0")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:你好" {
		t.Fatalf("reply = %+v", out)
	}
	if calls := env.llm.callsCopy(); len(calls) == 0 || strings.Contains(string(calls[0].Tools), `"tts_send"`) {
		t.Fatalf("disabled tools schema should not contain tts_send: %+v", calls)
	}

	// Enabling without a provider fails validation and leaves the tool out.
	if _, err := env.app.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"tts.enabled": json.RawMessage(`true`),
	}}); err == nil || !strings.Contains(err.Error(), "tts.provider") {
		t.Fatalf("enable without provider err = %v", err)
	}
	if appHasTool(env.app, "tts_send") {
		t.Fatal("failed update must not register tts_send")
	}

	// Enable with a provider, then run a turn with the dynamic tool.
	if _, err := env.app.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"tts.enabled":   json.RawMessage(`true`),
		"tts.provider":  json.RawMessage(`"fake"`),
		"tts.max_chars": json.RawMessage(`100`),
	}}); err != nil {
		t.Fatalf("enable tts: %v", err)
	}
	if !appHasTool(env.app, "tts_send") {
		t.Fatal("tts_send should be registered after enabling")
	}
	env.llm.mu.Lock()
	env.llm.toolHook = func(call llmCall) (fakeToolCall, bool) {
		for _, m := range call.Messages {
			if m.Role == "tool" {
				return fakeToolCall{}, false
			}
		}
		return fakeToolCall{Name: "tts_send", Args: `{"text":"动态开启"}`}, true
	}
	env.llm.mu.Unlock()
	env.adapter.events <- c2cEvent("d1", "u1", "u1", "小明", "试试语音", "m1")
	out := waitOutbound(t, env.adapter)
	if out.Kind != channel.OutKindMedia || out.Media == nil || out.Media.Kind != "voice" {
		t.Fatalf("dynamic tts outbound = %+v", out)
	}
	if final := waitOutbound(t, env.adapter); final.Text != "回复:试试语音" {
		t.Fatalf("final = %+v", final)
	}

	// Invalid values are rejected without changing tool registration.
	if _, err := env.app.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"tts.speed": json.RawMessage(`9`),
	}}); err == nil {
		t.Fatal("invalid tts.speed should be rejected")
	}
	if !appHasTool(env.app, "tts_send") {
		t.Fatal("tts_send should remain registered after rejected update")
	}

	// Disabling removes the tool from the registry.
	if _, err := env.app.UpdateSettings(ctx, server.SettingsUpdate{Set: map[string]json.RawMessage{
		"tts.enabled": json.RawMessage(`false`),
	}}); err != nil {
		t.Fatalf("disable tts: %v", err)
	}
	if appHasTool(env.app, "tts_send") {
		t.Fatal("tts_send should be unregistered after disabling")
	}
}
