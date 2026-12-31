package pipeline

import (
	"context"
	"strings"
	"sync"

	"peanuts/internal/channel"
)

// WakeOptions configures group wake rules.
type WakeOptions struct {
	// Active reports whether (sessionKey, senderID) currently sits inside an
	// active quietwindow batch: such follow-up fragments pass even without @.
	Active func(sessionKey, senderID string) bool
	// Words supplies the current wake word tables. It is read per group message
	// so admin settings changes take effect without restart; nil or empty tables
	// disable the wake-word engine (only explicit @ / quote triggers).
	Words func() WakeWordTables
	// WordsFor, when set, resolves wake tables per channel ID so each bot can
	// have its own wake word configuration. It takes precedence over Words.
	WordsFor func(channelID string) WakeWordTables
	// AppID resolves the bot AppID of a channel for <@!appId> explicit mention
	// detection (optional).
	AppID func(channelID string) string
	// OnHit reports an implicit wake-word hit (debug logging).
	OnHit func(channelID string, hit WakeHit, ev channel.Event)
	// Silent reports whether a group is muted via /silent. Muted groups drop
	// all messages as untriggered while slash commands still run earlier in
	// the pipeline.
	Silent func(channelID string, peerID string) bool
	// Untriggered is called for a group message dropped by wake so history can
	// persist it as role=context (only untriggered chat reaches persistence).
	Untriggered func(ctx context.Context, m *Message)
}

// Wake decides whether a message triggers the agent. C2C always triggers;
// group messages require an explicit @ / quote, a wake-word hit, or an active
// quietwindow batch. Untriggered messages are dropped here: no attachment
// download, no timer, no session queue entry — only the history entry recorded
// earlier remains.
type Wake struct {
	opts WakeOptions

	mu       sync.Mutex
	compiled map[string]*CompiledWake // keyed by wake-table signature
}

func NewWake(opts WakeOptions) *Wake {
	return &Wake{opts: opts}
}

func (w *Wake) Name() string { return "wake" }

func (w *Wake) Handle(ctx context.Context, m *Message, next Next) error {
	if m.Ev.Kind != channel.KindMessage {
		m.Drop = true
		return nil
	}
	text := strings.TrimSpace(m.Ev.Text)
	switch m.Ev.Scope {
	case channel.ScopeC2C:
		m.TriggerText = text
		return next(ctx, m)
	case channel.ScopeGroup:
		if w.opts.Silent != nil && w.opts.Silent(m.Ev.ChannelID, m.Ev.PeerID) {
			m.Drop = true
			if w.opts.Untriggered != nil {
				w.opts.Untriggered(ctx, m)
			}
			return nil
		}
		if w.explicit(m) || (w.opts.Active != nil && w.opts.Active(m.SessionKey, m.Ev.SenderID)) || w.wakeWordHit(m) {
			m.TriggerText = text
			return next(ctx, m)
		}
		m.Drop = true
		if w.opts.Untriggered != nil {
			w.opts.Untriggered(ctx, m)
		}
		return nil
	default:
		m.Drop = true
		return nil
	}
}

func (w *Wake) appID(channelID string) string {
	if w.opts.AppID == nil {
		return ""
	}
	return w.opts.AppID(channelID)
}

// explicit reports whether the bot was addressed directly: platform @, a quote
// of a bot reply, a mention flagged is_you, or an inline <@!appId> marker.
func (w *Wake) explicit(m *Message) bool {
	if m.Ev.AtBot || m.Ev.QuoteBot {
		return true
	}
	for _, mt := range m.Ev.Mentions {
		if mt.IsYou {
			return true
		}
	}
	return textMentionsApp(m.Ev.Text, w.appID(m.Ev.ChannelID))
}

func (w *Wake) wakeWordHit(m *Message) bool {
	if w == nil || (w.opts.Words == nil && w.opts.WordsFor == nil) {
		return false
	}
	var tables WakeWordTables
	if w.opts.WordsFor != nil {
		tables = w.opts.WordsFor(m.Ev.ChannelID)
	} else {
		tables = w.opts.Words()
	}
	compiled := w.compiledFor(tables)
	if compiled == nil {
		return false
	}
	appID := w.appID(m.Ev.ChannelID)
	if isExplicitMention(m.Ev, appID) {
		return false
	}
	hit, ok := ScanWake(PrepareText(m.Ev.Text, m.Ev.Mentions), compiled)
	if !ok {
		return false
	}
	if w.opts.OnHit != nil {
		w.opts.OnHit(m.Ev.ChannelID, hit, m.Ev)
	}
	return true
}

func (w *Wake) compiledFor(t WakeWordTables) *CompiledWake {
	sig := wakeTablesSig(t)
	if sig == "" {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if c, ok := w.compiled[sig]; ok {
		return c
	}
	c := CompileWordlist(t)
	if len(c.words) == 0 {
		return nil
	}
	if w.compiled == nil {
		w.compiled = map[string]*CompiledWake{}
	}
	w.compiled[sig] = c
	return c
}

func wakeTablesSig(t WakeWordTables) string {
	if len(t.Strong) == 0 && len(t.Weak) == 0 {
		return ""
	}
	return strings.Join(t.Strong, "\x1f") + "\x1e" + strings.Join(t.Weak, "\x1f") + "\x1e" + strings.Join(t.Excludes, "\x1f")
}
