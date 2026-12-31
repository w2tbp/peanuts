package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"gopkg.in/yaml.v3"

	"peanuts/internal/cron"
)

var (
	ErrNotDynamic = errors.New("key is not a dynamic setting")
)

type LockedError struct {
	Key string
	By  string // "file" | "env"
}

func (e *LockedError) Error() string {
	return fmt.Sprintf("setting %s is locked by %s", e.Key, e.By)
}

func (e *LockedError) Unwrap() error { return ErrNotDynamic }

var dynamicExact = map[string]bool{
	"llm.default_provider":              true,
	"llm.default_model":                 true,
	"agent.max_tool_iterations":         true,
	"agent.processing_timeout":          true,
	"agent.max_queue":                   true,
	"agent.history_limit":               true,
	"agent.stream_throttle_ms":          true,
	"agent.show_reasoning":              true,
	"agent.context.compress_at_ratio":   true,
	"agent.context.keep_recent":         true,
	"agent.context.window_tokens":       true,
	"rules.wake.enabled":                true,
	"rules.wake.strong":                 true,
	"rules.wake.weak":                   true,
	"rules.wake.excludes":               true,
	"rules.quiet_window.idle_ms":        true,
	"rules.quiet_window.empty_shell_ms": true,
	"rules.quiet_window.max_wait_ms":    true,
	"rules.quiet_window.max_fragments":  true,
	"rules.sticker_level":               true,
	"memory.enabled":                    true,
	"memory.consolidate.enabled":        true,
	"memory.consolidate.schedule":       true,
	"kb.enabled":                        true,
	"media.enabled":                     true,
	"tts.enabled":                       true,
	"tts.provider":                      true,
	"tts.model":                         true,
	"tts.voice":                         true,
	"tts.format":                        true,
	"tts.speed":                         true,
	"tts.max_chars":                     true,
	"schedule.enabled":                  true,
	"schedule.threshold":                true,
	"schedule.cooldown_minutes":         true,
	"schedule.hourly_cap":               true,
	"schedule.quiet_start":              true,
	"schedule.quiet_end":                true,
	"schedule.goodnight_minutes":        true,
	"tools.qq_send.mode":                true,
}

// Channel keys are indexed by channel ID so adding/removing a bot never
// shifts another bot's credentials or access lists. Numeric IDs are still
// accepted as legacy aliases (they resolve to the same array index).
var dynamicChannelRe = regexp.MustCompile(
	`^channels\.([A-Za-z0-9_-]+)\.(enabled|app_id|app_secret|streaming|text_chunk_limit|owners|access\.(c2c_mode|c2c_allow|c2c_deny|group_mode|group_allow|group_deny)|rules\.(sticker_level|wake\.(enabled|strong|weak|excludes)|quiet_window\.(idle_ms|empty_shell_ms|max_wait_ms|max_fragments)))$`,
)

var dynamicBotRe = regexp.MustCompile(`^bots\.([A-Za-z0-9_-]+)$`)

var dynamicProviderRe = regexp.MustCompile(
	`^llm\.providers\.([A-Za-z0-9_-]+)\.(type|base_url|api_key|models)$`,
)

var channelIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

var providerFields = []string{"type", "base_url", "api_key", "models"}

var channelFields = []string{
	"enabled", "app_id", "app_secret", "streaming", "text_chunk_limit", "owners",
	"access.c2c_mode", "access.c2c_allow", "access.c2c_deny",
	"access.group_mode", "access.group_allow", "access.group_deny",
	"rules.sticker_level", "rules.wake.enabled", "rules.wake.strong",
	"rules.wake.weak", "rules.wake.excludes",
	"rules.quiet_window.idle_ms", "rules.quiet_window.empty_shell_ms",
	"rules.quiet_window.max_wait_ms", "rules.quiet_window.max_fragments",
}

func isDynamicKey(key string) bool {
	return dynamicExact[key] || dynamicChannelRe.MatchString(key) ||
		dynamicBotRe.MatchString(key) || dynamicProviderRe.MatchString(key)
}

// ChannelIDFromKey reports the channel ID (or legacy numeric index) addressed
// by a dynamic channel key.
func ChannelIDFromKey(key string) (string, bool) {
	sub := dynamicChannelRe.FindStringSubmatch(key)
	if sub == nil {
		return "", false
	}
	return sub[1], true
}

// BotIDFromKey reports the ID of a bot catalog entry key.
func BotIDFromKey(key string) (string, bool) {
	sub := dynamicBotRe.FindStringSubmatch(key)
	if sub == nil {
		return "", false
	}
	return sub[1], true
}

// ProviderNameFromKey reports the provider name for a dynamic provider key.
func ProviderNameFromKey(key string) (string, bool) {
	sub := dynamicProviderRe.FindStringSubmatch(key)
	if sub == nil {
		return "", false
	}
	return sub[1], true
}

// DynamicKeys returns every dynamic setting key for channelCount channels
// with synthetic numeric IDs (kept for callers that only need key shapes).
func DynamicKeys(channelCount int) []string {
	ids := make([]string, channelCount)
	for i := range ids {
		ids[i] = strconv.Itoa(i)
	}
	return DynamicKeysFor(ids, nil)
}

// DynamicKeysFor returns dynamic keys for the given channel IDs, plus fields
// of every configured LLM provider.
func DynamicKeysFor(channelIDs []string, providers map[string]ProviderConfig) []string {
	out := make([]string, 0, len(dynamicExact)+len(channelIDs)*len(channelFields)+len(providers)*len(providerFields))
	for k := range dynamicExact {
		out = append(out, k)
	}
	for _, id := range channelIDs {
		for _, field := range channelFields {
			out = append(out, "channels."+id+"."+field)
		}
	}
	for name := range providers {
		for _, field := range providerFields {
			out = append(out, "llm.providers."+name+"."+field)
		}
	}
	sort.Strings(out)
	return out
}

// ValidChannelID reports whether an ID can safely be used as a settings key
// segment and as a per-bot data directory name. Purely numeric IDs are
// rejected so they never collide with legacy array-index aliases
// (channels.0.*).
func ValidChannelID(id string) bool {
	if !channelIDRe.MatchString(id) {
		return false
	}
	_, err := strconv.Atoi(id)
	return err != nil
}

// ChannelIDs returns the IDs of all effective channels in order.
func ChannelIDs(c *Config) []string {
	ids := make([]string, 0, len(c.Channels))
	for _, ch := range c.Channels {
		ids = append(ids, ch.ID)
	}
	return ids
}

type Options struct {
	Env func(string) (string, bool) // nil defaults to os.LookupEnv
	DB  map[string]json.RawMessage  // dynamic overrides loaded from SQLite settings
}

type Snapshot struct {
	cfg      Config
	raw      map[string]any    // effective config as a snake_case map
	sources  map[string]string // dotted path -> default | db | file | env
	warnings []string          // validation warnings for this snapshot
}

// Config returns the effective config. Callers must treat it as read-only.
func (s *Snapshot) Config() *Config { return &s.cfg }

// Map returns a copy of the effective config as a snake_case map (the same
// shape as the YAML config), suitable for admin JSON responses.
func (s *Snapshot) Map() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	return cloneMap(s.raw)
}

// Warnings returns the validation warnings of this snapshot.
func (s *Snapshot) Warnings() []string {
	if s == nil {
		return nil
	}
	return append([]string(nil), s.warnings...)
}

// Source reports where the value of a dotted key came from.
func (s *Snapshot) Source(key string) string {
	if s == nil {
		return "default"
	}
	if src, ok := s.sources[key]; ok {
		return src
	}
	return "default"
}

// Sources returns a copy of all non-default key sources (file, env, db).
func (s *Snapshot) Sources() map[string]string {
	if s == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(s.sources))
	for k, v := range s.sources {
		out[k] = v
	}
	return out
}

type Manager struct {
	mu          sync.RWMutex
	base        map[string]any // defaults merged with config.yaml
	fileSources map[string]string
	db          map[string]json.RawMessage
	snap        atomic.Pointer[Snapshot]
	rejects     []string // settings keys ignored at load time
	warnings    []string // reject reasons + validation warnings at load time
}

// Load parses the baseline YAML, expands ${ENV}, validates it, and applies
// allowed SQLite overrides. Precedence is default < db < file/env: a key
// explicitly present in config.yaml (including via ${ENV}) is locked at the
// highest priority and cannot be overridden by the DB.
func Load(file []byte, opts Options) (*Manager, error) {
	lookup := opts.Env
	if lookup == nil {
		lookup = os.LookupEnv
	}

	var rawMap map[string]any
	if len(bytes.TrimSpace(file)) > 0 {
		if err := yaml.Unmarshal(file, &rawMap); err != nil {
			return nil, fmt.Errorf("config: parse yaml: %w", err)
		}
	}
	envPaths := map[string]bool{}
	walkLeaves(rawMap, "", func(path string, val any) {
		if s, ok := val.(string); ok && strings.Contains(s, "${") {
			envPaths[path] = true
		}
	})

	expanded, err := expandEnv(file, lookup)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	// Strict decode catches unknown fields and scalar type errors early.
	if len(bytes.TrimSpace(expanded)) > 0 {
		dec := yaml.NewDecoder(bytes.NewReader(expanded))
		dec.KnownFields(true)
		var strict Config
		if err := dec.Decode(&strict); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("config: %w", err)
		}
	}

	var fileMap map[string]any
	if err := yaml.Unmarshal(expanded, &fileMap); err != nil {
		return nil, fmt.Errorf("config: parse yaml: %w", err)
	}
	if fileMap == nil {
		fileMap = map[string]any{}
	}

	fileSources := map[string]string{}
	walkLeaves(fileMap, "", func(path string, _ any) {
		if envPaths[path] {
			fileSources[path] = "env"
		} else {
			fileSources[path] = "file"
		}
	})
	// Channel keys are addressed by ID in the admin API and settings DB.
	// Keep the numeric form as a legacy alias for file/env lock checks.
	for i, id := range channelIDsFromMap(fileMap) {
		if id == "" {
			continue
		}
		numPrefix := "channels." + strconv.Itoa(i) + "."
		for path, src := range fileSources {
			if rest, ok := strings.CutPrefix(path, numPrefix); ok {
				fileSources["channels."+id+"."+rest] = src
			}
		}
	}

	defaultMap, err := structToMap(Defaults())
	if err != nil {
		return nil, err
	}
	base := cloneMap(defaultMap)
	mergeMaps(base, fileMap)

	m := &Manager{
		base:        base,
		fileSources: fileSources,
		db:          map[string]json.RawMessage{},
	}
	for _, k := range sortedRawKeys(opts.DB) {
		if msg := m.dbRejectReason(k); msg != "" {
			m.rejects = append(m.rejects, msg)
			m.warnings = append(m.warnings, msg)
			continue
		}
		m.db[k] = append(json.RawMessage(nil), opts.DB[k]...)
	}

	snap, err := m.resolve(m.db)
	if err != nil {
		return nil, err
	}
	// Persist implicitly chosen defaults into the in-memory baseline so later
	// dynamic setting updates (e.g. adding a second provider) keep them.
	if v := snap.Config().LLM.DefaultProvider; v != "" {
		if cur, _ := getPath(m.base, "llm.default_provider"); cur == "" {
			_ = setPath(m.base, "llm.default_provider", v)
		}
	}
	if v := snap.Config().LLM.DefaultModel; v != "" {
		if cur, _ := getPath(m.base, "llm.default_model"); cur == "" {
			_ = setPath(m.base, "llm.default_model", v)
		}
	}
	m.snap.Store(snap)
	m.warnings = append(m.warnings, snap.Warnings()...)
	return m, nil
}

func (m *Manager) dbRejectReason(key string) string {
	if !isDynamicKey(key) {
		return fmt.Sprintf("settings key %q ignored: not a dynamic setting", key)
	}
	if by := m.fileSources[key]; by != "" {
		return fmt.Sprintf("settings key %q ignored: locked by %s", key, by)
	}
	return ""
}

func (m *Manager) Current() *Snapshot {
	return m.snap.Load()
}

func (m *Manager) Warnings() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]string(nil), m.warnings...)
}

// RejectWarnings returns the settings keys ignored at load time (unknown
// dynamic key or locked by file/env). They stay relevant for the lifetime of
// the manager.
func (m *Manager) RejectWarnings() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]string(nil), m.rejects...)
}

// CanSet checks whether a dynamic key may be written via PATCH /settings.
func (m *Manager) CanSet(key string) error {
	if !isDynamicKey(key) {
		return fmt.Errorf("%w: %s", ErrNotDynamic, key)
	}
	if by := m.fileSources[key]; by != "" {
		return &LockedError{Key: key, By: by}
	}
	if id, ok := ChannelIDFromKey(key); ok {
		channels := m.Current().Config().Channels
		found := false
		if idx, err := strconv.Atoi(id); err == nil {
			found = idx >= 0 && idx < len(channels)
		} else {
			for _, ch := range channels {
				if ch.ID == id {
					found = true
					break
				}
			}
		}
		if !found {
			return fmt.Errorf("%w: unknown channel %s", ErrNotDynamic, id)
		}
	}
	return nil
}

// SetDynamic validates and applies an in-memory override. Persistence is the
// caller's responsibility (storage settings repo) and should happen before
// calling this method.
func (m *Manager) SetDynamic(key string, value json.RawMessage) error {
	return m.SetDynamicMany(map[string]json.RawMessage{key: value})
}

// SetDynamicMany applies several dynamic overrides atomically: either every
// key is accepted and a single new snapshot is published, or none changes.
func (m *Manager) SetDynamicMany(updates map[string]json.RawMessage) error {
	if len(updates) == 0 {
		return nil
	}
	return m.ApplyDynamic(updates, nil)
}

// UnsetDynamic removes SQLite overrides so the keys fall back to their
// file/default baseline. Removing a key locked by file/env yields
// *LockedError.
func (m *Manager) UnsetDynamic(keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	return m.ApplyDynamic(nil, keys)
}

// CheckDynamic validates that applying updates/unset would be accepted and
// produce a valid snapshot, without changing in-memory state.
func (m *Manager) CheckDynamic(updates map[string]json.RawMessage, unset []string) error {
	if len(updates) == 0 && len(unset) == 0 {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, err := m.nextDB(m.db, updates, unset, true)
	return err
}

// ApplyDynamic atomically applies updates and unsets in one new snapshot:
// either every key is accepted and published, or nothing changes.
func (m *Manager) ApplyDynamic(updates map[string]json.RawMessage, unset []string) error {
	if len(updates) == 0 && len(unset) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next, err := m.nextDB(m.db, updates, unset, false)
	if err != nil {
		return err
	}
	snap, err := m.resolve(next)
	if err != nil {
		return err
	}
	m.db = next
	m.snap.Store(snap)
	return nil
}

// nextDB builds the override map after applying updates/unset and checks key
// permissions. When skipResolve is true the caller only needs validation and
// the returned map is not resolved here (CheckDynamic resolves a copy cheaply
// via the same path).
func (m *Manager) nextDB(cur map[string]json.RawMessage, updates map[string]json.RawMessage, unset []string, validateResolve bool) (map[string]json.RawMessage, error) {
	for k := range updates {
		if err := m.CanSet(k); err != nil {
			return nil, err
		}
	}
	for _, k := range unset {
		if err := m.CanSet(k); err != nil {
			return nil, err
		}
	}
	next := make(map[string]json.RawMessage, len(cur)+len(updates)+len(unset))
	for k, v := range cur {
		next[k] = v
	}
	for k, v := range updates {
		next[k] = append(json.RawMessage(nil), v...)
	}
	for _, k := range unset {
		delete(next, k)
	}
	if validateResolve {
		if _, err := m.resolve(next); err != nil {
			return nil, err
		}
	}
	return next, nil
}

func (m *Manager) resolve(db map[string]json.RawMessage) (*Snapshot, error) {
	merged := cloneMap(m.base)
	applied := map[string]bool{}

	// bots.<id> catalog entries are channels created from the admin console.
	// They are appended to the baseline channel list before per-channel keys
	// are applied so ID-keyed settings can address them in the same snapshot.
	for _, key := range sortedRawKeys(db) {
		id, ok := BotIDFromKey(key)
		if !ok {
			continue
		}
		var val any
		if err := yaml.Unmarshal(db[key], &val); err != nil {
			return nil, fmt.Errorf("settings key %s: %w", key, err)
		}
		entry, ok := val.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("settings key %s: expected a mapping", key)
		}
		if channelIndexByID(merged, id) >= 0 {
			continue
		}
		entry["id"] = id
		if _, ok := entry["kind"]; !ok {
			entry["kind"] = "qqofficial"
		}
		arr, _ := merged["channels"].([]any)
		merged["channels"] = append(arr, entry)
		applied[key] = true
	}

	for _, key := range sortedRawKeys(db) {
		if !isDynamicKey(key) || dynamicBotRe.MatchString(key) {
			continue
		}
		var val any
		if err := yaml.Unmarshal(db[key], &val); err != nil {
			return nil, fmt.Errorf("settings key %s: %w", key, err)
		}
		path := key
		if id, ok := ChannelIDFromKey(key); ok {
			idx := channelIndexByID(merged, id)
			if idx < 0 {
				continue // stale key for a removed bot; ignore instead of shifting
			}
			path = "channels." + strconv.Itoa(idx) + "." + key[len("channels."+id+"."):]
		}
		if err := setPath(merged, path, val); err != nil {
			return nil, fmt.Errorf("settings key %s: %w", key, err)
		}
		applied[key] = true
	}

	normalizeChannels(merged)

	out, err := yaml.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("config: marshal merged: %w", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(out, &cfg); err != nil {
		return nil, fmt.Errorf("config: decode merged: %w", err)
	}
	warnings, err := validate(&cfg)
	if err != nil {
		return nil, err
	}

	sources := make(map[string]string, len(m.fileSources)+len(applied))
	for k, v := range m.fileSources {
		sources[k] = v
	}
	for k := range applied {
		sources[k] = "db"
	}
	return &Snapshot{cfg: cfg, raw: cloneMap(merged), sources: sources, warnings: warnings}, nil
}

func channelIDsFromMap(m map[string]any) []string {
	arr, _ := m["channels"].([]any)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		ch, ok := item.(map[string]any)
		if !ok {
			out = append(out, "")
			continue
		}
		id, _ := ch["id"].(string)
		out = append(out, id)
	}
	return out
}

// channelIndexByID resolves a channel ID (or legacy numeric index) to the
// position in the effective channels array.
func channelIndexByID(root map[string]any, id string) int {
	arr, _ := root["channels"].([]any)
	if idx, err := strconv.Atoi(id); err == nil && idx >= 0 && idx < len(arr) {
		return idx
	}
	for i, item := range arr {
		ch, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if cid, _ := ch["id"].(string); cid == id {
			return i
		}
	}
	return -1
}

// normalizeChannels fills per-channel defaults that cannot come from the
// top-level defaults struct (used when a channel entry omits keys).
func normalizeChannels(merged map[string]any) {
	arr, ok := merged["channels"].([]any)
	if !ok {
		return
	}
	for _, item := range arr {
		ch, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if _, ok := ch["enabled"]; !ok {
			ch["enabled"] = true
		}
		if _, ok := ch["streaming"]; !ok {
			ch["streaming"] = true
		}
		if _, ok := ch["text_chunk_limit"]; !ok {
			ch["text_chunk_limit"] = 4500
		}
		if _, ok := ch["owners"]; !ok {
			ch["owners"] = []any{}
		}
		access, ok := ch["access"].(map[string]any)
		if !ok {
			access = map[string]any{}
			ch["access"] = access
		}
		for _, k := range []string{"c2c_mode", "group_mode"} {
			if _, ok := access[k]; !ok {
				access[k] = "allowlist"
			}
		}
		for _, k := range []string{"c2c_allow", "c2c_deny", "group_allow", "group_deny"} {
			if _, ok := access[k]; !ok {
				access[k] = []any{}
			}
		}
	}
}

func structToMap(v any) (map[string]any, error) {
	b, err := yaml.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("config: marshal defaults: %w", err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("config: decode defaults: %w", err)
	}
	return m, nil
}

func sortedRawKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func validAccessMode(m string) bool {
	return m == "open" || m == "allowlist" || m == "disabled"
}

func validProviderType(t string) bool {
	for _, s := range SupportedProviderTypes() {
		if t == s {
			return true
		}
	}
	return false
}

func validate(c *Config) (warnings []string, err error) {
	if strings.TrimSpace(c.Server.Listen) == "" {
		return nil, fmt.Errorf("config: server.listen must not be empty")
	}
	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		return nil, fmt.Errorf("config: log.level %q must be debug|info|warn|error", c.Log.Level)
	}
	if c.Log.Format != "text" && c.Log.Format != "json" {
		return nil, fmt.Errorf("config: log.format %q must be text|json", c.Log.Format)
	}

	if c.LLM.DefaultProvider == "" && len(c.LLM.Providers) == 1 {
		// A single configured provider becomes the implicit default so the
		// admin console can switch defaults without file-locked keys.
		for name := range c.LLM.Providers {
			c.LLM.DefaultProvider = name
		}
	}
	if c.LLM.DefaultProvider == "" {
		return nil, fmt.Errorf("config: llm.default_provider is required")
	}
	prov, ok := c.LLM.Providers[c.LLM.DefaultProvider]
	if !ok {
		return nil, fmt.Errorf("config: llm.default_provider %q is not defined in llm.providers", c.LLM.DefaultProvider)
	}
	for name, p := range c.LLM.Providers {
		if !validProviderType(p.Type) {
			return nil, fmt.Errorf("config: llm.providers.%s.type %q is unsupported (supported: %s)", name, p.Type, strings.Join(SupportedProviderTypes(), ", "))
		}
		if p.EffectiveBaseURL() == "" {
			return nil, fmt.Errorf("config: llm.providers.%s.base_url is required", name)
		}
		if p.APIKey == "" {
			warnings = append(warnings, fmt.Sprintf("llm.providers.%s.api_key is empty", name))
		}
	}
	if strings.TrimSpace(c.LLM.DefaultModel) == "" && len(prov.Models) > 0 {
		c.LLM.DefaultModel = prov.Models[0]
	}
	if strings.TrimSpace(c.LLM.DefaultModel) == "" {
		return nil, fmt.Errorf("config: llm.default_model is required")
	}
	if prov.EffectiveBaseURL() == "" {
		return nil, fmt.Errorf("config: llm.providers.%s.base_url is required", c.LLM.DefaultProvider)
	}

	seen := map[string]bool{}
	for i, ch := range c.Channels {
		prefix := fmt.Sprintf("config: channels[%d]", i)
		if strings.TrimSpace(ch.ID) == "" {
			return nil, fmt.Errorf("%s.id is required", prefix)
		}
		if !ValidChannelID(ch.ID) {
			return nil, fmt.Errorf("%s.id %q must contain only letters, digits, '-' or '_' and cannot be purely numeric", prefix, ch.ID)
		}
		if seen[ch.ID] {
			return nil, fmt.Errorf("%s.id %q is duplicated", prefix, ch.ID)
		}
		seen[ch.ID] = true
		if ch.Rules != nil {
			if lvl := ch.Rules.StickerLevel; lvl != "" && lvl != "off" && lvl != "quiet" && lvl != "normal" && lvl != "active" {
				return nil, fmt.Errorf("%s.rules.sticker_level %q must be off|quiet|normal|active", prefix, lvl)
			}
			q := ch.Rules.QuietWindow
			if q.IdleMS < 0 || q.EmptyShellMS < 0 || q.MaxWaitMS < 0 || q.MaxFragments < 0 {
				return nil, fmt.Errorf("%s.rules.quiet_window values must be >= 0", prefix)
			}
		}
		if ch.Kind != "qqofficial" {
			return nil, fmt.Errorf("%s.kind %q is unsupported (only qqofficial)", prefix, ch.Kind)
		}
		if ch.Enabled && (ch.AppID == "" || ch.AppSecret == "") {
			warnings = append(warnings, fmt.Sprintf("channels[%d] (%s): 尚未绑定机器人凭据，请在管理台扫码绑定", i, ch.ID))
		}
		if !validAccessMode(ch.Access.C2CMode) {
			return nil, fmt.Errorf("%s.access.c2c_mode %q is invalid", prefix, ch.Access.C2CMode)
		}
		if !validAccessMode(ch.Access.GroupMode) {
			return nil, fmt.Errorf("%s.access.group_mode %q is invalid", prefix, ch.Access.GroupMode)
		}
		if ch.TextChunkLimit <= 0 {
			return nil, fmt.Errorf("%s.text_chunk_limit must be > 0", prefix)
		}
		if ch.Enabled && len(ch.Owners) == 0 {
			warnings = append(warnings, fmt.Sprintf("channels[%d] (%s): owners is empty — no one will get owner tier or owner-only tools", i, ch.ID))
		}
	}

	if c.Agent.MaxToolIterations < 1 {
		return nil, fmt.Errorf("config: agent.max_tool_iterations must be >= 1")
	}
	if c.Agent.MaxQueue < 1 {
		return nil, fmt.Errorf("config: agent.max_queue must be >= 1")
	}
	if c.Agent.HistoryLimit < 0 {
		return nil, fmt.Errorf("config: agent.history_limit must be >= 0")
	}
	if c.Agent.ProcessingTimeout.D() <= 0 {
		return nil, fmt.Errorf("config: agent.processing_timeout must be > 0")
	}
	if c.Agent.StreamThrottleMS < 0 {
		return nil, fmt.Errorf("config: agent.stream_throttle_ms must be >= 0")
	}
	if c.Agent.Context.CompressAtRatio <= 0 || c.Agent.Context.CompressAtRatio > 1 {
		return nil, fmt.Errorf("config: agent.context.compress_at_ratio must be in (0, 1]")
	}
	if c.Agent.Context.KeepRecent < 1 {
		return nil, fmt.Errorf("config: agent.context.keep_recent must be >= 1")
	}
	if c.Agent.Context.WindowTokens < 1 {
		return nil, fmt.Errorf("config: agent.context.window_tokens must be >= 1")
	}
	for name, preset := range c.Presets {
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("config: presets name must not be empty")
		}
		for i, toolName := range preset.Tools {
			if strings.TrimSpace(toolName) == "" {
				return nil, fmt.Errorf("config: presets.%s.tools[%d] must not be empty", name, i)
			}
		}
	}

	switch c.Rules.StickerLevel {
	case "off", "quiet", "normal", "active":
	default:
		return nil, fmt.Errorf("config: rules.sticker_level %q must be off|quiet|normal|active", c.Rules.StickerLevel)
	}
	qw := c.Rules.QuietWindow
	if qw.IdleMS < 0 || qw.EmptyShellMS < 0 || qw.MaxWaitMS < 0 {
		return nil, fmt.Errorf("config: rules.quiet_window durations must be >= 0")
	}
	if qw.MaxFragments < 1 {
		return nil, fmt.Errorf("config: rules.quiet_window.max_fragments must be >= 1")
	}
	if qw.IdleMS > 0 && qw.MaxWaitMS <= 0 {
		return nil, fmt.Errorf("config: rules.quiet_window.max_wait_ms must be > 0 when idle_ms is enabled")
	}

	switch c.Memory.Embedder.Type {
	case "none":
	case "openai-compatible":
		if c.Memory.Embedder.BaseURL == "" || c.Memory.Embedder.Model == "" || c.Memory.Embedder.Dims <= 0 {
			return nil, fmt.Errorf("config: memory.embedder with type openai-compatible requires base_url, model and dims > 0")
		}
	default:
		return nil, fmt.Errorf("config: memory.embedder.type %q must be none|openai-compatible", c.Memory.Embedder.Type)
	}
	if c.Memory.Retrieval.TopK < 1 || c.Memory.Retrieval.TopK > 50 {
		return nil, fmt.Errorf("config: memory.retrieval.top_k must be in [1, 50]")
	}
	if c.Memory.Retrieval.RRFK < 1 {
		return nil, fmt.Errorf("config: memory.retrieval.rrf_k must be >= 1")
	}
	if sched := strings.TrimSpace(c.Memory.Consolidate.Schedule); sched == "" {
		if c.Memory.Consolidate.Enabled {
			return nil, fmt.Errorf("config: memory.consolidate.schedule is required when consolidate is enabled")
		}
	} else if _, err := cron.Parse(sched); err != nil {
		return nil, fmt.Errorf("config: memory.consolidate.schedule: %w", err)
	}

	sc := c.Schedule
	if sc.Threshold < 1 || sc.Threshold > 100 {
		return nil, fmt.Errorf("config: schedule.threshold must be in [1, 100]")
	}
	if sc.CooldownMinutes < 0 {
		return nil, fmt.Errorf("config: schedule.cooldown_minutes must be >= 0")
	}
	if sc.HourlyCap < 0 {
		return nil, fmt.Errorf("config: schedule.hourly_cap must be >= 0")
	}
	if sc.QuietStart < 0 || sc.QuietStart > 23 || sc.QuietEnd < 0 || sc.QuietEnd > 23 {
		return nil, fmt.Errorf("config: schedule.quiet_start and quiet_end must be in [0, 23]")
	}
	if sc.GoodnightMinutes < 0 {
		return nil, fmt.Errorf("config: schedule.goodnight_minutes must be >= 0")
	}

	switch c.Tools.QQSend.Mode {
	case "auto", "tool":
	default:
		return nil, fmt.Errorf("config: tools.qq_send.mode %q must be auto|tool", c.Tools.QQSend.Mode)
	}
	if c.Tools.SendFile.MaxFiles < 1 {
		return nil, fmt.Errorf("config: tools.send_file.max_files must be >= 1")
	}
	if c.Tools.AskQuestion.Timeout <= 0 {
		return nil, fmt.Errorf("config: tools.ask_question.timeout must be > 0")
	}
	if c.Tools.Approval.TTL <= 0 {
		return nil, fmt.Errorf("config: tools.approval.ttl must be > 0")
	}

	if c.Media.MaxMB <= 0 {
		return nil, fmt.Errorf("config: media.max_mb must be > 0")
	}
	if c.Media.TTLHours < 0 {
		return nil, fmt.Errorf("config: media.ttl_hours must be >= 0")
	}
	if c.Media.DailyLimit < 0 {
		return nil, fmt.Errorf("config: media.daily_limit must be >= 0")
	}
	if c.Media.Vision.Enabled {
		if c.Media.Vision.Model == "" {
			return nil, fmt.Errorf("config: media.vision.model is required when vision is enabled")
		}
		if _, ok := c.LLM.Providers[c.Media.Vision.Provider]; !ok {
			return nil, fmt.Errorf("config: media.vision.provider %q is not defined in llm.providers", c.Media.Vision.Provider)
		}
	}

	ts := c.TTS
	if strings.TrimSpace(ts.Model) == "" {
		return nil, fmt.Errorf("config: tts.model must not be empty")
	}
	if strings.TrimSpace(ts.Voice) == "" {
		return nil, fmt.Errorf("config: tts.voice must not be empty")
	}
	switch strings.ToLower(strings.TrimSpace(ts.Format)) {
	case "mp3", "opus", "aac", "flac", "wav":
	default:
		return nil, fmt.Errorf("config: tts.format %q must be mp3|opus|aac|flac|wav", ts.Format)
	}
	if ts.Speed < 0.25 || ts.Speed > 4 {
		return nil, fmt.Errorf("config: tts.speed must be in [0.25, 4]")
	}
	if ts.MaxChars < 1 || ts.MaxChars > 2000 {
		return nil, fmt.Errorf("config: tts.max_chars must be in [1, 2000]")
	}
	if p := strings.TrimSpace(ts.Provider); p != "" {
		if _, ok := c.LLM.Providers[p]; !ok {
			return nil, fmt.Errorf("config: tts.provider %q is not defined in llm.providers", ts.Provider)
		}
	} else if ts.Enabled {
		return nil, fmt.Errorf("config: tts.provider is required when tts is enabled")
	}
	return warnings, nil
}
