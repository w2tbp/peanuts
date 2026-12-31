package config

import (
	"encoding/json"
	"testing"
)

func TestMigrateLegacyChannelKeys(t *testing.T) {
	file := []byte(`channels:
  - id: qq-main
    kind: qqofficial
  - id: qq-second
    kind: qqofficial
`)
	db := map[string]json.RawMessage{
		"channels.0.app_id":              json.RawMessage(`"1001"`),
		"channels.0.app_secret":          json.RawMessage(`"sec"`),
		"channels.1.rules.sticker_level": json.RawMessage(`"quiet"`),
		"channels.9.app_id":              json.RawMessage(`"stale-index"`),
		"channels.qq-main.owners":        json.RawMessage(`["owner"]`),
		"bots.qq-third":                  json.RawMessage(`{"id":"qq-third"}`),
		"rules.sticker_level":            json.RawMessage(`"normal"`),
	}
	// An ID-form key wins over the legacy index form.
	updates, unsets := MigrateLegacyChannelKeys(file, db)
	if got := string(updates["channels.qq-main.app_id"]); got != `"1001"` {
		t.Errorf("app_id migration = %q", got)
	}
	if got := string(updates["channels.qq-main.app_secret"]); got != `"sec"` {
		t.Errorf("app_secret migration = %q", got)
	}
	if got := string(updates["channels.qq-second.rules.sticker_level"]); got != `"quiet"` {
		t.Errorf("rules migration = %q", got)
	}
	wantUnsets := map[string]bool{
		"channels.0.app_id": false, "channels.0.app_secret": false,
		"channels.1.rules.sticker_level": false,
	}
	for _, k := range unsets {
		if _, ok := wantUnsets[k]; !ok {
			t.Errorf("unexpected unset %q", k)
		}
		wantUnsets[k] = true
	}
	for k, seen := range wantUnsets {
		if !seen {
			t.Errorf("missing unset %q", k)
		}
	}
	for _, k := range []string{"channels.9.app_id", "channels.qq-main.owners", "bots.qq-third", "rules.sticker_level"} {
		if _, ok := updates[k]; ok {
			t.Errorf("unexpected update %q", k)
		}
	}
}

func TestMigrateLegacyChannelKeysPrefersExistingIDKey(t *testing.T) {
	file := []byte("channels:\n  - id: qq-main\n")
	db := map[string]json.RawMessage{
		"channels.0.app_id":       json.RawMessage(`"old"`),
		"channels.qq-main.app_id": json.RawMessage(`"new"`),
	}
	updates, unsets := MigrateLegacyChannelKeys(file, db)
	if len(updates) != 0 {
		t.Errorf("updates = %v, want none", updates)
	}
	if len(unsets) != 1 || unsets[0] != "channels.0.app_id" {
		t.Errorf("unsets = %v", unsets)
	}
}

func TestMigrateLegacyChannelKeysInvalidFile(t *testing.T) {
	if updates, unsets := MigrateLegacyChannelKeys([]byte("channels: ["), nil); len(updates) != 0 || len(unsets) != 0 {
		t.Errorf("invalid yaml should be a no-op: %v / %v", updates, unsets)
	}
}
