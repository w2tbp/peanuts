package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const baseYAML = `
llm:
  default_provider: main
  default_model: gpt-4o-mini
  providers:
    main:
      type: openai-compatible
      base_url: https://api.example.com/v1
      api_key: ${TEST_API_KEY}
channels:
  - id: qq-main
    kind: qqofficial
    app_id: "1001"
    app_secret: "s"
    owners: ["u-owner"]
`

func envMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadDefaultsAndSources(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "sk-test"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg := m.Current().Config()

	if cfg.LLM.Providers["main"].APIKey != "sk-test" {
		t.Errorf("env expansion failed: %q", cfg.LLM.Providers["main"].APIKey)
	}
	if cfg.Server.Listen != "127.0.0.1:8787" {
		t.Errorf("default listen = %q", cfg.Server.Listen)
	}
	if cfg.Rules.QuietWindow.IdleMS != 8000 || cfg.Agent.MaxToolIterations != 8 {
		t.Errorf("defaults not applied: %+v %+v", cfg.Rules.QuietWindow, cfg.Agent)
	}
	if cfg.Memory.Embedder.Type != "none" || !cfg.Memory.Enabled {
		t.Errorf("memory defaults: %+v", cfg.Memory)
	}
	if !cfg.Tools.SendFile.RestrictPaths || cfg.Tools.SendFile.MaxFiles != 4 {
		t.Errorf("send_file defaults: %+v", cfg.Tools.SendFile)
	}
	if cfg.Tools.QQSend.Mode != "auto" {
		t.Errorf("qq_send defaults: %+v", cfg.Tools.QQSend)
	}
	if cfg.Tools.AskQuestion.Timeout.D() != 5*time.Minute || cfg.Tools.Approval.TTL.D() != 5*time.Minute {
		t.Errorf("interaction timeouts: ask=%v approval=%v", cfg.Tools.AskQuestion.Timeout, cfg.Tools.Approval.TTL)
	}

	snap := m.Current()
	if got := snap.Source("llm.providers.main.api_key"); got != "env" {
		t.Errorf("source api_key = %q, want env", got)
	}
	if got := snap.Source("llm.default_model"); got != "file" {
		t.Errorf("source default_model = %q, want file", got)
	}
	if got := snap.Source("rules.quiet_window.idle_ms"); got != "default" {
		t.Errorf("source idle_ms = %q, want default", got)
	}

	// channel defaults normalized
	ch := cfg.Channels[0]
	if ch.Access.C2CMode != "allowlist" || ch.Access.GroupMode != "allowlist" {
		t.Errorf("channel access default = %+v", ch.Access)
	}
	if !ch.Enabled || !ch.Streaming || ch.TextChunkLimit != 4500 {
		t.Errorf("channel defaults = %+v", ch)
	}
}

func TestEnvMissingIsError(t *testing.T) {
	_, err := Load([]byte(baseYAML), Options{Env: envMap(nil)})
	if err == nil || !strings.Contains(err.Error(), "TEST_API_KEY") {
		t.Fatalf("want missing env error, got %v", err)
	}
}

func TestEnvDefaultSyntax(t *testing.T) {
	y := `
llm:
  default_provider: main
  default_model: m
  providers:
    main:
      type: openai-compatible
      base_url: ${BASE_URL:-https://fallback.example/v1}
      api_key: k
`
	m, err := Load([]byte(y), Options{Env: envMap(nil)})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := m.Current().Config().LLM.Providers["main"].BaseURL; got != "https://fallback.example/v1" {
		t.Errorf("base_url = %q", got)
	}
	if m.Current().Source("llm.providers.main.base_url") != "env" {
		t.Errorf("expected env source for ${} leaf")
	}
}

func TestFileLocksDBAtLoad(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{
		Env: envMap(map[string]string{"TEST_API_KEY": "k"}),
		DB: map[string]json.RawMessage{
			"llm.default_model":   json.RawMessage(`"from-db"`),
			"rules.sticker_level": json.RawMessage(`"active"`),
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg := m.Current().Config()
	if cfg.LLM.DefaultModel != "gpt-4o-mini" {
		t.Errorf("file should win over db, got %q", cfg.LLM.DefaultModel)
	}
	if cfg.Rules.StickerLevel != "active" {
		t.Errorf("db should override default, got %q", cfg.Rules.StickerLevel)
	}
	if got := m.Current().Source("rules.sticker_level"); got != "db" {
		t.Errorf("source = %q, want db", got)
	}
	var found bool
	for _, w := range m.Warnings() {
		if strings.Contains(w, "llm.default_model") && strings.Contains(w, "locked by file") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected lock warning, got %v", m.Warnings())
	}
}

func TestSetDynamicLockedAndRejected(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	err = m.SetDynamic("llm.default_model", json.RawMessage(`"other"`))
	var le *LockedError
	if !errors.As(err, &le) || le.By != "file" {
		t.Fatalf("want LockedError by file, got %v", err)
	}
	if !errors.Is(err, ErrNotDynamic) {
		t.Errorf("LockedError should wrap ErrNotDynamic")
	}

	// dynamic key fed by ${ENV} is locked with By=env
	envYAML := baseYAML + "rules:\n  sticker_level: ${STICKER_LEVEL:-normal}\n"
	me, err := Load([]byte(envYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k", "STICKER_LEVEL": "quiet"})})
	if err != nil {
		t.Fatalf("Load envYAML: %v", err)
	}
	err = me.SetDynamic("rules.sticker_level", json.RawMessage(`"active"`))
	if !errors.As(err, &le) || le.By != "env" {
		t.Fatalf("want LockedError by env, got %v", err)
	}
	if got := me.Current().Config().Rules.StickerLevel; got != "quiet" {
		t.Errorf("sticker_level = %q, want quiet", got)
	}

	if err := m.SetDynamic("server.listen", json.RawMessage(`"0.0.0.0:1"`)); !errors.Is(err, ErrNotDynamic) {
		t.Errorf("want ErrNotDynamic, got %v", err)
	}

	// valid dynamic update not in file
	if err := m.SetDynamic("rules.wake.strong", json.RawMessage(`["peanuts","peanut"]`)); err != nil {
		t.Fatalf("SetDynamic strong: %v", err)
	}
	if got := m.Current().Config().Rules.Wake.Strong; len(got) != 2 || got[0] != "peanuts" {
		t.Errorf("strong = %v", got)
	}
	if got := m.Current().Source("rules.wake.strong"); got != "db" {
		t.Errorf("source = %q, want db", got)
	}

	// invalid dynamic value must not replace snapshot
	before := m.Current()
	if err := m.SetDynamic("rules.sticker_level", json.RawMessage(`"bogus"`)); err == nil {
		t.Fatal("expected validation error for bogus sticker_level")
	}
	if m.Current() != before {
		t.Errorf("snapshot changed after failed SetDynamic")
	}

	// channel-level dynamic key
	if err := m.SetDynamic("channels.0.access.group_mode", json.RawMessage(`"open"`)); err != nil {
		t.Fatalf("SetDynamic channel access: %v", err)
	}
	if got := m.Current().Config().Channels[0].Access.GroupMode; got != "open" {
		t.Errorf("group_mode = %q", got)
	}
	if err := m.SetDynamic("channels.9.access.group_mode", json.RawMessage(`"open"`)); err == nil {
		t.Errorf("out of range channel index should fail")
	}
}

func TestPresetsConfig(t *testing.T) {
	y := baseYAML + `
presets:
  default:
    description: 日常
    prompt: "简短回答"
    tools: ["qq_send"]
  code:
    description: 写代码
    tools: ["qq_send", "send_file"]
`
	m, err := Load([]byte(y), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg := m.Current().Config()
	if len(cfg.Presets) != 2 || cfg.Presets["default"].Prompt != "简短回答" {
		t.Fatalf("presets = %+v", cfg.Presets)
	}
	if cfg.Agent.Context.WindowTokens != 64000 {
		t.Errorf("window_tokens default = %d", cfg.Agent.Context.WindowTokens)
	}
	bad := baseYAML + "\npresets:\n  code:\n    tools: [\"\"]\n"
	if _, err := Load([]byte(bad), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})}); err == nil || !strings.Contains(err.Error(), "presets.code.tools") {
		t.Fatalf("want preset tool validation error, got %v", err)
	}
}

func TestValidationErrors(t *testing.T) {
	good := map[string]string{"TEST_API_KEY": "k"}
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"unknown field", baseYAML + "\nbogus_key: 1\n", "bogus"},
		{"missing provider", "llm:\n  default_provider: x\n  default_model: m\n", "not defined"},
		{"bad log level", strings.Replace(baseYAML, "llm:", "log:\n  level: loud\nllm:", 1), "log.level"},
		{"dup channel", baseYAML + "  - id: qq-main\n    kind: qqofficial\n    enabled: false\n", "duplicated"},
		{"bad quiet window", baseYAML + "\nrules:\n  quiet_window:\n    idle_ms: 1000\n    max_wait_ms: 0\n", "max_wait_ms"},
		{"bad embedder", baseYAML + "\nmemory:\n  embedder:\n    type: openai-compatible\n", "embedder"},
		{"bad consolidate schedule", baseYAML + "\nmemory:\n  consolidate:\n    schedule: \"bogus\"\n", "memory.consolidate.schedule"},
		{"missing consolidate schedule", baseYAML + "\nmemory:\n  consolidate:\n    enabled: true\n    schedule: \"\"\n", "memory.consolidate.schedule"},
		{"bad compression", baseYAML + "\nagent:\n  context:\n    compress_at_ratio: 1.5\n", "compress_at_ratio"},
		{"zero ask timeout", baseYAML + "\ntools:\n  ask_question:\n    timeout: 0s\n", "ask_question.timeout"},
		{"bad qq_send mode", baseYAML + "\ntools:\n  qq_send:\n    mode: bogus\n", "tools.qq_send.mode"},
		{"zero approval ttl", baseYAML + "\ntools:\n  approval:\n    ttl: 0s\n", "approval.ttl"},
		{"bad schedule threshold", baseYAML + "\nschedule:\n  threshold: 0\n", "schedule.threshold"},
		{"negative schedule cooldown", baseYAML + "\nschedule:\n  cooldown_minutes: -1\n", "schedule.cooldown_minutes"},
		{"bad schedule quiet hour", baseYAML + "\nschedule:\n  quiet_start: 24\n", "schedule.quiet_start"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load([]byte(tc.yaml), Options{Env: envMap(good)})
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestEmptyFileUsesDefaultsButFailsLLM(t *testing.T) {
	if _, err := Load(nil, Options{Env: envMap(nil)}); err == nil || !strings.Contains(err.Error(), "default_provider") {
		t.Fatalf("want default_provider error, got %v", err)
	}
}

func TestEmptyOwnersWarning(t *testing.T) {
	y := `
llm:
  default_provider: p
  default_model: m
  providers:
    p:
      type: openai-compatible
      base_url: http://x
      api_key: k
channels:
  - id: c
    kind: qqofficial
    app_id: a
    app_secret: b
`
	m, err := Load([]byte(y), Options{Env: envMap(nil)})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var found bool
	for _, w := range m.Warnings() {
		if strings.Contains(w, "owners is empty") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected owners warning, got %v", m.Warnings())
	}
}

func TestBindableChannelCredentials(t *testing.T) {
	y := `
llm:
  default_provider: p
  default_model: m
  providers:
    p:
      type: openai-compatible
      base_url: http://x
      api_key: k
channels:
  - id: qq-main
    kind: qqofficial
`
	m, err := Load([]byte(y), Options{Env: envMap(nil)})
	if err != nil {
		t.Fatalf("Load unbound channel: %v", err)
	}
	snap := m.Current()
	if snap.Config().Channels[0].AppID != "" {
		t.Fatalf("app_id should be empty before bind")
	}
	var found bool
	for _, w := range snap.Warnings() {
		if strings.Contains(w, "扫码绑定") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected unbound warning, got %v", snap.Warnings())
	}

	// Bind credentials atomically through dynamic settings.
	err = m.SetDynamicMany(map[string]json.RawMessage{
		"channels.0.app_id":     json.RawMessage(`"1001"`),
		"channels.0.app_secret": json.RawMessage(`"sec"`),
	})
	if err != nil {
		t.Fatalf("SetDynamicMany: %v", err)
	}
	snap = m.Current()
	ch := snap.Config().Channels[0]
	if ch.AppID != "1001" || ch.AppSecret != "sec" {
		t.Fatalf("channel after bind = %+v", ch)
	}
	if snap.Source("channels.0.app_id") != "db" || snap.Source("channels.0.app_secret") != "db" {
		t.Errorf("sources = %q / %q", snap.Source("channels.0.app_id"), snap.Source("channels.0.app_secret"))
	}
	for _, w := range snap.Warnings() {
		if strings.Contains(w, "扫码绑定") {
			t.Errorf("unbound warning should disappear after bind: %v", snap.Warnings())
		}
	}

	// Unset both keys restores the unbound state.
	if err := m.UnsetDynamic("channels.0.app_id", "channels.0.app_secret"); err != nil {
		t.Fatalf("UnsetDynamic: %v", err)
	}
	snap = m.Current()
	if snap.Config().Channels[0].AppID != "" || snap.Config().Channels[0].AppSecret != "" {
		t.Fatalf("channel still bound after unset: %+v", snap.Config().Channels[0])
	}
	if snap.Source("channels.0.app_id") != "default" {
		t.Errorf("source after unset = %q", snap.Source("channels.0.app_id"))
	}
}

func TestCredentialsLockedByFileOrEnv(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	err = m.SetDynamic("channels.0.app_id", json.RawMessage(`"2002"`))
	var le *LockedError
	if !errors.As(err, &le) || le.By != "file" || le.Key != "channels.0.app_id" {
		t.Fatalf("want LockedError by file, got %v", err)
	}
	if err := m.UnsetDynamic("channels.0.app_secret"); !errors.As(err, &le) || le.By != "file" {
		t.Fatalf("unset locked credential should fail with LockedError, got %v", err)
	}

	envYAML := `
llm:
  default_provider: p
  default_model: m
  providers:
    p:
      type: openai-compatible
      base_url: http://x
      api_key: k
channels:
  - id: qq-main
    kind: qqofficial
    app_id: ${QQ_ID}
    app_secret: ${QQ_SECRET}
`
	me, err := Load([]byte(envYAML), Options{Env: envMap(map[string]string{"QQ_ID": "1", "QQ_SECRET": "2"})})
	if err != nil {
		t.Fatalf("Load env creds: %v", err)
	}
	err = me.SetDynamic("channels.0.app_secret", json.RawMessage(`"x"`))
	if !errors.As(err, &le) || le.By != "env" {
		t.Fatalf("want LockedError by env, got %v", err)
	}
}

func TestSetDynamicManyIsAtomic(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	before := m.Current()
	// One key is locked, so neither update may apply.
	err = m.SetDynamicMany(map[string]json.RawMessage{
		"rules.sticker_level": json.RawMessage(`"active"`),
		"llm.default_model":   json.RawMessage(`"other"`),
	})
	if err == nil {
		t.Fatal("expected locked error")
	}
	if m.Current() != before {
		t.Fatalf("snapshot changed after rejected SetDynamicMany")
	}
	if m.Current().Config().Rules.StickerLevel != "normal" {
		t.Errorf("sticker_level = %q", m.Current().Config().Rules.StickerLevel)
	}
}

func TestExampleConfigLoads(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "configs", "config.example.yaml"))
	if err != nil {
		t.Fatalf("read example config: %v", err)
	}
	env := envMap(map[string]string{"DEEPSEEK_API_KEY": "sk-test"})
	m, err := Load(data, Options{Env: env})
	if err != nil {
		t.Fatalf("Load example: %v", err)
	}
	cfg := m.Current().Config()
	if cfg.Server.Listen != "127.0.0.1:8787" || cfg.LLM.DefaultProvider != "deepseek" || cfg.LLM.DefaultModel != "deepseek-chat" {
		t.Fatalf("unexpected core config: %+v", cfg.Server)
	}
	if len(cfg.Channels) != 1 || cfg.Channels[0].ID != "qq-main" || cfg.Channels[0].AppID != "" || cfg.Channels[0].AppSecret != "" {
		t.Fatalf("channels = %+v", cfg.Channels)
	}
	if got := m.Current().Source("channels.0.app_id"); got != "default" {
		t.Errorf("app_id source = %q, want default (bindable)", got)
	}
	foundUnbound := false
	for _, w := range m.Warnings() {
		if strings.Contains(w, "扫码绑定") {
			foundUnbound = true
		}
	}
	if !foundUnbound {
		t.Errorf("expected unbound warning, got %v", m.Warnings())
	}
	if cfg.Rules.StickerLevel != "normal" || cfg.Stickers.Dir != "data/stickers" {
		t.Fatalf("sticker config: level=%q dir=%q", cfg.Rules.StickerLevel, cfg.Stickers.Dir)
	}
	if !cfg.Media.Enabled || cfg.Media.MaxMB != 200 || cfg.Media.TTLHours != 24 || cfg.Media.DailyLimit != 200 {
		t.Fatalf("media config = %+v", cfg.Media)
	}
	if cfg.Memory.Embedder.Type != "none" || !cfg.Memory.Enabled {
		t.Fatalf("memory config = %+v", cfg.Memory)
	}
	foundOwnerWarn := false
	for _, w := range m.Warnings() {
		if strings.Contains(w, "owners is empty") {
			foundOwnerWarn = true
		}
	}
	if !foundOwnerWarn {
		t.Fatalf("expected owners empty warning, got %v", m.Warnings())
	}
}
