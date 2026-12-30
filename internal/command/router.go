package command

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
	"peanuts/internal/session"
	"peanuts/internal/usage"
)

// Handler executes a matched command and returns reply text ("" = no reply).
type Handler func(ctx context.Context, req Request, args []string) (string, error)

// Spec describes a registered slash command.
type Spec struct {
	Name    string
	Aliases []string
	MinTier auth.Tier
	Usage   string
	Desc    string
	Run     Handler
}

// Sessions is the session capability required by the built-in commands.
type Sessions interface {
	GetOrCreate(ctx context.Context, key session.Key) (session.Session, error)
	ResetEpoch(ctx context.Context, key session.Key) (session.Session, error)
	SetModel(ctx context.Context, key session.Key, model string) (session.Session, error)
	SetPreset(ctx context.Context, key session.Key, preset string) (session.Session, error)
}

// Runtime is the agent runtime capability used by /stop, /status and /compact.
type Runtime interface {
	Stop(sessionID string) bool
	Busy(sessionID string) bool
	Compact(ctx context.Context, sess session.Session) (int, error)
	ContextUsage(ctx context.Context, sess session.Session) (int, int)
}

// ModelCatalog exposes configured model names.
type ModelCatalog interface {
	DefaultModel() string
	Models() []string
}

// PresetInfo describes one configured session preset.
type PresetInfo struct {
	Name        string
	Description string
}

// PresetCatalog exposes configured session presets.
type PresetCatalog interface {
	DefaultPreset() string
	Presets() []PresetInfo
}

// ForgetResult counts the memory records touched by /forget.
type ForgetResult struct {
	Chunks  int64
	Facts   int64
	Diaries int64
}

func (r ForgetResult) Total() int64 {
	return r.Chunks + r.Facts + r.Diaries
}

// Forgetter applies a forget mode (break/archive/delete) to one peer.
type Forgetter interface {
	ForgetPeer(ctx context.Context, channelID string, scope channel.Scope, peerID, mode string) (ForgetResult, error)
}

// GroupState controls per-group muting (/silent) and rhythm gear
// (/quiet /normal /chatty).
type GroupState interface {
	SetSilentUntil(ctx context.Context, channelID string, scope channel.Scope, peerID string, until time.Time) error
	SetRhythm(ctx context.Context, channelID string, scope channel.Scope, peerID, rhythm string) error
}

// Options wires the router's collaborators.
type Options struct {
	Sessions Sessions
	Runtime  Runtime
	Models   ModelCatalog
	Presets  PresetCatalog
	Usage    usage.StatsStore
	Forget   Forgetter
	Groups   GroupState
	// Reply delivers a command reply (typically via channel.Dispatcher using
	// req.ReplyRef as the passive anchor).
	Reply  func(ctx context.Context, req Request, text string) error
	Health func(channelID string) channel.Health
	// OnNewSession is called after /new resets the session epoch so callers can
	// drop per-session in-memory caches (e.g. the group history ring).
	OnNewSession func(key session.Key)
	Now          func() time.Time
	Logger       *slog.Logger
}

// Router matches slash commands and executes them; unknown "/xxx" texts are
// reported as not handled so they fall through as ordinary messages.
type Router struct {
	opts   Options
	byName map[string]*Spec
	order  []*Spec
}

func NewRouter(opts Options) *Router {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Router{opts: opts, byName: make(map[string]*Spec)}
}

// Register adds a command and its aliases.
func (r *Router) Register(s Spec) {
	s.Name = normalizeToken(s.Name)
	if s.Name == "" || s.Run == nil {
		return
	}
	sp := &s
	if prev, ok := r.byName[sp.Name]; ok {
		for i, x := range r.order {
			if x == prev {
				r.order[i] = sp
				break
			}
		}
	} else {
		r.order = append(r.order, sp)
	}
	r.byName[sp.Name] = sp
	for _, a := range sp.Aliases {
		if a = normalizeToken(a); a != "" {
			r.byName[a] = sp
		}
	}
}

func normalizeToken(s string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "/"))
}

// Execute implements Executor.
func (r *Router) Execute(ctx context.Context, req Request) (bool, error) {
	text := strings.TrimSpace(req.Text)
	if !strings.HasPrefix(text, "/") {
		return false, nil
	}
	fields := strings.Fields(text[1:])
	if len(fields) == 0 {
		return false, nil
	}
	spec := r.byName[strings.ToLower(fields[0])]
	if spec == nil {
		return false, nil
	}
	if req.Tier < spec.MinTier {
		r.reply(ctx, req, fmt.Sprintf("权限不足：该命令需要 %s 及以上身份。", spec.MinTier))
		return true, nil
	}
	out, err := spec.Run(ctx, req, fields[1:])
	if err != nil {
		r.opts.Logger.Warn("command failed", "cmd", spec.Name, "err", err)
		out = fmt.Sprintf("命令 /%s 执行失败：%v", spec.Name, err)
	}
	if out != "" {
		r.reply(ctx, req, out)
	}
	return true, nil
}

func (r *Router) reply(ctx context.Context, req Request, text string) {
	if r.opts.Reply == nil || text == "" {
		return
	}
	if err := r.opts.Reply(ctx, req, text); err != nil {
		r.opts.Logger.Warn("command reply failed", "err", err)
	}
}

// Help renders the command list visible to tier.
func (r *Router) Help(tier auth.Tier) string {
	var b strings.Builder
	b.WriteString("可用命令：")
	n := 0
	for _, sp := range r.order {
		if tier < sp.MinTier {
			continue
		}
		usage := sp.Usage
		if usage == "" {
			usage = "/" + sp.Name
		}
		b.WriteString("\n" + usage)
		if sp.Desc != "" {
			b.WriteString(" — " + sp.Desc)
		}
		n++
	}
	if n == 0 {
		return "当前身份没有可用命令。"
	}
	return b.String()
}
