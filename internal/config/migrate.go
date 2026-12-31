package config

import (
	"encoding/json"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// MigrateLegacyChannelKeys rewrites settings keys that address channels by
// array index (channels.0.app_id) to their stable ID form
// (channels.qq-main.app_id). The returned updates/unsets can be applied with a
// single storage.UpdateSettings call. Indexed keys remain accepted as legacy
// aliases by resolve, so the migration is safe to run repeatedly.
func MigrateLegacyChannelKeys(file []byte, db map[string]json.RawMessage) (map[string]json.RawMessage, []string) {
	var raw map[string]any
	if err := yaml.Unmarshal(file, &raw); err != nil {
		return nil, nil
	}
	ids := channelIDsFromMap(raw)
	updates := map[string]json.RawMessage{}
	var unsets []string
	for key, val := range db {
		id, ok := ChannelIDFromKey(key)
		if !ok {
			continue
		}
		idx, err := strconv.Atoi(id)
		if err != nil || idx < 0 || idx >= len(ids) {
			continue
		}
		target := ids[idx]
		if !channelIDRe.MatchString(target) {
			continue
		}
		rest := strings.TrimPrefix(key, "channels."+id+".")
		next := "channels." + target + "." + rest
		if _, exists := db[next]; !exists {
			updates[next] = val
		}
		unsets = append(unsets, key)
	}
	return updates, unsets
}
