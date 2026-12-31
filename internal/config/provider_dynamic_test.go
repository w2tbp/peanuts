package config

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestDynamicProviderOverrides(t *testing.T) {
	base := []byte(`
server:
  listen: 127.0.0.1:8787
llm:
  default_provider: deepseek
  default_model: deepseek-chat
  providers:
    deepseek:
      type: openai-compatible
      base_url: https://api.deepseek.com/v1
      api_key: ${DEEPSEEK_API_KEY}
      models: [deepseek-chat]
`)
	env := func(k string) (string, bool) {
		if k == "DEEPSEEK_API_KEY" {
			return "sk-real", true
		}
		return "", false
	}
	m, err := Load(base, Options{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]json.RawMessage{
		"llm.providers.custom.type":     json.RawMessage(`"anthropic-compatible"`),
		"llm.providers.custom.base_url": json.RawMessage(`"https://api.anthropic.com"`),
		"llm.providers.custom.api_key":  json.RawMessage(`"custom-key"`),
		"llm.providers.custom.models":   json.RawMessage(`["claude-sonnet-4-5"]`),
	}
	if err := m.CheckDynamic(set, nil); err != nil {
		t.Fatalf("check dynamic: %v", err)
	}
	if err := m.SetDynamicMany(set); err != nil {
		t.Fatalf("apply dynamic: %v", err)
	}
	pc, ok := m.Current().Config().LLM.Providers["custom"]
	if !ok || pc.Type != ProviderAnthropicCompatible || pc.APIKey != "custom-key" || len(pc.Models) != 1 {
		t.Fatalf("custom provider = %+v", pc)
	}
	if pc.EffectiveBaseURL() != "https://api.anthropic.com" {
		t.Errorf("effective base url = %q", pc.EffectiveBaseURL())
	}
	if _, ok := m.Current().Sources()["llm.providers.custom.base_url"]; !ok {
		t.Error("db source missing")
	}

	// File/env-locked provider fields must reject overrides.
	locked := map[string]json.RawMessage{
		"llm.providers.deepseek.api_key": json.RawMessage(`"other"`),
	}
	if err := m.CheckDynamic(locked, nil); err == nil {
		t.Fatal("expected locked error for deepseek.api_key")
	} else {
		var le *LockedError
		if !errors.As(err, &le) || le.By != "env" {
			t.Fatalf("locked error = %v", err)
		}
	}

	// Unsetting DB keys removes the provider cleanly.
	unset := []string{
		"llm.providers.custom.type",
		"llm.providers.custom.base_url",
		"llm.providers.custom.api_key",
		"llm.providers.custom.models",
	}
	if err := m.UnsetDynamic(unset...); err != nil {
		t.Fatalf("unset: %v", err)
	}
	if _, ok := m.Current().Config().LLM.Providers["custom"]; ok {
		t.Fatal("custom provider still present after unset")
	}
}
