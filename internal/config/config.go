package config

import (
	"strings"
	"time"
)

type Config struct {
	Server   ServerConfig            `yaml:"server"`
	Log      LogConfig               `yaml:"log"`
	LLM      LLMConfig               `yaml:"llm"`
	Agent    AgentConfig             `yaml:"agent"`
	Channels []ChannelConfig         `yaml:"channels"`
	Rules    RulesConfig             `yaml:"rules"`
	Persona  PersonaConfig           `yaml:"persona"`
	Memory   MemoryConfig            `yaml:"memory"`
	KB       KBConfig                `yaml:"kb"`
	Media    MediaConfig             `yaml:"media"`
	TTS      TTSConfig               `yaml:"tts"`
	Stickers StickersConfig          `yaml:"stickers"`
	Tools    ToolsConfig             `yaml:"tools"`
	Schedule ScheduleConfig          `yaml:"schedule"`
	Presets  map[string]PresetConfig `yaml:"presets"`
}

type ServerConfig struct {
	Listen     string `yaml:"listen"`
	AdminToken string `yaml:"admin_token"`
}

type LogConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

type LLMConfig struct {
	DefaultProvider string                    `yaml:"default_provider"`
	DefaultModel    string                    `yaml:"default_model"`
	Providers       map[string]ProviderConfig `yaml:"providers"`
}

// Supported LLM provider types. Each type selects a Provider implementation
// through the agent provider factory.
const (
	ProviderOpenAICompatible    = "openai-compatible"
	ProviderAnthropicCompatible = "anthropic-compatible"
)

func SupportedProviderTypes() []string {
	return []string{
		ProviderOpenAICompatible,
		ProviderAnthropicCompatible,
	}
}

type ProviderConfig struct {
	Type    string   `yaml:"type"`
	BaseURL string   `yaml:"base_url"`
	APIKey  string   `yaml:"api_key"`
	Models  []string `yaml:"models"`
}

// EffectiveBaseURL returns the configured endpoint with surrounding spaces
// removed.
func (p ProviderConfig) EffectiveBaseURL() string {
	return strings.TrimSpace(p.BaseURL)
}

func (p ProviderConfig) UsesAnthropic() bool {
	return p.Type == ProviderAnthropicCompatible
}

type AgentConfig struct {
	MaxToolIterations int           `yaml:"max_tool_iterations"`
	ProcessingTimeout Duration      `yaml:"processing_timeout"`
	MaxQueue          int           `yaml:"max_queue"`
	HistoryLimit      int           `yaml:"history_limit"`
	StreamThrottleMS  int           `yaml:"stream_throttle_ms"`
	ShowReasoning     bool          `yaml:"show_reasoning"`
	Context           ContextConfig `yaml:"context"`
}

type ContextConfig struct {
	CompressAtRatio float64 `yaml:"compress_at_ratio"`
	KeepRecent      int     `yaml:"keep_recent"`
	WindowTokens    int     `yaml:"window_tokens"`
}

type ChannelConfig struct {
	ID             string       `yaml:"id"`
	Kind           string       `yaml:"kind"`
	Enabled        bool         `yaml:"enabled"`
	AppID          string       `yaml:"app_id"`
	AppSecret      string       `yaml:"app_secret"`
	Streaming      bool         `yaml:"streaming"`
	TextChunkLimit int          `yaml:"text_chunk_limit"`
	Access         AccessConfig `yaml:"access"`
	Owners         []string     `yaml:"owners"`
	// KBID binds this bot to a specific knowledge base (empty => "default").
	KBID string `yaml:"kb_id,omitempty"`
	// Rules overrides the global rules.* for this bot. Nil means inherit the
	// global defaults; individual zero-valued fields also fall back globally.
	Rules *RulesConfig `yaml:"rules,omitempty"`
}

type AccessConfig struct {
	C2CMode    string   `yaml:"c2c_mode"`
	C2CAllow   []string `yaml:"c2c_allow"`
	C2CDeny    []string `yaml:"c2c_deny"`
	GroupMode  string   `yaml:"group_mode"`
	GroupAllow []string `yaml:"group_allow"`
	GroupDeny  []string `yaml:"group_deny"`
}

type RulesConfig struct {
	Wake         WakeConfig        `yaml:"wake"`
	QuietWindow  QuietWindowConfig `yaml:"quiet_window"`
	StickerLevel string            `yaml:"sticker_level"`
}

type WakeConfig struct {
	Enabled  bool     `yaml:"enabled"`
	Strong   []string `yaml:"strong"`
	Weak     []string `yaml:"weak"`
	Excludes []string `yaml:"excludes"`
}

type QuietWindowConfig struct {
	IdleMS       int `yaml:"idle_ms"`
	EmptyShellMS int `yaml:"empty_shell_ms"`
	MaxWaitMS    int `yaml:"max_wait_ms"`
	MaxFragments int `yaml:"max_fragments"`
}

type PersonaConfig struct {
	Enabled           bool   `yaml:"enabled"`
	DirectFile        string `yaml:"direct_file"`
	GroupFile         string `yaml:"group_file"`
	LessonsDir        string `yaml:"lessons_dir"`
	WorldbookDir      string `yaml:"worldbook_dir"`
	StickerLevelsFile string `yaml:"sticker_levels_file"`
}

type MemoryConfig struct {
	Enabled     bool                    `yaml:"enabled"`
	Embedder    EmbedderConfig          `yaml:"embedder"`
	Retrieval   RetrievalConfig         `yaml:"retrieval"`
	Consolidate MemoryConsolidateConfig `yaml:"consolidate"`
}

type EmbedderConfig struct {
	Type    string `yaml:"type"`
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"`
	Model   string `yaml:"model"`
	Dims    int    `yaml:"dims"`
}

type RetrievalConfig struct {
	TopK int `yaml:"top_k"`
	RRFK int `yaml:"rrf_k"`
}

type MemoryConsolidateConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Schedule string `yaml:"schedule"`
}

type KBConfig struct {
	Enabled      bool           `yaml:"enabled"`
	Embedder     EmbedderConfig `yaml:"embedder"`
	Reranker     RerankerConfig `yaml:"reranker"`
	ChunkSize    int            `yaml:"chunk_size"`
	ChunkOverlap int            `yaml:"chunk_overlap"`
	BatchSize    int            `yaml:"batch_size"`
}

type RerankerConfig struct {
	Type    string `yaml:"type"` // none | siliconflow
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"`
	Model   string `yaml:"model"`
	TopN    int    `yaml:"top_n"`
}

type MediaConfig struct {
	Enabled    bool         `yaml:"enabled"`
	MaxMB      int          `yaml:"max_mb"`
	TTLHours   int          `yaml:"ttl_hours"`
	DailyLimit int          `yaml:"daily_limit"`
	Vision     VisionConfig `yaml:"vision"`
}

type VisionConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
}

type TTSConfig struct {
	Enabled  bool    `yaml:"enabled"`
	Provider string  `yaml:"provider"`
	Model    string  `yaml:"model"`
	Voice    string  `yaml:"voice"`
	Format   string  `yaml:"format"`
	Speed    float64 `yaml:"speed"`
	MaxChars int     `yaml:"max_chars"`
}

type StickersConfig struct {
	Dir string `yaml:"dir"`
}

type ToolsConfig struct {
	QQSend      QQSendConfig      `yaml:"qq_send"`
	SendFile    SendFileConfig    `yaml:"send_file"`
	AskQuestion AskQuestionConfig `yaml:"ask_question"`
	Approval    ApprovalConfig    `yaml:"approval"`
}

// QQSendConfig controls how the model speaks in normal turns: "auto" sends
// the final plain-text reply automatically (qq_send stays available for
// quotes/cards/splits); "tool" requires qq_send and drops plain-text replies.
type QQSendConfig struct {
	Mode string `yaml:"mode"`
}

type SendFileConfig struct {
	RestrictPaths bool     `yaml:"restrict_paths"`
	ExtraRoots    []string `yaml:"extra_roots"`
	MaxFiles      int      `yaml:"max_files"`
}

type AskQuestionConfig struct {
	Timeout Duration `yaml:"timeout"`
}

type ApprovalConfig struct {
	TTL Duration `yaml:"ttl"`
}

type ScheduleConfig struct {
	Enabled          bool `yaml:"enabled"`
	Threshold        int  `yaml:"threshold"`
	CooldownMinutes  int  `yaml:"cooldown_minutes"`
	HourlyCap        int  `yaml:"hourly_cap"`
	QuietStart       int  `yaml:"quiet_start"`
	QuietEnd         int  `yaml:"quiet_end"`
	GoodnightMinutes int  `yaml:"goodnight_minutes"`
}

type PresetConfig struct {
	Description string   `yaml:"description"`
	Prompt      string   `yaml:"prompt"`
	Tools       []string `yaml:"tools"`
}

// Defaults returns the built-in default configuration. Slices/maps are non-nil
// so that merging YAML maps over defaults never has to special-case nulls.
func Defaults() Config {
	return Config{
		Server: ServerConfig{Listen: "127.0.0.1:8787"},
		Log:    LogConfig{Level: "info", Format: "text"},
		LLM: LLMConfig{
			Providers: map[string]ProviderConfig{},
		},
		Agent: AgentConfig{
			MaxToolIterations: 8,
			ProcessingTimeout: Duration(30 * time.Minute),
			MaxQueue:          20,
			HistoryLimit:      10,
			StreamThrottleMS:  1500,
			Context:           ContextConfig{CompressAtRatio: 0.75, KeepRecent: 20, WindowTokens: 64000},
		},
		Channels: []ChannelConfig{},
		Rules: RulesConfig{
			Wake:         WakeConfig{Enabled: true, Strong: []string{}, Weak: []string{}, Excludes: []string{}},
			QuietWindow:  QuietWindowConfig{IdleMS: 8000, EmptyShellMS: 20000, MaxWaitMS: 30000, MaxFragments: 4},
			StickerLevel: "normal",
		},
		Persona: PersonaConfig{
			Enabled:           true,
			DirectFile:        "persona/direct.md",
			GroupFile:         "persona/group.md",
			LessonsDir:        "persona/lessons",
			WorldbookDir:      "persona/worldbook",
			StickerLevelsFile: "persona/sticker-levels.md",
		},
		Memory: MemoryConfig{
			Enabled:     true,
			Embedder:    EmbedderConfig{Type: "none", Dims: 1024},
			Retrieval:   RetrievalConfig{TopK: 6, RRFK: 60},
			Consolidate: MemoryConsolidateConfig{Enabled: true, Schedule: "0 4 * * *"},
		},
		KB: KBConfig{
			Enabled: false,
			Reranker: RerankerConfig{
				Type:  "none",
				Model: "BAAI/bge-reranker-v2-m3",
				TopN:  20,
			},
			ChunkSize:    500,
			ChunkOverlap: 100,
			BatchSize:    16,
		},
		Media:    MediaConfig{Enabled: true, MaxMB: 200, TTLHours: 24, DailyLimit: 200, Vision: VisionConfig{Enabled: false}},
		TTS:      TTSConfig{Enabled: false, Provider: "", Model: "tts-1", Voice: "alloy", Format: "mp3", Speed: 1.0, MaxChars: 500},
		Stickers: StickersConfig{Dir: "data/stickers"},
		Tools: ToolsConfig{
			QQSend:      QQSendConfig{Mode: "auto"},
			SendFile:    SendFileConfig{RestrictPaths: true, ExtraRoots: []string{}, MaxFiles: 4},
			AskQuestion: AskQuestionConfig{Timeout: Duration(5 * time.Minute)},
			Approval:    ApprovalConfig{TTL: Duration(5 * time.Minute)},
		},
		Schedule: ScheduleConfig{
			Enabled:          false,
			Threshold:        60,
			CooldownMinutes:  180,
			HourlyCap:        1,
			QuietStart:       1,
			QuietEnd:         8,
			GoodnightMinutes: 90,
		},
		Presets: map[string]PresetConfig{},
	}
}
