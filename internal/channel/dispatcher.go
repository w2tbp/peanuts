package channel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

type DispatcherOptions struct {
	ChunkLimit          int
	GroupAnchorTTL      time.Duration
	C2CAnchorTTL        time.Duration
	MaxRepliesPerAnchor int
	AnchorCooldown      time.Duration
	ActiveMinInterval   time.Duration
	Logger              *slog.Logger
}

// Dispatcher centralizes outbound delivery for one channel adapter: markdown
// chunking, passive-anchor fallback (explicit -> cached -> active push) and
// msg_seq assignment. Callers never set ReplyRef.Seq themselves.
type Dispatcher struct {
	adapter        Adapter
	caps           Capabilities
	anchors        *AnchorCache
	limiter        *ReplyLimiter
	chunkLimit     int
	log            *slog.Logger
	activeInterval time.Duration
	activeMu       sync.Mutex
	lastActive     time.Time

	streamMu sync.Mutex
	streams  map[string]*streamEntry
}

type streamState struct {
	opened   bool
	active   bool
	ref      ReplyRef
	lastText string
	updated  time.Time
}

type streamEntry struct {
	mu    sync.Mutex
	refs  int
	state *streamState
}

func NewDispatcher(adapter Adapter, opts DispatcherOptions) *Dispatcher {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	chunkLimit := opts.ChunkLimit
	if chunkLimit <= 0 {
		chunkLimit = 4500
	}
	caps := adapter.Capabilities()
	if caps.MaxTextLen > 0 && caps.MaxTextLen < chunkLimit {
		chunkLimit = caps.MaxTextLen
	}
	return &Dispatcher{
		adapter:        adapter,
		caps:           caps,
		anchors:        NewAnchorCache(opts.GroupAnchorTTL, opts.C2CAnchorTTL),
		limiter:        NewReplyLimiter(opts.MaxRepliesPerAnchor, opts.AnchorCooldown),
		chunkLimit:     chunkLimit,
		log:            opts.Logger,
		activeInterval: opts.ActiveMinInterval,
		streams:        map[string]*streamEntry{},
	}
}

func (d *Dispatcher) Capabilities() Capabilities { return d.caps }

// Remember records a passive reply anchor (from an inbound event) so later
// outbounds can fall back to it and share its msg_seq counter.
func (d *Dispatcher) Remember(scope Scope, peerID string, ref ReplyRef) {
	d.anchors.Remember(scope, peerID, ref)
}

// Send delivers msg, splitting text as needed. It returns one receipt per
// platform message actually sent. Sends sharing a non-empty StreamKey are
// serialized and reuse a single passive anchor.
func (d *Dispatcher) Send(ctx context.Context, msg Outbound) ([]Receipt, error) {
	if msg.PeerID == "" {
		return nil, fmt.Errorf("channel: outbound peer id is empty")
	}
	if msg.StreamKey != "" {
		switch msg.Kind {
		case "", OutKindText, OutKindMarkdown:
			return d.sendStream(ctx, msg)
		}
	}
	return d.sendStandard(ctx, msg)
}

func (d *Dispatcher) sendStandard(ctx context.Context, msg Outbound) ([]Receipt, error) {
	switch msg.Kind {
	case "", OutKindText, OutKindMarkdown:
		kind := msg.Kind
		if kind == "" {
			kind = OutKindText
		}
		if kind == OutKindMarkdown && !d.caps.Markdown {
			kind = OutKindText
		}
		keyboard := msg.Keyboard
		if keyboard != nil && !d.caps.Buttons {
			keyboard = nil
		}
		if keyboard != nil && kind == OutKindText && d.caps.Markdown {
			kind = OutKindMarkdown
		}
		chunks := SplitMarkdown(msg.Text, d.chunkLimit)
		if len(chunks) == 0 {
			return nil, fmt.Errorf("channel: empty outbound text")
		}
		receipts := make([]Receipt, 0, len(chunks))
		for i, chunk := range chunks {
			part := msg
			part.Kind = kind
			part.Text = chunk
			part.Media = nil
			part.Card = nil
			part.Keyboard = nil
			part.StreamKey = ""
			part.StreamFinal = false
			if i > 0 {
				part.QuoteID = ""
			}
			if i == len(chunks)-1 {
				part.Keyboard = keyboard
			}
			r, err := d.sendWithFallback(ctx, part)
			if err != nil {
				return receipts, err
			}
			receipts = append(receipts, r)
		}
		return receipts, nil

	case OutKindMedia:
		if msg.Media == nil {
			return nil, fmt.Errorf("channel: media outbound without media payload")
		}
		r, err := d.sendWithFallback(ctx, msg)
		if err != nil {
			return nil, err
		}
		return []Receipt{r}, nil

	case OutKindCard:
		if msg.Card == nil {
			return nil, fmt.Errorf("channel: card outbound without card payload")
		}
		if !d.caps.Card {
			part := msg
			part.Kind = OutKindText
			part.Card = nil
			part.Text = strings.TrimSpace(msg.Card.Title + "\n" + msg.Card.Desc + "\n" + msg.Card.URL)
			return d.Send(ctx, part)
		}
		r, err := d.sendWithFallback(ctx, msg)
		if err != nil {
			return nil, err
		}
		return []Receipt{r}, nil

	default:
		return nil, fmt.Errorf("%w: kind %q", ErrUnsupported, msg.Kind)
	}
}

func (d *Dispatcher) acquireStream(key string) *streamEntry {
	now := time.Now()
	d.streamMu.Lock()
	if d.streams == nil {
		d.streams = map[string]*streamEntry{}
	}
	for k, e := range d.streams {
		if k != key && e.refs == 0 && (e.state == nil || now.Sub(e.state.updated) > 10*time.Minute) {
			delete(d.streams, k)
		}
	}
	e := d.streams[key]
	if e == nil {
		e = &streamEntry{}
		d.streams[key] = e
	}
	e.refs++
	d.streamMu.Unlock()
	e.mu.Lock()
	return e
}

func (d *Dispatcher) releaseStream(key string, e *streamEntry) {
	e.mu.Unlock()
	d.streamMu.Lock()
	e.refs--
	if e.refs == 0 && e.state == nil {
		delete(d.streams, key)
	}
	d.streamMu.Unlock()
}

func (d *Dispatcher) sendStream(ctx context.Context, msg Outbound) ([]Receipt, error) {
	e := d.acquireStream(msg.StreamKey)
	defer d.releaseStream(msg.StreamKey, e)

	kind := msg.Kind
	if kind == "" {
		kind = OutKindText
	}
	if kind == OutKindMarkdown && !d.caps.Markdown {
		kind = OutKindText
	}
	keyboard := msg.Keyboard
	if keyboard != nil && !d.caps.Buttons {
		keyboard = nil
	}
	if keyboard != nil && kind == OutKindText && d.caps.Markdown {
		kind = OutKindMarkdown
	}

	if strings.TrimSpace(msg.Text) == "" {
		if msg.StreamFinal {
			e.state = nil
			return nil, fmt.Errorf("channel: empty outbound text")
		}
		return nil, nil
	}

	// Adapters without native streaming degrade to a one-shot chunked final
	// message; intermediate updates are dropped.
	if !d.caps.Streaming {
		if !msg.StreamFinal {
			return nil, nil
		}
		e.state = nil
		part := msg
		part.Kind = kind
		part.Keyboard = keyboard
		part.StreamKey = ""
		part.StreamFinal = false
		return d.sendStandard(ctx, part)
	}

	if e.state == nil {
		e.state = &streamState{}
	}
	st := e.state
	st.updated = time.Now()

	if !msg.StreamFinal {
		if st.opened && st.lastText == msg.Text {
			return nil, nil
		}
		part := msg
		part.Kind = kind
		part.Keyboard = nil
		r, err := d.streamUpdate(ctx, st, part)
		if err != nil {
			return nil, err
		}
		st.lastText = msg.Text
		st.updated = time.Now()
		return []Receipt{r}, nil
	}

	if st.opened {
		part := msg
		part.Kind = kind
		part.Keyboard = keyboard
		part.StreamFinal = true
		r, err := d.streamUpdate(ctx, st, part)
		e.state = nil
		if err != nil {
			return nil, err
		}
		st.lastText = msg.Text
		return []Receipt{r}, nil
	}

	// No intermediate update succeeded: send the final text as a regular
	// segmented message so nothing is lost.
	e.state = nil
	part := msg
	part.Kind = kind
	part.Keyboard = keyboard
	part.StreamKey = ""
	part.StreamFinal = false
	return d.sendStandard(ctx, part)
}

func (d *Dispatcher) streamUpdate(ctx context.Context, st *streamState, part Outbound) (Receipt, error) {
	if st.opened {
		if st.active {
			p := part
			p.ReplyTo = nil
			r, err := d.adapter.Send(ctx, p)
			if err != nil {
				return Receipt{}, err
			}
			r.Passive = false
			r.Seq = 0
			return r, nil
		}
		ref := st.ref
		r, err := d.tryPassive(ctx, part, ref)
		if err == nil {
			return r, nil
		}
		if !errors.Is(err, ErrPassiveReplyRejected) {
			return Receipt{}, err
		}
		d.limiter.RecordFailure(anchorKey(ref))
		d.log.Warn("stream passive reply rejected, switching anchor", "scope", part.Scope, "peer", part.PeerID, "anchor", anchorKey(ref), "err", err)
		st.opened = false
		st.ref = ReplyRef{}
	}
	r, active, ref, err := d.openStreamDelivery(ctx, part)
	if err != nil {
		return Receipt{}, err
	}
	st.opened = true
	st.active = active
	st.ref = ref
	return r, nil
}

func (d *Dispatcher) openStreamDelivery(ctx context.Context, part Outbound) (Receipt, bool, ReplyRef, error) {
	tried := map[string]bool{}
	if part.ReplyTo.Valid() {
		explicit := *part.ReplyTo
		key := anchorKey(explicit)
		if ref, ok := d.anchors.Claim(part.Scope, part.PeerID, explicit, d.limiter); ok {
			r, err := d.tryPassive(ctx, part, ref)
			if err == nil {
				return r, false, ref, nil
			}
			if !errors.Is(err, ErrPassiveReplyRejected) {
				return Receipt{}, false, ReplyRef{}, err
			}
			tried[key] = true
			d.limiter.RecordFailure(key)
			d.log.Warn("passive reply rejected, falling back", "scope", part.Scope, "peer", part.PeerID, "anchor", key, "err", err)
		}
	}
	for {
		ref, ok := d.anchors.ClaimLatest(part.Scope, part.PeerID, d.limiter, tried)
		if !ok {
			break
		}
		key := anchorKey(ref)
		tried[key] = true
		r, err := d.tryPassive(ctx, part, ref)
		if err == nil {
			return r, false, ref, nil
		}
		if !errors.Is(err, ErrPassiveReplyRejected) {
			return Receipt{}, false, ReplyRef{}, err
		}
		d.limiter.RecordFailure(key)
		d.log.Warn("cached anchor rejected, falling back", "scope", part.Scope, "peer", part.PeerID, "anchor", key, "err", err)
	}
	if err := d.waitActiveSlot(ctx); err != nil {
		return Receipt{}, false, ReplyRef{}, err
	}
	p := part
	p.ReplyTo = nil
	r, err := d.adapter.Send(ctx, p)
	if err != nil {
		return Receipt{}, false, ReplyRef{}, err
	}
	r.Passive = false
	r.Seq = 0
	d.log.Debug("sent active push", "scope", part.Scope, "peer", part.PeerID, "kind", part.Kind)
	return r, true, ReplyRef{}, nil
}

func (d *Dispatcher) sendWithFallback(ctx context.Context, part Outbound) (Receipt, error) {
	tried := map[string]bool{}

	if part.ReplyTo.Valid() {
		explicit := *part.ReplyTo
		key := anchorKey(explicit)
		tried[key] = true
		if ref, ok := d.anchors.Claim(part.Scope, part.PeerID, explicit, d.limiter); ok {
			r, err := d.tryPassive(ctx, part, ref)
			if err == nil {
				return r, nil
			}
			if !errors.Is(err, ErrPassiveReplyRejected) {
				return Receipt{}, err
			}
			d.limiter.RecordFailure(key)
			d.log.Warn("passive reply rejected, falling back", "scope", part.Scope, "peer", part.PeerID, "anchor", key, "err", err)
		}
	}

	for {
		ref, ok := d.anchors.ClaimLatest(part.Scope, part.PeerID, d.limiter, tried)
		if !ok {
			break
		}
		key := anchorKey(ref)
		tried[key] = true
		r, err := d.tryPassive(ctx, part, ref)
		if err == nil {
			return r, nil
		}
		if !errors.Is(err, ErrPassiveReplyRejected) {
			return Receipt{}, err
		}
		d.limiter.RecordFailure(key)
		d.log.Warn("cached anchor rejected, falling back", "scope", part.Scope, "peer", part.PeerID, "anchor", key, "err", err)
	}

	return d.activePush(ctx, part)
}

func (d *Dispatcher) tryPassive(ctx context.Context, part Outbound, ref ReplyRef) (Receipt, error) {
	p := part
	p.ReplyTo = &ref
	r, err := d.adapter.Send(ctx, p)
	if err != nil {
		return Receipt{}, err
	}
	r.Passive = true
	r.Seq = ref.Seq
	return r, nil
}

func (d *Dispatcher) activePush(ctx context.Context, part Outbound) (Receipt, error) {
	if err := d.waitActiveSlot(ctx); err != nil {
		return Receipt{}, err
	}
	p := part
	p.ReplyTo = nil
	r, err := d.adapter.Send(ctx, p)
	if err != nil {
		return Receipt{}, err
	}
	r.Passive = false
	r.Seq = 0
	d.log.Debug("sent active push", "scope", part.Scope, "peer", part.PeerID, "kind", part.Kind)
	return r, nil
}

func (d *Dispatcher) waitActiveSlot(ctx context.Context) error {
	if d.activeInterval <= 0 {
		return nil
	}
	d.activeMu.Lock()
	defer d.activeMu.Unlock()
	if wait := d.activeInterval - time.Since(d.lastActive); wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	d.lastActive = time.Now()
	return nil
}
