package channel

import (
	"sync"
	"time"
)

const (
	DefaultGroupAnchorTTL = 5 * time.Minute
	DefaultC2CAnchorTTL   = 30 * time.Minute
	DefaultMaxReplies     = 5
)

// anchorKey identifies a passive-reply anchor. msg_id and event_id are
// mutually exclusive on QQ; msg_id wins when both are present.
func anchorKey(ref ReplyRef) string {
	if ref.MsgID != "" {
		return "m:" + ref.MsgID
	}
	if ref.EventID != "" {
		return "e:" + ref.EventID
	}
	return ""
}

type anchorState struct {
	msgID     string
	eventID   string
	expiresAt time.Time
	nextSeq   int
	event     bool // event_id anchors are single-use
}

func (a *anchorState) key() string {
	if a.event {
		return "e:" + a.eventID
	}
	return "m:" + a.msgID
}

// AnchorCache is the in-memory msgid-cache: per (scope, peer) recent passive
// reply anchors with TTLs and a per-anchor msg_seq counter.
type AnchorCache struct {
	mu           sync.Mutex
	groupTTL     time.Duration
	c2cTTL       time.Duration
	maxPerTarget int
	now          func() time.Time
	targets      map[string][]*anchorState // oldest first
}

func NewAnchorCache(groupTTL, c2cTTL time.Duration) *AnchorCache {
	if groupTTL <= 0 {
		groupTTL = DefaultGroupAnchorTTL
	}
	if c2cTTL <= 0 {
		c2cTTL = DefaultC2CAnchorTTL
	}
	return &AnchorCache{
		groupTTL:     groupTTL,
		c2cTTL:       c2cTTL,
		maxPerTarget: 10,
		now:          time.Now,
		targets:      map[string][]*anchorState{},
	}
}

func (c *AnchorCache) ttlFor(scope Scope) time.Duration {
	if scope == ScopeGroup {
		return c.groupTTL
	}
	return c.c2cTTL
}

func targetKey(scope Scope, peerID string) string {
	return string(scope) + ":" + peerID
}

func (c *AnchorCache) newAnchor(scope Scope, ref ReplyRef, now time.Time) *anchorState {
	if ref.MsgID != "" {
		return &anchorState{msgID: ref.MsgID, expiresAt: now.Add(c.ttlFor(scope)), nextSeq: 1}
	}
	return &anchorState{eventID: ref.EventID, expiresAt: now.Add(c.ttlFor(scope)), nextSeq: 1, event: true}
}

// Remember records a passive anchor for later fallback use. Re-remembering the
// same anchor keeps its msg_seq counter and extends its expiry.
func (c *AnchorCache) Remember(scope Scope, peerID string, ref ReplyRef) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := anchorKey(ref)
	if key == "" || peerID == "" {
		return
	}
	now := c.now()
	tk := targetKey(scope, peerID)
	list := c.targets[tk]
	ttl := c.ttlFor(scope)
	for _, a := range list {
		if a.key() == key && now.Before(a.expiresAt) {
			if exp := now.Add(ttl); exp.After(a.expiresAt) {
				a.expiresAt = exp
			}
			return
		}
	}
	list = append(list, c.newAnchor(scope, ref, now))
	c.targets[tk] = c.prune(list, now, c.maxPerTarget)
}

// Claim assigns the next msg_seq on an explicit anchor. It returns false when
// the anchor is expired, already used up, or rejected by the limiter.
func (c *AnchorCache) Claim(scope Scope, peerID string, ref ReplyRef, limiter *ReplyLimiter) (ReplyRef, bool) {
	key := anchorKey(ref)
	if key == "" || peerID == "" {
		return ReplyRef{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	tk := targetKey(scope, peerID)
	list := c.targets[tk]
	var found *anchorState
	for _, a := range list {
		if a.key() == key {
			found = a
			break
		}
	}
	if found == nil {
		found = c.newAnchor(scope, ref, now)
		list = append(list, found)
	}
	if !now.Before(found.expiresAt) {
		c.targets[tk] = c.prune(list, now, c.maxPerTarget)
		return ReplyRef{}, false
	}
	if found.event && found.nextSeq > 1 {
		return ReplyRef{}, false
	}
	if limiter != nil && !limiter.Acquire(key) {
		return ReplyRef{}, false
	}
	seq := found.nextSeq
	found.nextSeq++
	c.targets[tk] = c.prune(list, now, c.maxPerTarget)
	return ReplyRef{MsgID: found.msgID, EventID: found.eventID, Seq: seq}, true
}

// ClaimLatest picks the newest usable anchor for the target.
func (c *AnchorCache) ClaimLatest(scope Scope, peerID string, limiter *ReplyLimiter, skip map[string]bool) (ReplyRef, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	tk := targetKey(scope, peerID)
	list := c.prune(c.targets[tk], now, c.maxPerTarget)
	c.targets[tk] = list
	for i := len(list) - 1; i >= 0; i-- {
		a := list[i]
		key := a.key()
		if skip[key] {
			continue
		}
		if !now.Before(a.expiresAt) {
			continue
		}
		if a.event && a.nextSeq > 1 {
			continue
		}
		if limiter != nil && !limiter.Acquire(key) {
			continue
		}
		seq := a.nextSeq
		a.nextSeq++
		return ReplyRef{MsgID: a.msgID, EventID: a.eventID, Seq: seq}, true
	}
	return ReplyRef{}, false
}

func (c *AnchorCache) prune(list []*anchorState, now time.Time, max int) []*anchorState {
	out := list[:0]
	for _, a := range list {
		if now.Before(a.expiresAt) {
			out = append(out, a)
		}
	}
	if max > 0 && len(out) > max {
		out = out[len(out)-max:]
	}
	return out
}

type limitEntry struct {
	uses   int
	lastAt time.Time
}

// ReplyLimiter enforces a per-anchor reply count limit (and optional minimum
// interval between replies on the same anchor).
type ReplyLimiter struct {
	mu           sync.Mutex
	maxPerAnchor int
	cooldown     time.Duration
	now          func() time.Time
	entries      map[string]*limitEntry
}

func NewReplyLimiter(maxPerAnchor int, cooldown time.Duration) *ReplyLimiter {
	if maxPerAnchor <= 0 {
		maxPerAnchor = DefaultMaxReplies
	}
	if cooldown < 0 {
		cooldown = 0
	}
	return &ReplyLimiter{
		maxPerAnchor: maxPerAnchor,
		cooldown:     cooldown,
		now:          time.Now,
		entries:      map[string]*limitEntry{},
	}
}

// Acquire atomically reserves one reply slot on the anchor key.
func (l *ReplyLimiter) Acquire(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.entries) > 4096 {
		for k, e := range l.entries {
			if now.Sub(e.lastAt) > time.Hour {
				delete(l.entries, k)
			}
		}
	}
	e, ok := l.entries[key]
	if !ok {
		e = &limitEntry{}
		l.entries[key] = e
	}
	if e.uses >= l.maxPerAnchor {
		return false
	}
	if l.cooldown > 0 && !e.lastAt.IsZero() && now.Sub(e.lastAt) < l.cooldown {
		return false
	}
	e.uses++
	e.lastAt = now
	return true
}

// Uses reports how many reply slots have been consumed for key.
func (l *ReplyLimiter) Uses(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.entries[key]; ok {
		return e.uses
	}
	return 0
}

// RecordFailure marks an anchor as unusable after the platform rejected its
// passive reply (e.g. expired msg_id).
func (l *ReplyLimiter) RecordFailure(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok {
		e = &limitEntry{}
		l.entries[key] = e
	}
	e.uses = l.maxPerAnchor
	e.lastAt = l.now()
}
