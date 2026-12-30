package pipeline

import (
	"container/list"
	"context"
	"sync"
	"time"
)

const (
	defaultDedupTTL      = 10 * time.Minute
	defaultDedupCapacity = 4096
)

type dedupEntry struct {
	id string
	at time.Time
}

// Dedup drops events whose Event.ID was already seen within TTL, protecting
// downstream stages from duplicate dispatches after reconnects/resumes.
type Dedup struct {
	ttl      time.Duration
	capacity int
	now      func() time.Time

	mu    sync.Mutex
	order *list.List
	items map[string]*list.Element
}

// NewDedup creates a TTL + LRU deduplicator. Zero ttl/capacity use defaults.
func NewDedup(ttl time.Duration, capacity int) *Dedup {
	if ttl <= 0 {
		ttl = defaultDedupTTL
	}
	if capacity <= 0 {
		capacity = defaultDedupCapacity
	}
	return &Dedup{
		ttl:      ttl,
		capacity: capacity,
		now:      time.Now,
		order:    list.New(),
		items:    make(map[string]*list.Element),
	}
}

func (d *Dedup) Name() string { return "dedup" }

func (d *Dedup) Handle(ctx context.Context, m *Message, next Next) error {
	id := m.Ev.ID
	if id == "" {
		return next(ctx, m)
	}
	if d.seen(id) {
		m.Drop = true
		return nil
	}
	return next(ctx, m)
}

// Seen records id and reports whether it was already present within TTL.
// Out-of-band routing (interactions, pending foreground answers) uses it to
// enforce the same duplicate suppression as the dedup stage.
func (d *Dedup) Seen(id string) bool {
	if id == "" {
		return false
	}
	return d.seen(id)
}

// seen records id and reports whether it was already present within TTL.
func (d *Dedup) seen(id string) bool {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()

	if el, ok := d.items[id]; ok {
		e := el.Value.(*dedupEntry)
		if now.Sub(e.at) < d.ttl {
			d.order.MoveToFront(el)
			return true
		}
		d.order.Remove(el)
		delete(d.items, id)
	}

	el := d.order.PushFront(&dedupEntry{id: id, at: now})
	d.items[id] = el
	for d.order.Len() > d.capacity {
		back := d.order.Back()
		if back == nil {
			break
		}
		e := back.Value.(*dedupEntry)
		d.order.Remove(back)
		delete(d.items, e.id)
	}
	return false
}
