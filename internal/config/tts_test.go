package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTTSDefaultsAndDynamicKeys(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	tt := m.Current().Config().TTS
	if tt.Enabled || tt.Provider != "" || tt.Model != "tts-1" || tt.Voice != "alloy" || tt.Format != "mp3" || tt.Speed != 1.0 || tt.MaxChars != 500 {
		t.Fatalf("tts defaults = %+v", tt)
	}
	keys := DynamicKeys(0)
	has := make(map[string]bool, len(keys))
	for _, k := range keys {
		has[k] = true
	}
	for _, k := range []string{
		"tts.enabled", "tts.provider", "tts.model", "tts.voice", "tts.format", "tts.speed", "tts.max_chars",
	} {
		if !isDynamicKey(k) || !has[k] {
			t.Errorf("tts key %q missing from dynamic keys", k)
		}
	}
}

func TestTTSYAMLAndValidation(t *testing.T) {
	withTTS := baseYAML + `
tts:
  enabled: true
  provider: main
  model: custom-tts
  voice: shimmer
  format: opus
  speed: 0.8
  max_chars: 300
`
	m, err := Load([]byte(withTTS), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load with tts: %v", err)
	}
	tt := m.Current().Config().TTS
	if !tt.Enabled || tt.Provider != "main" || tt.Model != "custom-tts" || tt.Voice != "shimmer" ||
		tt.Format != "opus" || tt.Speed != 0.8 || tt.MaxChars != 300 {
		t.Fatalf("tts from yaml = %+v", tt)
	}

	invalid := []struct {
		name string
		yaml string
	}{
		{"enabled without provider", "tts:\n  enabled: true\n"},
		{"unknown provider", "tts:\n  provider: nope\n"},
		{"bad format", "tts:\n  format: ogg\n"},
		{"speed low", "tts:\n  speed: 0.1\n"},
		{"speed high", "tts:\n  speed: 4.5\n"},
		{"max chars zero", "tts:\n  max_chars: 0\n"},
		{"max chars high", "tts:\n  max_chars: 2001\n"},
		{"empty model", "tts:\n  model: \"\"\n"},
		{"empty voice", "tts:\n  voice: \"  \"\n"},
	}
	for _, tc := range invalid {
		if _, err := Load([]byte(baseYAML+tc.yaml), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})}); err == nil {
			t.Errorf("%s: expected validation error", tc.name)
		}
	}
}

func TestTTSDynamicApplyAndUnset(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	invalid := []map[string]json.RawMessage{
		{"tts.enabled": json.RawMessage(`true`)},
		{"tts.provider": json.RawMessage(`"nope"`)},
		{"tts.format": json.RawMessage(`"ogg"`)},
		{"tts.speed": json.RawMessage(`0.1`)},
		{"tts.speed": json.RawMessage(`4.5`)},
		{"tts.max_chars": json.RawMessage(`0`)},
		{"tts.max_chars": json.RawMessage(`2001`)},
		{"tts.model": json.RawMessage(`""`)},
		{"tts.voice": json.RawMessage(`" "`)},
	}
	for _, set := range invalid {
		if err := m.CheckDynamic(set, nil); err == nil {
			t.Errorf("CheckDynamic(%v) should fail", set)
		}
	}

	set := map[string]json.RawMessage{
		"tts.enabled":   json.RawMessage(`true`),
		"tts.provider":  json.RawMessage(`"main"`),
		"tts.model":     json.RawMessage(`"gpt-4o-mini-tts"`),
		"tts.voice":     json.RawMessage(`"nova"`),
		"tts.format":    json.RawMessage(`"wav"`),
		"tts.speed":     json.RawMessage(`1.5`),
		"tts.max_chars": json.RawMessage(`200`),
	}
	if err := m.CheckDynamic(set, nil); err != nil {
		t.Fatalf("CheckDynamic valid: %v", err)
	}
	if err := m.ApplyDynamic(set, nil); err != nil {
		t.Fatalf("ApplyDynamic: %v", err)
	}
	tt := m.Current().Config().TTS
	if !tt.Enabled || tt.Provider != "main" || tt.Model != "gpt-4o-mini-tts" || tt.Voice != "nova" ||
		tt.Format != "wav" || tt.Speed != 1.5 || tt.MaxChars != 200 {
		t.Fatalf("tts after apply = %+v", tt)
	}
	if m.Current().Source("tts.enabled") != "db" || m.Current().Source("tts.format") != "db" {
		t.Fatalf("tts sources = %q / %q", m.Current().Source("tts.enabled"), m.Current().Source("tts.format"))
	}

	// Disabling and clearing the provider together is valid and restores the
	// defaults for unset keys.
	if err := m.ApplyDynamic(map[string]json.RawMessage{"tts.enabled": json.RawMessage(`false`)}, nil); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := m.UnsetDynamic("tts.format"); err != nil {
		t.Fatalf("unset format: %v", err)
	}
	if err := m.UnsetDynamic("tts.provider"); err != nil {
		t.Fatalf("unset provider: %v", err)
	}
	tt = m.Current().Config().TTS
	if tt.Enabled || tt.Provider != "" || tt.Format != "mp3" || tt.Voice != "nova" {
		t.Fatalf("tts after unset = %+v", tt)
	}
	if err := m.UnsetDynamic("tts.enabled"); err != nil {
		t.Fatalf("unset enabled: %v", err)
	}
	if m.Current().Source("tts.enabled") != "default" {
		t.Fatalf("tts.enabled source after unset = %q", m.Current().Source("tts.enabled"))
	}
}

func TestTTSValidationErrorMessages(t *testing.T) {
	_, err := Load([]byte(baseYAML+"tts:\n  enabled: true\n"), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err == nil || !strings.Contains(err.Error(), "tts.provider") {
		t.Fatalf("enabled without provider err = %v", err)
	}
	_, err = Load([]byte(baseYAML+"tts:\n  format: ogg\n"), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err == nil || !strings.Contains(err.Error(), "tts.format") {
		t.Fatalf("bad format err = %v", err)
	}
}
