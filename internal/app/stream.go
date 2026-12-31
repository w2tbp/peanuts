package app

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// streamFlushRunes is the character threshold that flushes buffered deltas
// before the throttle interval elapses.
const streamFlushRunes = 80

type streamSender func(ctx context.Context, text string, final bool) error

type streamFinish struct {
	text  string
	abort bool
}

type streamEvent struct {
	delta  string
	finish *streamFinish
}

// streamSink collects incremental model output and forwards throttled
// snapshots to a streaming dispatcher. A single worker goroutine owns the
// buffer and timer so sends stay ordered; Close/Abort flush and stop it.
type streamSink struct {
	ctx       context.Context
	in        chan streamEvent
	throttle  time.Duration
	charLimit int
	send      streamSender
	log       *slog.Logger
	wg        sync.WaitGroup
	closeOnce sync.Once
	streamed  atomic.Bool
	finalErr  error
}

func newStreamSink(ctx context.Context, throttle time.Duration, charLimit int, send streamSender, log *slog.Logger) *streamSink {
	if charLimit <= 0 {
		charLimit = streamFlushRunes
	}
	if log == nil {
		log = slog.Default()
	}
	s := &streamSink{
		ctx:       ctx,
		in:        make(chan streamEvent, 64),
		throttle:  throttle,
		charLimit: charLimit,
		send:      send,
		log:       log,
	}
	s.wg.Add(1)
	go s.run()
	return s
}

func (s *streamSink) Text(delta string) {
	if delta == "" {
		return
	}
	select {
	case s.in <- streamEvent{delta: delta}:
	case <-s.ctx.Done():
	}
}

func (s *streamSink) Reasoning(string) {}

// Streamed reports whether at least one incremental update was sent.
func (s *streamSink) Streamed() bool { return s.streamed.Load() }

// Close flushes the authoritative final text; it is safe to call once after
// the runtime returns and must not be combined with Abort.
func (s *streamSink) Close(finalText string) error {
	s.closeOnce.Do(func() {
		s.finish(streamFinish{text: finalText})
		s.wg.Wait()
	})
	return s.finalErr
}

// Abort closes any opened stream with the last flushed text without sending
// unstreamed partial output as a reply.
func (s *streamSink) Abort() {
	s.closeOnce.Do(func() {
		s.finish(streamFinish{abort: true})
		s.wg.Wait()
	})
}

func (s *streamSink) finish(f streamFinish) {
	select {
	case s.in <- streamEvent{finish: &f}:
	case <-s.ctx.Done():
	}
	close(s.in)
}

func (s *streamSink) run() {
	defer s.wg.Done()
	var buf strings.Builder
	var lastFlushed string
	var pendingRunes int
	var timer *time.Timer
	var timerC <-chan time.Time
	failed := false

	stopTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer = nil
		timerC = nil
	}
	flush := func() {
		if failed {
			return
		}
		text := buf.String()
		if strings.TrimSpace(text) == "" || text == lastFlushed {
			return
		}
		if err := s.send(s.ctx, text, false); err != nil {
			failed = true
			if s.ctx.Err() == nil {
				s.log.Warn("stream incremental send failed, buffering until final", "err", err)
			}
			return
		}
		lastFlushed = text
		pendingRunes = 0
		s.streamed.Store(true)
	}
	finish := func(f streamFinish) {
		stopTimer()
		if s.ctx.Err() != nil {
			return
		}
		if f.abort {
			if s.streamed.Load() && strings.TrimSpace(lastFlushed) != "" {
				if err := s.send(s.ctx, lastFlushed, true); err != nil {
					s.log.Warn("stream abort finalize failed", "err", err)
				}
			}
			return
		}
		if strings.TrimSpace(f.text) == "" {
			return
		}
		if err := s.send(s.ctx, f.text, true); err != nil {
			s.finalErr = err
		}
	}

	for {
		select {
		case evt, ok := <-s.in:
			if !ok {
				stopTimer()
				return
			}
			if evt.delta != "" {
				buf.WriteString(evt.delta)
				pendingRunes += utf8.RuneCountInString(evt.delta)
				if !failed && pendingRunes >= s.charLimit {
					stopTimer()
					flush()
				} else if !failed && timer == nil && s.throttle > 0 {
					timer = time.NewTimer(s.throttle)
					timerC = timer.C
				} else if !failed && s.throttle <= 0 {
					flush()
				}
			}
			if evt.finish != nil {
				finish(*evt.finish)
				return
			}
		case <-timerC:
			timer = nil
			timerC = nil
			flush()
		case <-s.ctx.Done():
			stopTimer()
			return
		}
	}
}
