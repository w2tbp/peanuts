package kernel

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// LogEntry is a structured log record kept in the in-memory ring buffer.
type LogEntry struct {
	Time    time.Time      `json:"time"`
	Level   string         `json:"level"`
	Message string         `json:"message"`
	Attrs   map[string]any `json:"attrs,omitempty"`
}

// LogRing is a fixed-capacity in-memory log buffer with fan-out to live
// subscribers (used by GET /logs and the SSE /events stream).
type LogRing struct {
	mu      sync.Mutex
	buf     []LogEntry
	head    int // index of oldest entry
	size    int
	cap     int
	nextSub int
	subs    map[int]chan LogEntry
}

func NewLogRing(capacity int) *LogRing {
	if capacity <= 0 {
		capacity = 500
	}
	return &LogRing{
		buf:  make([]LogEntry, capacity),
		cap:  capacity,
		subs: map[int]chan LogEntry{},
	}
}

func (r *LogRing) Add(e LogEntry) {
	r.mu.Lock()
	if r.size < r.cap {
		idx := (r.head + r.size) % r.cap
		r.buf[idx] = e
		r.size++
	} else {
		r.buf[r.head] = e
		r.head = (r.head + 1) % r.cap
	}
	for _, ch := range r.subs {
		select {
		case ch <- e:
		default:
		}
	}
	r.mu.Unlock()
}

// Snapshot returns entries at or above minLevel ("" = all), newest last,
// capped to the most recent limit entries (limit <= 0 = all).
func (r *LogRing) Snapshot(minLevel string, limit int) []LogEntry {
	minRank := -1 // "" means all levels, including debug
	if minLevel != "" {
		minRank = levelRank(minLevel)
	}
	r.mu.Lock()
	out := make([]LogEntry, 0, r.size)
	for i := 0; i < r.size; i++ {
		e := r.buf[(r.head+i)%r.cap]
		if levelRank(e.Level) >= minRank {
			out = append(out, e)
		}
	}
	r.mu.Unlock()
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func (r *LogRing) Subscribe(buf int) (<-chan LogEntry, func()) {
	if buf <= 0 {
		buf = 64
	}
	ch := make(chan LogEntry, buf)
	r.mu.Lock()
	id := r.nextSub
	r.nextSub++
	r.subs[id] = ch
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		if c, ok := r.subs[id]; ok {
			delete(r.subs, id)
			close(c)
		}
		r.mu.Unlock()
	}
}

func levelRank(l string) int {
	switch strings.ToLower(l) {
	case "debug":
		return 0
	case "info", "":
		return 1
	case "warn", "warning":
		return 2
	case "error":
		return 3
	default:
		return 1
	}
}

// RingHandler is a slog.Handler writing into a LogRing.
type RingHandler struct {
	ring   *LogRing
	level  slog.Leveler
	attrs  map[string]any
	groups []string
}

func NewRingHandler(ring *LogRing, level slog.Leveler) *RingHandler {
	return &RingHandler{ring: ring, level: level}
}

func (h *RingHandler) Enabled(_ context.Context, l slog.Level) bool {
	if h.level == nil {
		return true
	}
	return l >= h.level.Level()
}

func (h *RingHandler) Handle(_ context.Context, r slog.Record) error {
	e := LogEntry{
		Time:    r.Time,
		Level:   levelName(r.Level),
		Message: r.Message,
	}
	if len(h.attrs) > 0 || r.NumAttrs() > 0 {
		e.Attrs = make(map[string]any, len(h.attrs)+r.NumAttrs())
		for k, v := range h.attrs {
			e.Attrs[k] = v
		}
		r.Attrs(func(a slog.Attr) bool {
			addAttr(e.Attrs, h.groups, a)
			return true
		})
	}
	h.ring.Add(e)
	return nil
}

func (h *RingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := *h
	cp.attrs = make(map[string]any, len(h.attrs)+len(attrs))
	for k, v := range h.attrs {
		cp.attrs[k] = v
	}
	for _, a := range attrs {
		addAttr(cp.attrs, h.groups, a)
	}
	return &cp
}

func (h *RingHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	cp := *h
	cp.groups = append(append([]string(nil), h.groups...), name)
	return &cp
}

func addAttr(dst map[string]any, groups []string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		g := append(append([]string(nil), groups...), a.Key)
		for _, sub := range a.Value.Group() {
			addAttr(dst, g, sub)
		}
		return
	}
	key := a.Key
	if len(groups) > 0 {
		key = strings.Join(groups, ".") + "." + key
	}
	if key == "" {
		return
	}
	dst[key] = a.Value.Any()
}

func levelName(l slog.Level) string {
	switch {
	case l < slog.LevelInfo:
		return "debug"
	case l < slog.LevelWarn:
		return "info"
	case l < slog.LevelError:
		return "warn"
	default:
		return "error"
	}
}

// TeeHandler fans out records to multiple handlers.
type TeeHandler struct {
	handlers []slog.Handler
}

func NewTee(handlers ...slog.Handler) slog.Handler {
	return &TeeHandler{handlers: handlers}
}

func (t *TeeHandler) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range t.handlers {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (t *TeeHandler) Handle(ctx context.Context, r slog.Record) error {
	for _, h := range t.handlers {
		if h.Enabled(ctx, r.Level) {
			if err := h.Handle(ctx, r.Clone()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *TeeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := make([]slog.Handler, len(t.handlers))
	for i, h := range t.handlers {
		next[i] = h.WithAttrs(attrs)
	}
	return &TeeHandler{handlers: next}
}

func (t *TeeHandler) WithGroup(name string) slog.Handler {
	next := make([]slog.Handler, len(t.handlers))
	for i, h := range t.handlers {
		next[i] = h.WithGroup(name)
	}
	return &TeeHandler{handlers: next}
}
