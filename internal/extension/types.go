// Package extension implements an MCP (Model Context Protocol) client and
// manager for out-of-process tools. Connections are either stdio subprocesses
// or Streamable HTTP endpoints; lifecycle (connect, disable, reload, uninstall)
// recycles the underlying connection and process.
package extension

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"peanuts/internal/auth"
)

const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"

	StatusDisabled   = "disabled"
	StatusStopped    = "stopped"
	StatusConnecting = "connecting"
	StatusReady      = "ready"
	StatusError      = "error"

	// MaskedSecret is returned instead of secret env values and config fields;
	// update requests carrying it keep the stored value.
	MaskedSecret = "****"

	maxNameLen          = 32
	maxDescriptionRunes = 1000
	maxCommandLen       = 1024
	maxArgs             = 64
	maxArgLen           = 2048
	maxEnv              = 64
	maxEnvValueLen      = 4096
	maxURLLen           = 2048
	maxSchemaBytes      = 64 << 10
	maxConfigBytes      = 64 << 10
	maxConfigKeys       = 128
	maxToolConfigs      = 500
)

var (
	ErrNotFound     = errors.New("extension: not found")
	ErrToolNotFound = errors.New("extension: tool not found")
)

// InvalidError marks validation failures so admin callers can map them to 400.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

func invalidf(format string, args ...any) error {
	return &InvalidError{Msg: fmt.Sprintf(format, args...)}
}

// IsInvalid reports whether err is a validation error.
func IsInvalid(err error) bool {
	var ie *InvalidError
	return errors.As(err, &ie)
}

// Record is the persisted extension definition.
type Record struct {
	Name      string
	Spec      Spec
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Spec is the persisted extension configuration (including tool overrides).
type Spec struct {
	Name         string                  `json:"name"`
	Description  string                  `json:"description,omitempty"`
	Transport    string                  `json:"transport"`
	Command      string                  `json:"command,omitempty"`
	Args         []string                `json:"args,omitempty"`
	Env          map[string]string       `json:"env,omitempty"`
	URL          string                  `json:"url,omitempty"`
	ConfigSchema json.RawMessage         `json:"config_schema,omitempty"`
	Config       map[string]any          `json:"config,omitempty"`
	Enabled      bool                    `json:"enabled,omitempty"`
	ToolConfig   map[string]ToolOverride `json:"tool_config,omitempty"`
}

// SpecInput is what install/update callers submit. Enabled nil keeps the
// existing value on update and defaults to false on install.
type SpecInput struct {
	Name         string
	Description  string
	Transport    string
	Command      string
	Args         []string
	Env          map[string]string
	URL          string
	ConfigSchema json.RawMessage
	Config       map[string]any
	Enabled      *bool
}

// Store persists extension definitions; implemented by internal/storage.
type Store interface {
	ListExtensions(ctx context.Context) ([]Record, error)
	GetExtension(ctx context.Context, name string) (Record, error)
	SaveExtension(ctx context.Context, rec Record) error
	DeleteExtension(ctx context.Context, name string) error
}

// ToolOverride customizes one exposed MCP tool. Zero values mean the default:
// MinTier=owner, Scopes=["both"], Disabled=false.
type ToolOverride struct {
	MinTier  string   `json:"min_tier,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
	Disabled bool     `json:"disabled,omitempty"`
}

// ToolPatch updates a discovered tool; nil fields keep their current value.
type ToolPatch struct {
	MinTier *string   `json:"min_tier,omitempty"`
	Scopes  *[]string `json:"scopes,omitempty"`
	Enabled *bool     `json:"enabled,omitempty"`
}

// ToolInfo describes one discovered MCP tool and its effective policy.
type ToolInfo struct {
	Name        string          `json:"name"`
	Tool        string          `json:"tool"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	MinTier     string          `json:"min_tier"`
	Scopes      []string        `json:"scopes"`
	Enabled     bool            `json:"enabled"`
	Configured  bool            `json:"configured"`
}

// ToolSpec is an active tool exposed to the tool registry.
type ToolSpec struct {
	Extension   string
	Name        string
	Tool        string
	Description string
	InputSchema json.RawMessage
	MinTier     auth.Tier
	Scopes      []string
}

// Info is the admin-facing snapshot of one extension. Secrets are masked.
type Info struct {
	Name         string            `json:"name"`
	Description  string            `json:"description,omitempty"`
	Transport    string            `json:"transport"`
	Command      string            `json:"command,omitempty"`
	Args         []string          `json:"args,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	URL          string            `json:"url,omitempty"`
	ConfigSchema json.RawMessage   `json:"config_schema,omitempty"`
	Config       map[string]any    `json:"config,omitempty"`
	Enabled      bool              `json:"enabled"`
	Status       string            `json:"status"`
	LastError    string            `json:"last_error,omitempty"`
	Tools        []ToolInfo        `json:"tools"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

type mcpTool struct {
	Name        string
	Qualified   string
	Description string
	InputSchema json.RawMessage
}

type configSchemaDoc struct {
	Properties map[string]configSchemaProp `json:"properties"`
	Required   []string                    `json:"required"`
}

type configSchemaProp struct {
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Default     any      `json:"default"`
	Enum        []any    `json:"enum"`
	Minimum     *float64 `json:"minimum"`
	Maximum     *float64 `json:"maximum"`
	MinLength   *int     `json:"minLength"`
	MaxLength   *int     `json:"maxLength"`
	Secret      bool     `json:"secret"`
	Format      string   `json:"format"`
	WriteOnly   bool     `json:"writeOnly"`
}

func (p configSchemaProp) secret() bool {
	return p.Secret || p.Format == "password" || p.WriteOnly
}

var (
	extensionNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	envKeyRe        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	placeholderRe   = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_.-]*)\}`)
)

func sanitizeToolSegment(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "x"
	}
	return out
}

// QualifiedToolName returns the OpenAI-compatible function name for an MCP
// tool: mcp_<extension>_<tool>, sanitized to [A-Za-z0-9_-] and at most 64
// bytes. Long names get a stable hash suffix.
func QualifiedToolName(ext, tool string) string {
	base := "mcp_" + sanitizeToolSegment(strings.ToLower(ext)) + "_" + sanitizeToolSegment(tool)
	if len(base) <= 64 {
		return base
	}
	sum := sha256.Sum256([]byte(ext + "\x00" + tool))
	suffix := "_" + hex.EncodeToString(sum[:4])
	return base[:64-len(suffix)] + suffix
}

func uniqueQualifiedName(ext, tool string, used map[string]bool) string {
	name := QualifiedToolName(ext, tool)
	if !used[name] {
		return name
	}
	sum := sha256.Sum256([]byte(ext + "\x00" + tool))
	suffix := "_" + hex.EncodeToString(sum[:3])
	if len(name)+len(suffix) > 64 {
		name = name[:64-len(suffix)]
	}
	candidate := name + suffix
	for i := 1; used[candidate]; i++ {
		s := fmt.Sprintf("_%x", i+1)
		candidate = name
		if len(candidate)+len(suffix)+len(s) > 64 {
			candidate = candidate[:64-len(suffix)-len(s)]
		}
		candidate += suffix + s
	}
	return candidate
}

// ParseTier parses one of stranger/member/admin/owner.
func ParseTier(s string) (auth.Tier, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "stranger":
		return auth.TierStranger, nil
	case "member":
		return auth.TierMember, nil
	case "admin":
		return auth.TierAdmin, nil
	case "owner":
		return auth.TierOwner, nil
	default:
		return 0, invalidf("权限档位必须是 stranger、member、admin 或 owner")
	}
}

func normalizeScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return []string{"both"}, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range scopes {
		s := strings.ToLower(strings.TrimSpace(raw))
		switch s {
		case "both":
			return []string{"both"}, nil
		case "c2c", "group":
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		default:
			return nil, invalidf("适用场景必须是 both、c2c 或 group")
		}
	}
	if len(out) == 0 {
		return []string{"both"}, nil
	}
	return out, nil
}

func parseConfigSchema(raw json.RawMessage) (configSchemaDoc, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return configSchemaDoc{}, false, nil
	}
	if len(raw) > maxSchemaBytes {
		return configSchemaDoc{}, false, invalidf("配置 schema 过大（上限 %d KB）", maxSchemaBytes>>10)
	}
	var check map[string]json.RawMessage
	if err := json.Unmarshal(raw, &check); err != nil {
		return configSchemaDoc{}, false, invalidf("配置 schema 必须是合法的 JSON 对象")
	}
	var doc configSchemaDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return configSchemaDoc{}, false, invalidf("配置 schema 格式无效：%v", err)
	}
	for name := range doc.Properties {
		if strings.TrimSpace(name) == "" {
			return configSchemaDoc{}, false, invalidf("配置 schema 的属性名不能为空")
		}
	}
	return doc, true, nil
}

func numberValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func enumContains(enum []any, v any) bool {
	for _, e := range enum {
		if ef, ok := numberValue(e); ok {
			if vf, ok := numberValue(v); ok && ef == vf {
				return true
			}
			continue
		}
		if reflect.DeepEqual(e, v) {
			return true
		}
	}
	return false
}

func describeValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err == nil {
		return string(b)
	}
	return fmt.Sprint(v)
}

func validateConfigValue(name string, prop configSchemaProp, v any) error {
	label := prop.Title
	if label == "" {
		label = name
	}
	switch prop.Type {
	case "", "string":
		s, ok := v.(string)
		if !ok {
			return invalidf("配置项 %s 必须是文本", label)
		}
		n := utf8.RuneCountInString(s)
		if prop.MinLength != nil && n < *prop.MinLength {
			return invalidf("配置项 %s 长度不能少于 %d", label, *prop.MinLength)
		}
		if prop.MaxLength != nil && n > *prop.MaxLength {
			return invalidf("配置项 %s 长度不能超过 %d", label, *prop.MaxLength)
		}
	case "integer":
		f, ok := numberValue(v)
		if !ok || math.Trunc(f) != f {
			return invalidf("配置项 %s 必须是整数", label)
		}
		if prop.Minimum != nil && f < *prop.Minimum {
			return invalidf("配置项 %s 不能小于 %v", label, *prop.Minimum)
		}
		if prop.Maximum != nil && f > *prop.Maximum {
			return invalidf("配置项 %s 不能大于 %v", label, *prop.Maximum)
		}
	case "number":
		f, ok := numberValue(v)
		if !ok {
			return invalidf("配置项 %s 必须是数字", label)
		}
		if prop.Minimum != nil && f < *prop.Minimum {
			return invalidf("配置项 %s 不能小于 %v", label, *prop.Minimum)
		}
		if prop.Maximum != nil && f > *prop.Maximum {
			return invalidf("配置项 %s 不能大于 %v", label, *prop.Maximum)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return invalidf("配置项 %s 必须是布尔值", label)
		}
	}
	if len(prop.Enum) > 0 && !enumContains(prop.Enum, v) {
		vals := make([]string, 0, len(prop.Enum))
		for _, e := range prop.Enum {
			vals = append(vals, describeValue(e))
		}
		return invalidf("配置项 %s 必须是 %s 之一", label, strings.Join(vals, "、"))
	}
	return nil
}

func normalizeConfig(doc configSchemaDoc, hasSchema bool, cfg map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		out[k] = v
	}
	if hasSchema {
		for name, prop := range doc.Properties {
			if _, ok := out[name]; !ok && prop.Default != nil {
				out[name] = prop.Default
			}
		}
		for _, req := range doc.Required {
			v, ok := out[req]
			if !ok || v == nil {
				label := req
				if prop, exists := doc.Properties[req]; exists && prop.Title != "" {
					label = prop.Title
				}
				return nil, invalidf("配置项 %s 必填", label)
			}
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				label := req
				if prop, exists := doc.Properties[req]; exists && prop.Title != "" {
					label = prop.Title
				}
				return nil, invalidf("配置项 %s 必填", label)
			}
		}
		for name, prop := range doc.Properties {
			v, ok := out[name]
			if !ok || v == nil {
				continue
			}
			if err := validateConfigValue(name, prop, v); err != nil {
				return nil, err
			}
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	if len(out) > maxConfigKeys {
		return nil, invalidf("配置项过多（上限 %d）", maxConfigKeys)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, invalidf("配置无法序列化：%v", err)
	}
	if len(raw) > maxConfigBytes {
		return nil, invalidf("配置内容过大（上限 %d KB）", maxConfigBytes>>10)
	}
	return out, nil
}

func maskConfig(doc configSchemaDoc, cfg map[string]any) map[string]any {
	if len(cfg) == 0 {
		return nil
	}
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		out[k] = v
	}
	for name, prop := range doc.Properties {
		if !prop.secret() {
			continue
		}
		if v, ok := out[name]; ok && v != nil {
			if s, isStr := v.(string); isStr && s == "" {
				continue
			}
			out[name] = MaskedSecret
		}
	}
	return out
}

func mergeMaskedConfig(doc configSchemaDoc, hasSchema bool, oldCfg, incoming map[string]any) map[string]any {
	if !hasSchema {
		return incoming
	}
	out := make(map[string]any, len(incoming))
	for k, v := range incoming {
		out[k] = v
	}
	for name, prop := range doc.Properties {
		if !prop.secret() {
			continue
		}
		oldVal, hadOld := oldCfg[name]
		v, present := out[name]
		if s, ok := v.(string); ok && s == MaskedSecret {
			if hadOld {
				out[name] = oldVal
			} else {
				delete(out, name)
			}
			continue
		}
		if !present && hadOld {
			out[name] = oldVal
		}
	}
	return out
}

func maskEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if v != "" {
			out[k] = MaskedSecret
		} else {
			out[k] = ""
		}
	}
	return out
}

func mergeMaskedEnv(oldEnv, incoming map[string]string) map[string]string {
	if len(incoming) == 0 {
		return nil
	}
	out := make(map[string]string, len(incoming))
	for k, v := range incoming {
		if v == MaskedSecret {
			if ov, ok := oldEnv[k]; ok {
				out[k] = ov
				continue
			}
			out[k] = ""
			continue
		}
		out[k] = v
	}
	return out
}

// normalizeSpec validates and normalizes spec in place.
func normalizeSpec(spec *Spec) error {
	spec.Name = strings.TrimSpace(spec.Name)
	if !extensionNameRe.MatchString(spec.Name) {
		return invalidf("扩展名称只能包含小写字母、数字、-、_，以字母或数字开头，长度 1-%d", maxNameLen)
	}
	spec.Description = strings.TrimSpace(spec.Description)
	if utf8.RuneCountInString(spec.Description) > maxDescriptionRunes {
		return invalidf("扩展说明过长（上限 %d 字）", maxDescriptionRunes)
	}
	spec.Transport = strings.ToLower(strings.TrimSpace(spec.Transport))
	switch spec.Transport {
	case TransportStdio:
		spec.URL = ""
		spec.Command = strings.TrimSpace(spec.Command)
		if spec.Command == "" {
			return invalidf("stdio 扩展必须填写启动命令")
		}
		if len(spec.Command) > maxCommandLen || strings.ContainsAny(spec.Command, "\x00\r\n") {
			return invalidf("启动命令无效")
		}
		if len(spec.Args) > maxArgs {
			return invalidf("启动参数过多（上限 %d 个）", maxArgs)
		}
		for i, a := range spec.Args {
			if len(a) > maxArgLen || strings.ContainsRune(a, 0) {
				return invalidf("启动参数第 %d 项无效（上限 %d 字节）", i+1, maxArgLen)
			}
		}
		if len(spec.Env) > maxEnv {
			return invalidf("环境变量过多（上限 %d 个）", maxEnv)
		}
		for k, v := range spec.Env {
			if !envKeyRe.MatchString(k) {
				return invalidf("环境变量名 %q 无效", k)
			}
			if len(v) > maxEnvValueLen || strings.ContainsRune(v, 0) {
				return invalidf("环境变量 %s 的值无效（上限 %d 字节）", k, maxEnvValueLen)
			}
		}
	case TransportHTTP:
		spec.Command = ""
		spec.Args = nil
		spec.Env = nil
		spec.URL = strings.TrimSpace(spec.URL)
		if spec.URL == "" {
			return invalidf("HTTP 扩展必须填写 URL")
		}
		if len(spec.URL) > maxURLLen || strings.ContainsAny(spec.URL, "\x00\r\n") {
			return invalidf("扩展 URL 无效")
		}
		u, err := url.Parse(spec.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return invalidf("扩展 URL 必须是 http:// 或 https:// 地址")
		}
	default:
		return invalidf("传输方式必须是 stdio 或 http")
	}
	doc, hasSchema, err := parseConfigSchema(spec.ConfigSchema)
	if err != nil {
		return err
	}
	cfg, err := normalizeConfig(doc, hasSchema, spec.Config)
	if err != nil {
		return err
	}
	spec.Config = cfg
	if strings.TrimSpace(string(spec.ConfigSchema)) == "null" {
		spec.ConfigSchema = nil
	}
	if len(spec.ToolConfig) > maxToolConfigs {
		return invalidf("工具配置项过多（上限 %d）", maxToolConfigs)
	}
	for tool, ov := range spec.ToolConfig {
		if strings.TrimSpace(tool) == "" {
			return invalidf("工具配置的工具名不能为空")
		}
		if ov.MinTier != "" {
			if _, err := ParseTier(ov.MinTier); err != nil {
				return invalidf("工具 %s：%v", tool, err)
			}
			ov.MinTier = strings.ToLower(strings.TrimSpace(ov.MinTier))
		}
		scopes, err := normalizeScopes(ov.Scopes)
		if err != nil {
			return invalidf("工具 %s：%v", tool, err)
		}
		ov.Scopes = scopes
		spec.ToolConfig[tool] = ov
	}
	return nil
}

// effectiveOverride resolves an override against the defaults.
func effectiveOverride(ov ToolOverride) (auth.Tier, []string, bool) {
	tier := auth.TierOwner
	if ov.MinTier != "" {
		if t, err := ParseTier(ov.MinTier); err == nil {
			tier = t
		}
	}
	scopes := ov.Scopes
	if len(scopes) == 0 {
		scopes = []string{"both"}
	} else if norm, err := normalizeScopes(scopes); err == nil {
		scopes = norm
	}
	return tier, append([]string{}, scopes...), !ov.Disabled
}

func expandPlaceholders(s string, cfg map[string]any) string {
	if !strings.Contains(s, "${") || len(cfg) == 0 {
		return s
	}
	return placeholderRe.ReplaceAllStringFunc(s, func(match string) string {
		sub := placeholderRe.FindStringSubmatch(match)
		if len(sub) != 2 {
			return match
		}
		v, ok := cfg[sub[1]]
		if !ok || v == nil {
			return match
		}
		switch t := v.(type) {
		case string:
			return t
		case bool:
			if t {
				return "true"
			}
			return "false"
		default:
			if f, ok := numberValue(v); ok && math.Trunc(f) == f {
				return fmt.Sprintf("%.0f", f)
			}
			return describeValue(v)
		}
	})
}

func expandSpec(spec Spec) Spec {
	out := spec
	if len(spec.Config) == 0 {
		return out
	}
	out.Command = expandPlaceholders(spec.Command, spec.Config)
	out.URL = expandPlaceholders(spec.URL, spec.Config)
	if len(spec.Args) > 0 {
		out.Args = make([]string, len(spec.Args))
		for i, a := range spec.Args {
			out.Args[i] = expandPlaceholders(a, spec.Config)
		}
	}
	if len(spec.Env) > 0 {
		out.Env = make(map[string]string, len(spec.Env))
		for k, v := range spec.Env {
			out.Env[k] = expandPlaceholders(v, spec.Config)
		}
	}
	return out
}

func copyStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func copyAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func copySpec(in Spec) Spec {
	out := in
	out.Args = append([]string(nil), in.Args...)
	out.Env = copyStringMap(in.Env)
	out.Config = copyAnyMap(in.Config)
	if in.ConfigSchema != nil {
		out.ConfigSchema = append(json.RawMessage(nil), in.ConfigSchema...)
	}
	if in.ToolConfig != nil {
		out.ToolConfig = make(map[string]ToolOverride, len(in.ToolConfig))
		for k, v := range in.ToolConfig {
			v.Scopes = append([]string(nil), v.Scopes...)
			out.ToolConfig[k] = v
		}
	}
	return out
}

func sortToolInfos(in []ToolInfo) {
	sort.Slice(in, func(i, j int) bool { return in[i].Name < in[j].Name })
}
