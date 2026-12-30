package kernel

import (
	"context"
	"sync"
	"time"
)

const (
	TopicMessageInbound  = "message.inbound"
	TopicMessageOutbound = "message.outbound"
	TopicSession         = "session.event"
	TopicUsage           = "usage"
	TopicMemoryJob       = "memory.job"
	TopicLog             = "log"
)

// Event is a bus message.
type Event struct {
	Topic     string
	ChannelID string
	SessionID string
	Payload   any
	Time      time.Time
}

// Bus is the in-process publish/subscribe contract between modules.
type Bus interface {
	Publish(ctx context.Context, ev Event) error
	Subscribe(topic string, fn func(context.Context, Event)) (cancel func())
}

// dropTopics are topics whose subscribers may drop events when slow.
var dropTopics = map[string]bool{
	TopicLog:   true,
	TopicUsage: true,
}

type subscriber struct {
	ch     chan Event
	fn     func(context.Context, Event)
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	drop   bool
}

// MemoryBus is a buffered in-process Bus. Subscribers on non-drop topics apply
// backpressure; drop-topic subscribers never block publishers.
type MemoryBus struct {
	mu     sync.RWMutex
	subs   map[string][]*subscriber
	wg     sync.WaitGroup
	closed bool
}

func NewBus() *MemoryBus {
	return &MemoryBus{subs: map[string][]*subscriber{}}
}

func (b *MemoryBus) Subscribe(topic string, fn func(context.Context, Event)) (cancel func()) {
	ctx, cancelFn := context.WithCancel(context.Background())
	s := &subscriber{
		ch:     make(chan Event, 64),
		fn:     fn,
		ctx:    ctx,
		cancel: cancelFn,
		done:   make(chan struct{}),
		drop:   dropTopics[topic],
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		cancelFn()
		close(s.done)
		return func() {}
	}
	b.subs[topic] = append(b.subs[topic], s)
	b.wg.Add(1)
	b.mu.Unlock()

	go func() {
		defer b.wg.Done()
		defer close(s.done)
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-s.ch:
				fn(ctx, ev)
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			list := b.subs[topic]
			for i, x := range list {
				if x == s {
					b.subs[topic] = append(list[:i:i], list[i+1:]...)
					break
				}
			}
			b.mu.Unlock()
			cancelFn()
			<-s.done
		})
	}
}

func (b *MemoryBus) Publish(ctx context.Context, ev Event) error {
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	b.mu.RLock()
	if b.closed {
		b.mu.RUnlock()
		return context.Canceled
	}
	var targets []*subscriber
	for _, s := range b.subs[ev.Topic] {
		targets = append(targets, s)
	}
	b.mu.RUnlock()

	for _, s := range targets {
		if s.drop {
			select {
			case <-s.ctx.Done():
			case s.ch <- ev:
			default:
			}
			continue
		}
		select {
		case <-s.ctx.Done():
		case s.ch <- ev:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Close cancels all subscriptions and waits for their workers to exit.
func (b *MemoryBus) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	var all []*subscriber
	for _, list := range b.subs {
		all = append(all, list...)
	}
	b.subs = map[string][]*subscriber{}
	b.mu.Unlock()

	for _, s := range all {
		s.cancel()
	}
	b.wg.Wait()
}
