package pipeline

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// QuietWindowConfig mirrors rules.quiet_window. Durations are milliseconds;
// IdleMS <= 0 disables the window entirely.
type QuietWindowConfig struct {
	IdleMS       int
	EmptyShellMS int
	MaxWaitMS    int
	MaxFragments int
}

type quietTimer interface{ Stop() bool }

// QuietWindowOptions configures the idle quiet window.
type QuietWindowOptions struct {
	// Config returns the current settings; it is read per message so admin
	// changes take effect without restart.
	Config func() QuietWindowConfig
	// ConfigForKey, when set, overrides Config per session key (e.g. to apply
	// a group's /quiet /chatty rhythm gear).
	ConfigForKey func(sessionKey string) QuietWindowConfig
	// Tail is the downstream chain run when a batch flushes (fragmentmerge →
	// trigger).
	Tail *Chain
	// Release hands the emitted Trigger to the app for dispatch. It runs
	// without any QuietWindow lock held.
	Release func(ctx context.Context, tr *Trigger)
	Logger  *slog.Logger
	// afterFunc overrides timer scheduling in tests.
	afterFunc func(time.Duration, func()) quietTimer
}

type quietBucket struct {
	key        string
	ctx        context.Context
	cfg        QuietWindowConfig
	held       []*Message
	quietTimer quietTimer
	capTimer   quietTimer
}

// QuietWindow folds consecutive fragments from the same (sessionKey, senderID)
// into one batch and releases it after an idle pause, a fragment-count cap or
// a hard wait cap. Messages entering an open window are held asynchronously:
// Handle marks them Drop and returns, and the flush runs the Tail chain later.
// Only messages that already passed access/tier/command/wake reach this stage.
type QuietWindow struct {
	opts      QuietWindowOptions
	afterFunc func(time.Duration, func()) quietTimer

	mu      sync.Mutex
	closed  bool
	buckets map[string]*quietBucket
	wg      sync.WaitGroup
}

func NewQuietWindow(opts QuietWindowOptions) *QuietWindow {
	q := &QuietWindow{
		opts:      opts,
		afterFunc: opts.afterFunc,
		buckets:   make(map[string]*quietBucket),
	}
	if q.afterFunc == nil {
		q.afterFunc = func(d time.Duration, f func()) quietTimer { return time.AfterFunc(d, f) }
	}
	return q
}

func (*QuietWindow) Name() string { return "quietwindow" }

// Active reports whether (sessionKey, senderID) currently sits inside an open
// quietwindow batch. Wake uses it to let follow-up fragments through without @.
func (q *QuietWindow) Active(sessionKey, senderID string) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	_, ok := q.buckets[quietBucketKey(sessionKey, senderID)]
	return ok
}

func (q *QuietWindow) currentConfig(sessionKey string) (QuietWindowConfig, bool) {
	if q == nil {
		return QuietWindowConfig{}, false
	}
	var cfg QuietWindowConfig
	switch {
	case q.opts.ConfigForKey != nil:
		cfg = q.opts.ConfigForKey(sessionKey)
	case q.opts.Config != nil:
		cfg = q.opts.Config()
	default:
		return QuietWindowConfig{}, false
	}
	// Without a hard cap an endless stream of fragments would never be
	// released; config validation rejects that combination, so treat it as
	// disabled instead of holding messages forever.
	if cfg.IdleMS <= 0 || cfg.MaxWaitMS <= 0 {
		return QuietWindowConfig{}, false
	}
	if cfg.MaxFragments < 1 {
		cfg.MaxFragments = 1
	}
	return cfg, true
}

func (q *QuietWindow) Handle(ctx context.Context, m *Message, next Next) error {
	cfg, enabled := q.currentConfig(m.SessionKey)
	if !enabled {
		return next(ctx, m)
	}
	key := quietBucketKey(m.SessionKey, m.Ev.SenderID)

	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		m.Drop = true
		return nil
	}
	b := q.buckets[key]
	if b == nil {
		b = &quietBucket{
			key:  key,
			ctx:  ctx,
			cfg:  cfg,
			held: make([]*Message, 0, cfg.MaxFragments),
		}
		q.buckets[key] = b
		b.capTimer = q.scheduleLocked(time.Duration(cfg.MaxWaitMS)*time.Millisecond, key)
	}
	b.held = append(b.held, m)
	m.Drop = true
	if len(b.held) >= b.cfg.MaxFragments {
		if b.quietTimer != nil {
			b.quietTimer.Stop()
		}
		q.wg.Add(1)
		q.mu.Unlock()
		defer q.wg.Done()
		q.flush(key)
		return nil
	}
	q.armQuietTimerLocked(b)
	q.mu.Unlock()
	return nil
}

// scheduleLocked arms a timer whose callback is tracked by wg so Close waits
// for flushes already in flight; caller must hold q.mu.
func (q *QuietWindow) scheduleLocked(d time.Duration, key string) quietTimer {
	return q.afterFunc(d, func() {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return
		}
		q.wg.Add(1)
		q.mu.Unlock()
		defer q.wg.Done()
		q.flush(key)
	})
}

// armQuietTimerLocked resets the idle timer from the whole batch: the long
// empty-shell window applies when no fragment carries answerable content.
func (q *QuietWindow) armQuietTimerLocked(b *quietBucket) {
	if b.quietTimer != nil {
		b.quietTimer.Stop()
	}
	window := b.cfg.IdleMS
	if !quietBatchHasContent(b.held) && b.cfg.EmptyShellMS > 0 {
		window = b.cfg.EmptyShellMS
	}
	b.quietTimer = q.scheduleLocked(time.Duration(window)*time.Millisecond, b.key)
}

func quietBatchHasContent(held []*Message) bool {
	for _, m := range held {
		if len(m.Ev.Attachments) > 0 || strings.TrimSpace(cleanFragmentText(m.Ev.Text)) != "" {
			return true
		}
	}
	return false
}

func (q *QuietWindow) flush(key string) {
	q.mu.Lock()
	b := q.buckets[key]
	if b == nil {
		q.mu.Unlock()
		return
	}
	delete(q.buckets, key)
	if b.quietTimer != nil {
		b.quietTimer.Stop()
	}
	if b.capTimer != nil {
		b.capTimer.Stop()
	}
	q.mu.Unlock()

	if len(b.held) == 0 {
		return
	}
	ctx := b.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	survivor := MergeFragments(b.held)
	survivor.Drop = false
	if len(b.held) > 1 && q.opts.Logger != nil {
		q.opts.Logger.Info("quiet window flushed", "key", key, "fragments", len(b.held))
	}
	if q.opts.Tail == nil {
		return
	}
	tr, err := q.opts.Tail.Run(ctx, survivor)
	if err != nil {
		if q.opts.Logger != nil {
			q.opts.Logger.Warn("quiet window tail failed", "key", key, "err", err)
		}
		return
	}
	if tr != nil && q.opts.Release != nil {
		q.opts.Release(ctx, tr)
	}
}

// Close stops all pending timers and drops unflushed batches. It waits for
// timer-driven flushes already in flight to return.
func (q *QuietWindow) Close() {
	if q == nil {
		return
	}
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		for _, b := range q.buckets {
			if b.quietTimer != nil {
				b.quietTimer.Stop()
			}
			if b.capTimer != nil {
				b.capTimer.Stop()
			}
		}
		q.buckets = make(map[string]*quietBucket)
	}
	q.mu.Unlock()
	q.wg.Wait()
}

func quietBucketKey(sessionKey, senderID string) string {
	return sessionKey + "|" + senderID
}
