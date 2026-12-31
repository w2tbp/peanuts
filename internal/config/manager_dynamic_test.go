package config

import (
	"encoding/json"
	"errors"
	"sort"
	"testing"
)

func TestCheckAndApplyDynamic(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	before := m.Current()
	set := map[string]json.RawMessage{
		"rules.sticker_level": json.RawMessage(`"active"`),
		"memory.enabled":      json.RawMessage(`false`),
	}
	if err := m.CheckDynamic(set, nil); err != nil {
		t.Fatalf("CheckDynamic: %v", err)
	}
	if m.Current() != before {
		t.Fatal("CheckDynamic must not publish a new snapshot")
	}

	if err := m.ApplyDynamic(set, nil); err != nil {
		t.Fatalf("ApplyDynamic: %v", err)
	}
	snap := m.Current()
	cfg := snap.Config()
	if cfg.Rules.StickerLevel != "active" || cfg.Memory.Enabled {
		t.Fatalf("after apply: sticker=%q memory=%v", cfg.Rules.StickerLevel, cfg.Memory.Enabled)
	}
	if snap.Source("rules.sticker_level") != "db" || snap.Source("memory.enabled") != "db" {
		t.Errorf("sources = %q / %q", snap.Source("rules.sticker_level"), snap.Source("memory.enabled"))
	}
	raw := snap.Map()
	if raw["memory"].(map[string]any)["enabled"] != false {
		t.Errorf("Map not updated: %v", raw["memory"])
	}

	// Unset restores the default.
	if err := m.ApplyDynamic(nil, []string{"memory.enabled"}); err != nil {
		t.Fatalf("ApplyDynamic unset: %v", err)
	}
	if !m.Current().Config().Memory.Enabled {
		t.Error("memory.enabled should fall back to default true")
	}
	if m.Current().Source("memory.enabled") != "default" {
		t.Errorf("source after unset = %q", m.Current().Source("memory.enabled"))
	}
}

func TestCheckDynamicRejectsLockedAndInvalid(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var le *LockedError
	err = m.CheckDynamic(map[string]json.RawMessage{"channels.0.app_id": json.RawMessage(`"999"`)}, nil)
	if !errors.As(err, &le) || le.By != "file" || le.Key != "channels.0.app_id" {
		t.Fatalf("CheckDynamic locked = %v", err)
	}
	err = m.CheckDynamic(map[string]json.RawMessage{"server.listen": json.RawMessage(`"x"`)}, nil)
	if err == nil {
		t.Fatal("CheckDynamic must reject non-dynamic key")
	}
	err = m.CheckDynamic(map[string]json.RawMessage{"rules.sticker_level": json.RawMessage(`"bogus"`)}, nil)
	if err == nil {
		t.Fatal("CheckDynamic must validate values")
	}

	before := m.Current()
	if err := m.ApplyDynamic(map[string]json.RawMessage{"rules.sticker_level": json.RawMessage(`"bogus"`)}, nil); err == nil {
		t.Fatal("ApplyDynamic invalid value should fail")
	}
	if m.Current() != before {
		t.Fatal("failed ApplyDynamic must not publish")
	}
	// Atomic: a locked key rejects the whole batch.
	if err := m.ApplyDynamic(map[string]json.RawMessage{
		"rules.sticker_level":   json.RawMessage(`"quiet"`),
		"channels.0.app_secret": json.RawMessage(`"x"`),
	}, nil); err == nil {
		t.Fatal("expected locked error")
	}
	if m.Current().Config().Rules.StickerLevel != "normal" {
		t.Errorf("sticker_level changed after rejected batch")
	}
}

func TestDynamicKeysAndSnapshotCopies(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	keys := DynamicKeys(1)
	want := []string{
		"channels.0.access.c2c_allow",
		"channels.0.access.c2c_deny",
		"channels.0.access.c2c_mode",
		"channels.0.access.group_allow",
		"channels.0.access.group_deny",
		"channels.0.access.group_mode",
		"channels.0.app_id",
		"channels.0.app_secret",
		"channels.0.enabled",
		"channels.0.owners",
		"channels.0.streaming",
		"channels.0.text_chunk_limit",
		"channels.0.rules.sticker_level",
		"channels.0.rules.wake.enabled",
		"channels.0.rules.wake.strong",
		"channels.0.rules.wake.weak",
		"channels.0.rules.wake.excludes",
		"channels.0.rules.quiet_window.idle_ms",
		"channels.0.rules.quiet_window.empty_shell_ms",
		"channels.0.rules.quiet_window.max_wait_ms",
		"channels.0.rules.quiet_window.max_fragments",
		"memory.enabled",
		"memory.consolidate.enabled",
		"memory.consolidate.schedule",
		"media.enabled",
		"agent.show_reasoning",
		"tools.qq_send.mode",
		"tts.enabled",
		"tts.format",
		"tts.max_chars",
		"tts.model",
		"tts.provider",
		"tts.speed",
		"tts.voice",
		"schedule.enabled",
		"schedule.threshold",
		"schedule.cooldown_minutes",
		"schedule.hourly_cap",
		"schedule.quiet_start",
		"schedule.quiet_end",
		"schedule.goodnight_minutes",
	}
	has := make(map[string]bool, len(keys))
	for _, k := range keys {
		has[k] = true
	}
	for _, k := range want {
		if !has[k] {
			t.Errorf("DynamicKeys missing %q", k)
		}
	}
	if !sort.StringsAreSorted(keys) {
		t.Errorf("DynamicKeys should be sorted")
	}
	if len(keys) != len(DynamicKeys(0))+len(channelFields) {
		t.Errorf("per-channel dynamic key count = %d, want %d", len(keys)-len(DynamicKeys(0)), len(channelFields))
	}

	snap := m.Current()
	raw := snap.Map()
	raw["rules"].(map[string]any)["sticker_level"] = "mutated"
	if snap.Config().Rules.StickerLevel != "normal" {
		t.Error("Map must return a deep copy")
	}
	srcs := snap.Sources()
	srcs["llm.default_model"] = "mutated"
	if snap.Source("llm.default_model") != "file" {
		t.Error("Sources must return a copy")
	}
}

func TestDynamicScheduleSettings(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sc := m.Current().Config().Schedule
	if sc.Enabled || sc.Threshold != 60 || sc.CooldownMinutes != 180 || sc.HourlyCap != 1 || sc.QuietStart != 1 || sc.QuietEnd != 8 || sc.GoodnightMinutes != 90 {
		t.Fatalf("schedule defaults = %+v", sc)
	}
	if err := m.CheckDynamic(map[string]json.RawMessage{"schedule.threshold": json.RawMessage(`101`)}, nil); err == nil {
		t.Fatal("threshold 101 should be rejected")
	}
	if err := m.CheckDynamic(map[string]json.RawMessage{"schedule.quiet_end": json.RawMessage(`24`)}, nil); err == nil {
		t.Fatal("quiet_end 24 should be rejected")
	}
	if err := m.ApplyDynamic(map[string]json.RawMessage{
		"schedule.enabled":           json.RawMessage(`true`),
		"schedule.threshold":         json.RawMessage(`75`),
		"schedule.cooldown_minutes":  json.RawMessage(`30`),
		"schedule.hourly_cap":        json.RawMessage(`3`),
		"schedule.quiet_start":       json.RawMessage(`23`),
		"schedule.quiet_end":         json.RawMessage(`7`),
		"schedule.goodnight_minutes": json.RawMessage(`0`),
	}, nil); err != nil {
		t.Fatalf("ApplyDynamic schedule: %v", err)
	}
	sc = m.Current().Config().Schedule
	if !sc.Enabled || sc.Threshold != 75 || sc.CooldownMinutes != 30 || sc.HourlyCap != 3 || sc.QuietStart != 23 || sc.QuietEnd != 7 || sc.GoodnightMinutes != 0 {
		t.Fatalf("schedule after apply = %+v", sc)
	}
	if err := m.UnsetDynamic("schedule.threshold"); err != nil {
		t.Fatalf("UnsetDynamic: %v", err)
	}
	if m.Current().Config().Schedule.Threshold != 60 {
		t.Fatalf("threshold after unset = %d", m.Current().Config().Schedule.Threshold)
	}
}

func TestDynamicConsolidateSettings(t *testing.T) {
	m, err := Load([]byte(baseYAML), Options{Env: envMap(map[string]string{"TEST_API_KEY": "k"})})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := m.CheckDynamic(map[string]json.RawMessage{
		"memory.consolidate.schedule": json.RawMessage(`"bad"`),
	}, nil); err == nil {
		t.Fatal("invalid consolidate schedule should be rejected")
	}

	set := map[string]json.RawMessage{
		"memory.consolidate.enabled":  json.RawMessage(`false`),
		"memory.consolidate.schedule": json.RawMessage(`""`),
	}
	if err := m.ApplyDynamic(set, nil); err != nil {
		t.Fatalf("ApplyDynamic disable: %v", err)
	}
	mc := m.Current().Config().Memory.Consolidate
	if mc.Enabled || mc.Schedule != "" {
		t.Fatalf("after disable: %+v", mc)
	}

	if err := m.ApplyDynamic(map[string]json.RawMessage{
		"memory.consolidate.enabled":  json.RawMessage(`true`),
		"memory.consolidate.schedule": json.RawMessage(`"15 3 * * *"`),
	}, nil); err != nil {
		t.Fatalf("ApplyDynamic enable: %v", err)
	}
	mc = m.Current().Config().Memory.Consolidate
	if !mc.Enabled || mc.Schedule != "15 3 * * *" {
		t.Fatalf("after enable: %+v", mc)
	}

	if err := m.ApplyDynamic(nil, []string{"memory.consolidate.enabled", "memory.consolidate.schedule"}); err != nil {
		t.Fatalf("ApplyDynamic unset: %v", err)
	}
	mc = m.Current().Config().Memory.Consolidate
	if !mc.Enabled || mc.Schedule != "0 4 * * *" {
		t.Fatalf("after unset: %+v", mc)
	}
}

func TestValidChannelIDRejectsNumericIDs(t *testing.T) {
	for _, id := range []string{"0", "1", "123", "007"} {
		if ValidChannelID(id) {
			t.Errorf("ValidChannelID(%q) = true, want false (legacy array-index alias)", id)
		}
	}
	for _, id := range []string{"qq-main", "bot_2", "a1", "0-bot", "_0"} {
		if !ValidChannelID(id) {
			t.Errorf("ValidChannelID(%q) = false, want true", id)
		}
	}
}
