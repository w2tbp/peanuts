// Package app wires every subsystem together: config, storage, channels,
// pipeline, session manager, agent runtime, commands and the admin server.
// It is the only package allowed to know all concrete implementations.
package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"peanuts/internal/agent"
	"peanuts/internal/auth"
	"peanuts/internal/backup"
	"peanuts/internal/channel"
	"peanuts/internal/channel/qqofficial"
	"peanuts/internal/command"
	"peanuts/internal/config"
	"peanuts/internal/extension"
	"peanuts/internal/interaction"
	"peanuts/internal/kb"
	"peanuts/internal/kernel"
	"peanuts/internal/media"
	"peanuts/internal/memory"
	"peanuts/internal/persona"
	"peanuts/internal/pipeline"
	"peanuts/internal/schedule"
	"peanuts/internal/server"
	"peanuts/internal/session"
	"peanuts/internal/sticker"
	"peanuts/internal/storage"
	"peanuts/internal/tool"
	"peanuts/internal/tts"
	"peanuts/web"
)

type Options struct {
	ConfigPath string // explicit config file; empty => <data>/config.yaml if present
	DataDir    string // default "data"
	Version    string
	// AdapterFactory overrides channel adapter construction (used by tests).
	AdapterFactory func(cfg config.ChannelConfig, log *slog.Logger) (channel.Adapter, error)
	// QRConnect overrides the QQ QR binding client (used by tests).
	QRConnect *qqofficial.QRConnect
	// MediaFetcher overrides the inbound attachment downloader (used by tests).
	MediaFetcher media.Fetcher
}

// sharedMiddlewares are channel-independent pipeline stages built once.
type sharedMiddlewares struct {
	dedup         pipeline.Middleware
	history       *pipeline.History
	command       pipeline.Middleware
	wake          pipeline.Middleware
	attachment    pipeline.Middleware
	quiet         *pipeline.QuietWindow
	fragmentMerge pipeline.Middleware
	trigger       pipeline.Middleware
}

type App struct {
	opts           Options
	log            *slog.Logger
	ring           *kernel.LogRing
	bus            *kernel.MemoryBus
	db             *storage.DB
	cfgMgr         *config.Manager
	providerMgr    *agent.Manager
	mediaMgr       *media.Manager
	ttsSvc         *tts.Service
	backupMgr      *backup.Manager
	memoryMgr      *memory.Service
	kbMgr          *kb.Service
	prompts        *interaction.Manager
	tools          *tool.MemoryRegistry
	extMgr         *extension.Manager
	extToolsMu     sync.Mutex
	extToolNames   map[string]bool
	stickers       *sticker.Library
	persona        *persona.FileLoader
	personaRouter  *botPersonaRouter
	streamSeq      atomic.Uint64
	personaFiles   personaPaths
	interceptDedup *pipeline.Dedup
	sessions       *session.Manager
	runtime        *agent.Runtime
	commands       *command.Router
	scheduler      *schedule.Scheduler
	proactive      *schedule.Proactive
	server         *server.Server
	mw             sharedMiddlewares
	missingWarn    string
	startedAt      time.Time

	// chMu guards channels and runCtx; runCtx is non-nil while Run is active.
	chMu     sync.RWMutex
	channels []*channelRuntime
	runCtx   context.Context

	// bindMu guards bindSess (one QR task per channel ID) and the bind worker
	// lifecycle; bindOp serializes credential persistence against unbind.
	bindMu     sync.Mutex
	bindOp     sync.Mutex
	bindClient *qqofficial.QRConnect
	bindSess   map[string]*bindSession

	baseCtx    context.Context
	baseCancel context.CancelFunc
	wg         sync.WaitGroup
	fatalOnce  sync.Once
	fatalMu    sync.Mutex
	fatalErr   error

	closeOnce sync.Once
	closeErr  error
}

var (
	_ agent.Deliverer      = (*App)(nil)
	_ server.DebugChatter  = (*App)(nil)
	_ server.Binder        = (*App)(nil)
	_ pipeline.HistorySink = (*App)(nil)
	_ interaction.Sender   = (*App)(nil)
	_ schedule.Speaker     = (*App)(nil)
	_ command.GroupState   = (*App)(nil)
)

func New(ctx context.Context, opts Options) (*App, error) {
	if strings.TrimSpace(opts.DataDir) == "" {
		opts.DataDir = "data"
	}
	if err := ensureDataDirs(opts.DataDir); err != nil {
		return nil, err
	}
	fileBytes, missingWarn, err := readConfigFile(opts.DataDir, opts.ConfigPath)
	if err != nil {
		return nil, err
	}

	db, err := storage.Open(filepath.Join(opts.DataDir, "peanuts.db"))
	if err != nil {
		return nil, fmt.Errorf("app: open storage: %w", err)
	}
	success := false
	var created *App
	defer func() {
		if !success {
			if created != nil && created.sessions != nil {
				created.sessions.Close()
			}
			if created != nil && created.bus != nil {
				created.bus.Close()
			}
			_ = db.Close()
		}
	}()

	settings, err := db.LoadSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("app: load settings: %w", err)
	}
	if updates, unsets := config.MigrateLegacyChannelKeys(fileBytes, settings); len(updates) > 0 || len(unsets) > 0 {
		if err := db.UpdateSettings(ctx, updates, unsets); err != nil {
			return nil, fmt.Errorf("app: migrate channel settings: %w", err)
		}
		for k, v := range updates {
			settings[k] = v
		}
		for _, k := range unsets {
			delete(settings, k)
		}
	}
	cfgMgr, err := config.Load(fileBytes, config.Options{DB: settings})
	if err != nil {
		return nil, fmt.Errorf("app: load config: %w", err)
	}
	cfg := cfgMgr.Current().Config()

	ring := kernel.NewLogRing(1000)
	log, err := newLogger(cfg.Log, ring)
	if err != nil {
		return nil, err
	}
	log = log.With("component", "peanuts")

	token := strings.TrimSpace(cfg.Server.AdminToken)
	if token == "" {
		token, err = ensureAdminToken(opts.DataDir, log)
		if err != nil {
			return nil, err
		}
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	bindClient := opts.QRConnect
	if bindClient == nil {
		bindClient = &qqofficial.QRConnect{}
	}
	a := &App{
		opts:           opts,
		log:            log,
		ring:           ring,
		bus:            kernel.NewBus(),
		db:             db,
		cfgMgr:         cfgMgr,
		missingWarn:    missingWarn,
		startedAt:      time.Now(),
		bindClient:     bindClient,
		baseCtx:        baseCtx,
		baseCancel:     baseCancel,
		interceptDedup: pipeline.NewDedup(10*time.Minute, 0),
	}
	created = a
	a.mediaMgr = media.New(media.Options{
		Root:       filepath.Join(opts.DataDir, "media"),
		MaxMB:      cfg.Media.MaxMB,
		TTLHours:   cfg.Media.TTLHours,
		DailyLimit: cfg.Media.DailyLimit,
		Store:      db,
		Fetcher:    opts.MediaFetcher,
		Logger:     log,
	})
	for _, w := range a.Warnings() {
		log.Warn("config warning", "warning", w)
	}

	// LLM providers are built from live configuration so provider additions,
	// credential edits and default switches take effect without a restart.
	a.providerMgr = agent.NewManager(func() *config.Config {
		return a.cfgMgr.Current().Config()
	}, agent.FactoryOptions{Logger: log})
	if _, err := a.providerMgr.Named(cfg.LLM.DefaultProvider); err != nil {
		log.Warn("llm default provider not usable; agent runs will report not configured", "err", err)
	}
	var visionDescriber tool.ImageDescriber
	if vc := cfg.Media.Vision; vc.Enabled {
		model := strings.TrimSpace(vc.Model)
		vpc, ok := cfg.LLM.Providers[vc.Provider]
		if !ok || vpc.EffectiveBaseURL() == "" || model == "" {
			log.Warn("vision provider not usable; describe_image tool disabled", "provider", vc.Provider)
		} else {
			visionDescriber = media.NewVision(media.VisionOptions{
				Caller: &dynamicVisionCaller{mgr: a.providerMgr, name: vc.Provider},
				Model:  model,
				Logger: log,
			})
		}
	}

	// TTS providers are built from current provider config on demand so voice
	// synthesis can be enabled from the admin console without a restart.
	a.ttsSvc = tts.NewService(tts.ServiceOptions{
		Root: filepath.Join(opts.DataDir, "media", "tts"),
		ProvidersFn: func() map[string]tts.Provider {
			cur := a.cfgMgr.Current().Config().LLM.Providers
			out := make(map[string]tts.Provider, len(cur))
			for name, pc := range cur {
				base := pc.EffectiveBaseURL()
				if base == "" || pc.UsesAnthropic() {
					continue
				}
				out[name] = tts.NewOpenAI(tts.OpenAIOptions{
					Name:    name,
					BaseURL: base,
					APIKey:  pc.APIKey,
					Logger:  log,
				})
			}
			return out
		},
		Settings: func() tts.Settings {
			tc := a.cfgMgr.Current().Config().TTS
			return tts.Settings{
				Enabled:  tc.Enabled,
				Provider: tc.Provider,
				Model:    tc.Model,
				Voice:    tc.Voice,
				Format:   tc.Format,
				Speed:    tc.Speed,
				MaxChars: tc.MaxChars,
			}
		},
		Logger: log,
	})

	pc := cfg.Persona
	a.personaFiles = personaPaths{
		direct:        resolveDataPath(opts.DataDir, pc.DirectFile),
		group:         resolveDataPath(opts.DataDir, pc.GroupFile),
		lessons:       resolveDataPath(opts.DataDir, pc.LessonsDir),
		worldbook:     resolveDataPath(opts.DataDir, pc.WorldbookDir),
		stickerLevels: resolveDataPath(opts.DataDir, pc.StickerLevelsFile),
	}
	personaLoader := persona.NewFileLoaderOptions(persona.FileLoaderOptions{
		DirectFile:        a.personaFiles.direct,
		GroupFile:         a.personaFiles.group,
		LessonsDir:        a.personaFiles.lessons,
		WorldbookDir:      a.personaFiles.worldbook,
		StickerLevelsFile: a.personaFiles.stickerLevels,
		Enabled:           pc.Enabled,
		Log:               log,
	})
	a.persona = personaLoader
	a.personaRouter = newBotPersonaRouter(a, pc.Enabled)
	stickersDir := resolveStickerDir(opts.DataDir, cfg.Stickers.Dir)
	a.stickers = sticker.New(stickersDir)
	backupConfigPath := filepath.Join(opts.DataDir, "config.yaml")
	if strings.TrimSpace(opts.ConfigPath) != "" {
		backupConfigPath = opts.ConfigPath
	}
	backupMgr, err := backup.New(backup.Options{
		DataDir:     opts.DataDir,
		ConfigPath:  backupConfigPath,
		PersonaDir:  filepath.Join(opts.DataDir, "persona"),
		StickersDir: stickersDir,
		Store:       db,
		ValidateDB:  storage.ValidateDatabase,
		Version:     opts.Version,
		Logger:      log,
	})
	if err != nil {
		baseCancel()
		return nil, fmt.Errorf("app: init backup manager: %w", err)
	}
	a.backupMgr = backupMgr
	// The memory service is always built so memory.enabled can be toggled from
	// the admin console without a restart; disabled turns are no-ops.
	var embedder memory.Embedder
	if ec := cfg.Memory.Embedder; ec.Type == "openai-compatible" {
		embedder = memory.NewOpenAIEmbedder(memory.EmbedderOptions{
			BaseURL: ec.BaseURL,
			APIKey:  ec.APIKey,
			Model:   ec.Model,
			Dims:    ec.Dims,
			Logger:  log,
		})
	}
	a.memoryMgr = memory.NewService(memory.Options{
		Store:    db,
		Sessions: db,
		Facts:    db,
		Forget:   db,
		Layers:   db,
		Embedder: embedder,
		TopK:     cfg.Memory.Retrieval.TopK,
		RRFK:     cfg.Memory.Retrieval.RRFK,
		Enabled: func() bool {
			return a.cfgMgr.Current().Config().Memory.Enabled
		},
		Logger: log,
	})
	var kbEmbedder memory.Embedder
	if kec := effectiveKBEmbedderConfig(cfg); kec.Type == "openai-compatible" {
		kbEmbedder = memory.NewOpenAIEmbedder(memory.EmbedderOptions{
			BaseURL: kec.BaseURL,
			APIKey:  kec.APIKey,
			Model:   kec.Model,
			Dims:    kec.Dims,
			Logger:  log,
		})
	}
	var kbReranker kb.Reranker
	if rc := cfg.KB.Reranker; rc.Type == "siliconflow" {
		kec := effectiveKBEmbedderConfig(cfg)
		baseURL := strings.TrimSpace(rc.BaseURL)
		if baseURL == "" {
			baseURL = kec.BaseURL
		}
		apiKey := strings.TrimSpace(rc.APIKey)
		if apiKey == "" {
			apiKey = kec.APIKey
		}
		kbReranker = kb.NewSiliconFlowReranker(kb.SiliconFlowRerankerOptions{
			BaseURL: baseURL,
			APIKey:  apiKey,
			Model:   rc.Model,
		})
	}
	a.kbMgr = kb.NewService(kb.Options{
		Store:        db,
		Embedder:     kbEmbedder,
		Reranker:     kbReranker,
		DataDir:      filepath.Join(opts.DataDir, "kb"),
		ChunkSize:    cfg.KB.ChunkSize,
		ChunkOverlap: cfg.KB.ChunkOverlap,
		BatchSize:    cfg.KB.BatchSize,
		RerankTopN:   cfg.KB.Reranker.TopN,
		Enabled: func() bool {
			return a.cfgMgr.Current().Config().KB.Enabled
		},
		Logger: log.With("component", "kb"),
	})
	a.prompts = interaction.NewManager(interaction.Options{
		Sender:          a,
		QuestionTimeout: cfg.Tools.AskQuestion.Timeout.D(),
		ApprovalTTL:     cfg.Tools.Approval.TTL.D(),
		Logger:          log,
	})
	tools := tool.NewRegistry()
	a.tools = tools
	mediaRoot := filepath.Join(opts.DataDir, "media")
	extraRoots := resolveDataPaths(opts.DataDir, cfg.Tools.SendFile.ExtraRoots)
	allowAnyPath := !cfg.Tools.SendFile.RestrictPaths
	tools.Register(tool.QQSend{MediaRoot: mediaRoot, ExtraRoots: extraRoots, AllowAnyPath: allowAnyPath})
	tools.Register(tool.SendFile{MediaRoot: mediaRoot, ExtraRoots: extraRoots, AllowAnyPath: allowAnyPath})
	tools.Register(tool.AskQuestion{Asker: a.prompts})
	tools.Register(tool.Approval{Approver: a.prompts})
	groupSvc := groupService{a: a}
	tools.Register(tool.GroupInfo{Service: groupSvc})
	tools.Register(tool.GroupMember{Service: groupSvc})
	tools.Register(tool.GroupAdmin{Service: groupSvc, Approver: a.prompts})
	tools.Register(tool.StickerSend{Catalog: a.stickers})
	tools.Register(tool.Recall{Recaller: a.memoryMgr})
	tools.Register(tool.MemoryNote{Noter: a.memoryMgr})
	tools.Register(tool.MemorySearch{Searcher: a.memoryMgr})
	tools.Register(tool.KBSearch{Searcher: a.kbMgr, DefaultKBFor: a.defaultKBForChannel})
	if visionDescriber != nil {
		tools.Register(tool.DescribeImage{
			MediaRoot: filepath.Join(opts.DataDir, "media"),
			Describer: visionDescriber,
		})
	}
	a.syncTTSTool()
	extMgr, err := extension.NewManager(baseCtx, extension.Options{
		Store:    db,
		Logger:   log.With("component", "extension"),
		Version:  opts.Version,
		OnChange: a.onExtensionsChanged,
	})
	if err != nil {
		baseCancel()
		return nil, fmt.Errorf("app: init extensions: %w", err)
	}
	a.extMgr = extMgr

	// Sessions are decoupled from baseCtx so graceful shutdown can stop
	// channels first and drain accepted turns before cancelling them.
	a.sessions = session.NewManager(context.Background(), db, session.Options{
		MaxQueue: cfg.Agent.MaxQueue,
		MaxQueueFn: func() int {
			return a.cfgMgr.Current().Config().Agent.MaxQueue
		},
		Logger: log,
	})
	rtOpts := agent.RuntimeOptions{
		ProviderFn:   a.providerMgr.Current,
		DefaultModel: cfg.LLM.DefaultModel,
		Models:       providerModels(cfg),
		Sessions:     db,
		Tools:        tools,
		Persona:      personaLoader,
		PersonaFor:   a.personaRouter.For,
		Stickers:     a.stickers,
		StickerLevel: func() string {
			return a.cfgMgr.Current().Config().Rules.StickerLevel
		},
		StickerLevelFor: func(channelID string) string {
			return a.channelRules(channelID).StickerLevel
		},
		Presets:       agentPresets(cfg),
		DefaultPreset: defaultPresetName(cfg),
		Context: agent.ContextOptions{
			WindowTokens:    cfg.Agent.Context.WindowTokens,
			CompressAtRatio: cfg.Agent.Context.CompressAtRatio,
			KeepRecent:      cfg.Agent.Context.KeepRecent,
		},
		Deliverer:         a,
		Usage:             &busUsageStore{inner: db, bus: a.bus, log: log},
		HistoryLimit:      cfg.Agent.HistoryLimit,
		MaxToolIterations: cfg.Agent.MaxToolIterations,
		MaxToolFiles:      cfg.Tools.SendFile.MaxFiles,
		ProcessingTimeout: cfg.Agent.ProcessingTimeout.D(),
		Tuning: func() agent.RuntimeTuning {
			c := a.cfgMgr.Current().Config()
			return agent.RuntimeTuning{
				DefaultModel:      c.LLM.DefaultModel,
				Models:            providerModels(c),
				HistoryLimit:      c.Agent.HistoryLimit,
				MaxToolIterations: c.Agent.MaxToolIterations,
				MaxToolFiles:      c.Tools.SendFile.MaxFiles,
				ProcessingTimeout: c.Agent.ProcessingTimeout.D(),
				Context: agent.ContextOptions{
					WindowTokens:    c.Agent.Context.WindowTokens,
					CompressAtRatio: c.Agent.Context.CompressAtRatio,
					KeepRecent:      c.Agent.Context.KeepRecent,
				},
			}
		},
		OnEpochChanged: func(sessionID string, epoch int) {
			a.sessions.SetEpoch(sessionID, epoch)
		},
		Logger: log,
	}
	rtOpts.Memory = a.memoryMgr
	a.runtime = agent.NewRuntime(rtOpts)

	a.commands = command.NewRouter(command.Options{
		Sessions: a.sessions,
		Runtime:  a.runtime,
		Models:   a.runtime,
		Presets:  presetCatalog{a: a},
		Usage:    a.db,
		Forget:   a,
		Groups:   a,
		Reply:    a.commandReply,
		Health:   a.health,
		OnNewSession: func(key session.Key) {
			if a.mw.history != nil {
				a.mw.history.Reset(key.String())
			}
		},
		Now:    time.Now,
		Logger: log,
	})
	command.RegisterBuiltins(a.commands)

	a.proactive = schedule.NewProactive(schedule.ProactiveOptions{
		Store:    a.db,
		Speaker:  a,
		Settings: a.proactiveSettings,
		Logger:   log,
	})
	a.scheduler = schedule.NewScheduler(schedule.SchedulerOptions{
		Store: a.db,
		Runners: map[string]schedule.Runner{
			schedule.KindProactive:   a.proactive.Run,
			schedule.KindConsolidate: a.runConsolidateJob,
			schedule.KindCleanup:     a.runCleanupJob,
			schedule.KindDigest:      a.runDigestJob,
		},
		Logger: log,
	})

	if err := a.setupChannels(cfg); err != nil {
		baseCancel()
		return nil, err
	}

	a.server = server.New(server.Options{
		Addr:           cfg.Server.Listen,
		Token:          token,
		Version:        opts.Version,
		Ring:           ring,
		Bus:            a.bus,
		Channels:       a.channelStatuses,
		WarningsFn:     a.currentWarnings,
		Binder:         a,
		Debug:          a,
		ConfigAdmin:    a,
		ProviderAdmin:  a,
		ChannelAdmin:   a,
		SessionAdmin:   a,
		PersonaAdmin:   a,
		MemoryAdmin:    a,
		ToolAdmin:      a,
		StickerAdmin:   a,
		MediaAdmin:     a,
		UsageAdmin:     a,
		JobAdmin:       a,
		ExtensionAdmin: a,
		BackupAdmin:    a,
		KBAdmin:        a,
		Static:         web.Dist(),
		Logger:         log,
		StartedAt:      a.startedAt,
	})

	success = true
	return a, nil
}

func providerModels(cfg *config.Config) []string {
	if pc, ok := cfg.LLM.Providers[cfg.LLM.DefaultProvider]; ok {
		return pc.Models
	}
	return nil
}

func agentPresets(cfg *config.Config) map[string]agent.Preset {
	out := make(map[string]agent.Preset, len(cfg.Presets))
	for name, p := range cfg.Presets {
		out[name] = agent.Preset{Prompt: p.Prompt, Tools: append([]string(nil), p.Tools...)}
	}
	return out
}

func defaultPresetName(cfg *config.Config) string {
	if _, ok := cfg.Presets["default"]; ok {
		return "default"
	}
	return ""
}

type presetCatalog struct{ a *App }

func (p presetCatalog) DefaultPreset() string {
	return defaultPresetName(p.a.cfgMgr.Current().Config())
}

func (p presetCatalog) Presets() []command.PresetInfo {
	cfg := p.a.cfgMgr.Current().Config()
	names := make([]string, 0, len(cfg.Presets))
	for name := range cfg.Presets {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]command.PresetInfo, 0, len(names))
	for _, name := range names {
		out = append(out, command.PresetInfo{Name: name, Description: cfg.Presets[name].Description})
	}
	return out
}

// setupChannels builds shared pipeline middlewares and a runtime for every
// enabled qqofficial channel that already has bot credentials. Channels
// without credentials stay unbound until bound via QR in the admin console.
func (a *App) setupChannels(cfg *config.Config) error {
	trigger := pipeline.NewTrigger()
	fragmentMerge := pipeline.NewFragmentMerge()
	quiet := pipeline.NewQuietWindow(pipeline.QuietWindowOptions{
		ConfigForKey: a.quietConfigFor,
		Tail:         pipeline.NewChain(fragmentMerge, trigger),
		Release:      a.releaseTrigger,
		Logger:       a.log,
	})
	history := pipeline.NewHistory(pipeline.HistoryOptions{
		Limit: cfg.Agent.HistoryLimit,
		LimitFn: func() int {
			return a.cfgMgr.Current().Config().Agent.HistoryLimit
		},
		Sink: a,
		Log:  a.log,
	})
	attachment := pipeline.NewAttachment(pipeline.AttachmentOptions{
		Fetcher: a.mediaMgr,
		Enabled: func() bool { return a.cfgMgr.Current().Config().Media.Enabled },
		Log:     a.log,
	})
	a.mw = sharedMiddlewares{
		dedup:   pipeline.NewDedup(10*time.Minute, 0),
		history: history,
		command: pipeline.NewCommand(a.commands),
		wake: pipeline.NewWake(pipeline.WakeOptions{
			Active:      quiet.Active,
			Silent:      a.groupSilent,
			Untriggered: history.RecordUntriggered,
			WordsFor:    a.wakeWordsFor,
			AppID: func(channelID string) string {
				for _, cc := range a.cfgMgr.Current().Config().Channels {
					if cc.ID == channelID {
						return cc.AppID
					}
				}
				return ""
			},
			OnHit: func(channelID string, hit pipeline.WakeHit, ev channel.Event) {
				a.log.Debug("group wake word hit", "channel", channelID, "word", hit.Word, "tier", string(hit.Tier), "sender", ev.SenderID)
			},
		}),
		attachment:    attachment,
		quiet:         quiet,
		fragmentMerge: fragmentMerge,
		trigger:       trigger,
	}
	for _, cc := range cfg.Channels {
		if !cc.Enabled {
			a.log.Info("channel disabled, skipping", "channel", cc.ID)
			continue
		}
		if cc.Kind != "qqofficial" {
			a.log.Warn("unsupported channel kind, skipping", "channel", cc.ID, "kind", cc.Kind)
			continue
		}
		if cc.AppID == "" || cc.AppSecret == "" {
			a.log.Info("channel unbound; scan QR in admin console to bind", "channel", cc.ID)
			continue
		}
		cr, err := a.buildChannelRuntime(cc)
		if err != nil {
			return err
		}
		a.channels = append(a.channels, cr)
		a.log.Info("channel configured", "channel", cc.ID)
	}
	return nil
}

// buildChannelRuntime constructs the adapter, dispatcher and pipeline chain
// for one bound channel.
func (a *App) buildChannelRuntime(cc config.ChannelConfig) (*channelRuntime, error) {
	factory := a.opts.AdapterFactory
	if factory == nil {
		factory = defaultAdapter
	}
	access, err := pipeline.NewAccess(pipeline.AccessConfig{
		C2CMode:    cc.Access.C2CMode,
		C2CAllow:   cc.Access.C2CAllow,
		C2CDeny:    cc.Access.C2CDeny,
		GroupMode:  cc.Access.GroupMode,
		GroupAllow: cc.Access.GroupAllow,
		GroupDeny:  cc.Access.GroupDeny,
	})
	if err != nil {
		return nil, fmt.Errorf("app: channel %s: %w", cc.ID, err)
	}
	clog := a.log.With("channel", cc.ID)
	adapter, err := factory(cc, clog)
	if err != nil {
		return nil, fmt.Errorf("app: channel %s adapter: %w", cc.ID, err)
	}
	dispatcher := channel.NewDispatcher(adapter, channel.DispatcherOptions{
		ChunkLimit: cc.TextChunkLimit,
		Logger:     clog,
	})
	chain := pipeline.NewChain(
		a.mw.dedup,
		access,
		pipeline.NewTier(pipeline.TierOptions{Owners: cc.Owners}),
		a.mw.command,
		a.mw.history,
		a.mw.wake,
		a.mw.attachment,
		a.mw.quiet,
		a.mw.fragmentMerge,
		a.mw.trigger,
	)
	return &channelRuntime{
		id:         cc.ID,
		cfg:        cc,
		adapter:    adapter,
		dispatcher: dispatcher,
		access:     access,
		chain:      chain,
	}, nil
}

func defaultAdapter(cfg config.ChannelConfig, log *slog.Logger) (channel.Adapter, error) {
	return qqofficial.NewAdapter(qqofficial.Options{
		ChannelID: cfg.ID,
		AppID:     cfg.AppID,
		AppSecret: cfg.AppSecret,
		Logger:    log,
	}), nil
}

func ensureDataDirs(dataDir string) error {
	subs := []string{
		dataDir,
		filepath.Join(dataDir, "persona", "lessons"),
		filepath.Join(dataDir, "persona", "worldbook"),
		filepath.Join(dataDir, "media"),
		filepath.Join(dataDir, "stickers"),
		filepath.Join(dataDir, "logs"),
		filepath.Join(dataDir, "backups"),
	}
	for _, dir := range subs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("app: create data dir %s: %w", dir, err)
		}
	}
	levelsPath := filepath.Join(dataDir, "persona", "sticker-levels.md")
	if _, err := os.Stat(levelsPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(levelsPath, []byte(persona.DefaultStickerLevelsDoc), 0o644); err != nil {
			return fmt.Errorf("app: seed %s: %w", levelsPath, err)
		}
	}
	return nil
}

func readConfigFile(dataDir, configPath string) (file []byte, missingWarn string, err error) {
	if configPath != "" {
		data, rerr := os.ReadFile(configPath)
		if rerr != nil {
			return nil, "", fmt.Errorf("app: read config %s: %w", configPath, rerr)
		}
		return data, "", nil
	}
	path := filepath.Join(dataDir, "config.yaml")
	data, rerr := os.ReadFile(path)
	if rerr == nil {
		return data, "", nil
	}
	if errors.Is(rerr, os.ErrNotExist) {
		return nil, fmt.Sprintf("config file %s not found; using defaults and environment only", path), nil
	}
	return nil, "", fmt.Errorf("app: read config %s: %w", path, rerr)
}

func resolveDataPath(dataDir, p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dataDir, p)
}

// resolveStickerDir resolves stickers.dir relative to the data directory. The
// shipped default "data/stickers" spells out the default data dir prefix; that
// leading "data/" is treated as the data directory placeholder so a custom
// --data directory keeps its stickers inside it.
func resolveStickerDir(dataDir, dir string) string {
	p := strings.TrimSpace(dir)
	if p == "" {
		return filepath.Join(dataDir, "stickers")
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	clean := filepath.Clean(p)
	if clean == "data" {
		return dataDir
	}
	prefix := "data" + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		return filepath.Join(dataDir, strings.TrimPrefix(clean, prefix))
	}
	return filepath.Join(dataDir, clean)
}

func resolveDataPaths(dataDir string, paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, resolveDataPath(dataDir, p))
		}
	}
	return out
}

func newLogger(cfg config.LogConfig, ring *kernel.LogRing) (*slog.Logger, error) {
	var level slog.Level
	switch cfg.Level {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	var base slog.Handler
	switch cfg.Format {
	case "json":
		base = slog.NewJSONHandler(os.Stderr, opts)
	default:
		base = slog.NewTextHandler(os.Stderr, opts)
	}
	return slog.New(kernel.NewTee(base, kernel.NewRingHandler(ring, level))), nil
}

func ensureAdminToken(dataDir string, log *slog.Logger) (string, error) {
	path := filepath.Join(dataDir, "admin.token")
	data, err := os.ReadFile(path)
	if err == nil {
		if tok := strings.TrimSpace(string(data)); tok != "" {
			return tok, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("app: read admin token: %w", err)
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("app: generate admin token: %w", err)
	}
	tok := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("app: write admin token: %w", err)
	}
	log.Info("generated admin token", "path", path)
	return tok, nil
}

// Run starts all channels and the admin server and blocks until ctx is
// cancelled or a component fails fatally.
func (a *App) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(a.baseCtx)
	defer cancel()
	stopWatch := context.AfterFunc(ctx, cancel)
	defer stopWatch()

	a.chMu.Lock()
	a.runCtx = runCtx
	for _, cr := range a.channels {
		a.startChannelLocked(runCtx, cr)
	}
	a.chMu.Unlock()
	if a.extMgr != nil {
		a.extMgr.Start(runCtx)
	}

	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		if err := a.server.Run(runCtx); err != nil {
			a.fail(fmt.Errorf("admin server: %w", err))
		}
	}()
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		a.scheduler.Run(runCtx)
	}()
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		a.mediaMgr.CleanupLoop(runCtx, time.Hour)
	}()
	if a.memoryMgr != nil {
		a.wg.Add(2)
		go func() {
			defer a.wg.Done()
			a.memoryMgr.Run(runCtx, 10*time.Minute)
		}()
		go func() {
			defer a.wg.Done()
			a.memoryMgr.RunConsolidation(runCtx, time.Minute, func() (bool, string) {
				mc := a.cfgMgr.Current().Config().Memory.Consolidate
				return mc.Enabled, mc.Schedule
			})
		}()
	}

	<-runCtx.Done()
	a.chMu.Lock()
	a.runCtx = nil
	a.chMu.Unlock()
	a.wg.Wait()
	return a.Err()
}

const shutdownDrainTimeout = 15 * time.Second

// Close releases all resources. It stops channels first, waits up to 15s for
// accepted turns to finish, then cancels anything left and closes resources.
// It is idempotent and safe to call after Run returns.
func (a *App) Close() error {
	a.closeOnce.Do(func() {
		a.baseCancel()
		if a.mw.quiet != nil {
			a.mw.quiet.Close()
		}
		if a.sessions != nil {
			drainCtx, cancel := context.WithTimeout(context.Background(), shutdownDrainTimeout)
			if err := a.sessions.Shutdown(drainCtx); err != nil {
				a.log.Warn("session drain timed out, in-flight jobs cancelled", "err", err)
			}
			cancel()
		}
		a.wg.Wait()
		if a.bus != nil {
			a.bus.Close()
		}
		if a.extMgr != nil {
			_ = a.extMgr.Close()
		}
		if a.kbMgr != nil {
			a.kbMgr.Close()
		}
		if a.providerMgr != nil {
			a.providerMgr.Wait()
		}
		if a.db != nil {
			a.closeErr = a.db.Close()
		}
	})
	return a.closeErr
}

func (a *App) fail(err error) {
	a.fatalOnce.Do(func() {
		a.fatalMu.Lock()
		a.fatalErr = err
		a.fatalMu.Unlock()
		a.log.Error("fatal error, shutting down", "err", err)
		a.baseCancel()
	})
}

// Err returns the fatal error that stopped Run, if any.
func (a *App) Err() error {
	a.fatalMu.Lock()
	defer a.fatalMu.Unlock()
	return a.fatalErr
}

// Warnings returns the current configuration warnings, including dynamic
// snapshot validation warnings (e.g. an unbound channel).
func (a *App) Warnings() []string {
	return a.currentWarnings()
}

func (a *App) currentWarnings() []string {
	var out []string
	if a.missingWarn != "" {
		out = append(out, a.missingWarn)
	}
	if a.cfgMgr != nil {
		out = append(out, a.cfgMgr.RejectWarnings()...)
		out = append(out, a.cfgMgr.Current().Warnings()...)
	}
	return out
}

// ProbeLLM checks the default LLM provider is reachable and returns the
// number of models reported by GET /models.
func (a *App) ProbeLLM(ctx context.Context) (int, error) {
	p := a.providerMgr.Current()
	if p == nil {
		return 0, errors.New("llm provider is not configured")
	}
	if prober, ok := p.(agent.Prober); ok {
		return prober.Probe(ctx)
	}
	models, err := p.ListModels(ctx)
	if err != nil {
		return 0, err
	}
	return len(models), nil
}

// dynamicVisionCaller resolves the configured vision provider on every call.
type dynamicVisionCaller struct {
	mgr  *agent.Manager
	name string
}

func (c *dynamicVisionCaller) CompleteImage(ctx context.Context, model, prompt string, image []byte, mimeType string) (string, error) {
	p, err := c.mgr.Named(c.name)
	if err != nil {
		return "", err
	}
	caller, ok := p.(media.ImageCaller)
	if !ok {
		return "", fmt.Errorf("provider %q does not support image completion", c.name)
	}
	return caller.CompleteImage(ctx, model, prompt, image, mimeType)
}

// ChannelProbe is the outcome of probing one configured channel.
type ChannelProbe struct {
	ID      string
	Skipped bool
	Reason  string
	Err     error
}

// ProbeChannels checks connectivity for each enabled qqofficial channel whose
// adapter supports probing (Probe(context.Context) error). Unbound channels
// are reported as skipped with a hint.
func (a *App) ProbeChannels(ctx context.Context) []ChannelProbe {
	cfg := a.cfgMgr.Current().Config()
	out := make([]ChannelProbe, 0, len(cfg.Channels))
	for _, cc := range cfg.Channels {
		if !cc.Enabled || cc.Kind != "qqofficial" {
			continue
		}
		p := ChannelProbe{ID: cc.ID}
		if cc.AppID == "" || cc.AppSecret == "" {
			p.Skipped = true
			p.Reason = "尚未绑定机器人凭据（请在管理台扫码绑定）"
			out = append(out, p)
			continue
		}
		cr := a.channelByID(cc.ID)
		if cr == nil {
			p.Skipped = true
			p.Reason = "通道未启动"
			out = append(out, p)
			continue
		}
		prober, ok := cr.adapter.(interface{ Probe(context.Context) error })
		if !ok {
			p.Skipped = true
			p.Reason = "适配器不支持探测"
			out = append(out, p)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		p.Err = prober.Probe(cctx)
		cancel()
		out = append(out, p)
	}
	return out
}

// DebugChat runs one agent turn for the web console without touching QQ.
func (a *App) DebugChat(ctx context.Context, message string) (server.DebugResult, error) {
	key := session.Key{ChannelID: "debug", Scope: channel.ScopeC2C, PeerID: "admin"}
	sess, err := a.sessions.GetOrCreate(ctx, key)
	if err != nil {
		return server.DebugResult{}, errors.New(agent.FriendlyError(err))
	}
	var (
		res    agent.RunResult
		runErr error
	)
	submitErr := a.sessions.SubmitWait(ctx, sess.ID, func(jobCtx context.Context) error {
		cur, err := a.sessions.GetByID(jobCtx, sess.ID)
		if err != nil {
			runErr = err
			return nil
		}
		res, runErr = a.runtime.Run(jobCtx, agent.RunRequest{
			Session:    cur,
			SenderID:   "admin",
			SenderName: "管理员",
			Tier:       auth.TierOwner,
			Text:       message,
		}, nil)
		return nil
	})
	if submitErr != nil {
		return server.DebugResult{}, errors.New(agent.FriendlyError(submitErr))
	}
	if runErr != nil {
		return server.DebugResult{}, errors.New(agent.FriendlyError(runErr))
	}
	return server.DebugResult{
		Reply:    res.Text,
		Model:    res.Model,
		Provider: res.Provider,
		Usage: server.DebugUsage{
			InputTokens:  res.Usage.InputTokens,
			OutputTokens: res.Usage.OutputTokens,
			CachedTokens: res.Usage.CachedTokens,
		},
		Iterations: res.Iterations,
	}, nil
}
