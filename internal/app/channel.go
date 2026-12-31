package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"peanuts/internal/agent"
	"peanuts/internal/channel"
	"peanuts/internal/command"
	"peanuts/internal/config"
	"peanuts/internal/pipeline"
	"peanuts/internal/server"
	"peanuts/internal/session"
)

type channelRuntime struct {
	id         string
	cfg        config.ChannelConfig
	adapter    channel.Adapter
	dispatcher *channel.Dispatcher
	access     *pipeline.Access
	chain      *pipeline.Chain

	// Guarded by App.chMu.
	started bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func (a *App) channelByID(id string) *channelRuntime {
	a.chMu.RLock()
	defer a.chMu.RUnlock()
	return a.channelLocked(id)
}

// channelLocked finds a runtime; caller must hold a.chMu.
func (a *App) channelLocked(id string) *channelRuntime {
	for _, cr := range a.channels {
		if cr.id == id {
			return cr
		}
	}
	return nil
}

// startChannelLocked launches the serve goroutine for a runtime; caller must
// hold a.chMu.
func (a *App) startChannelLocked(runCtx context.Context, cr *channelRuntime) {
	if cr.started {
		return
	}
	cctx, cancel := context.WithCancel(runCtx)
	cr.cancel = cancel
	cr.done = make(chan struct{})
	cr.started = true
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer close(cr.done)
		a.serveChannel(cctx, cr)
	}()
}

// stopChannelLocked cancels a runtime and returns its done channel (nil when
// it was never started); caller must hold a.chMu.
func (a *App) stopChannelLocked(cr *channelRuntime) chan struct{} {
	if !cr.started {
		return nil
	}
	cr.started = false
	if cr.cancel != nil {
		cr.cancel()
	}
	return cr.done
}

// removeChannelLocked drops a runtime from the active list; caller must hold
// a.chMu.
func (a *App) removeChannelLocked(id string) {
	out := a.channels[:0]
	for _, cr := range a.channels {
		if cr.id != id {
			out = append(out, cr)
		}
	}
	a.channels = out
}

func waitDone(ctx context.Context, done <-chan struct{}, timeout time.Duration) {
	if done == nil {
		return
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
}

// activateChannel installs (or replaces) the runtime for a bound channel and
// starts it immediately when Run is active.
func (a *App) activateChannel(cc config.ChannelConfig) error {
	a.chMu.Lock()
	old := a.channelLocked(cc.ID)
	var oldDone chan struct{}
	if old != nil {
		oldDone = a.stopChannelLocked(old)
		a.removeChannelLocked(cc.ID)
	}
	a.chMu.Unlock()
	waitDone(a.baseCtx, oldDone, 5*time.Second)

	cr, err := a.buildChannelRuntime(cc)
	if err != nil {
		return err
	}
	a.chMu.Lock()
	a.channels = append(a.channels, cr)
	if a.runCtx != nil && a.runCtx.Err() == nil {
		a.startChannelLocked(a.runCtx, cr)
	}
	a.chMu.Unlock()
	a.log.Info("channel activated", "channel", cc.ID)
	return nil
}

// deactivateChannel stops and removes the runtime for a channel.
func (a *App) deactivateChannel(id string) {
	a.chMu.Lock()
	old := a.channelLocked(id)
	var done chan struct{}
	if old != nil {
		done = a.stopChannelLocked(old)
		a.removeChannelLocked(id)
	}
	a.chMu.Unlock()
	waitDone(a.baseCtx, done, 5*time.Second)
}

// serveChannel runs one channel: the adapter's Start loop in its own
// goroutine and the inbound event consumer in this one.
func (a *App) serveChannel(ctx context.Context, cr *channelRuntime) {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.log.Info("channel starting", "channel", cr.id)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		err := cr.adapter.Start(cctx)
		if cctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("adapter stopped unexpectedly")
		}
		a.log.Error("channel adapter stopped", "channel", cr.id, "err", err)
		a.fail(fmt.Errorf("channel %s: %w", cr.id, err))
	}()

	events := cr.adapter.Events()
	for {
		select {
		case <-cctx.Done():
			cancel()
			wg.Wait()
			a.log.Info("channel stopped", "channel", cr.id)
			return
		case ev, ok := <-events:
			if !ok {
				cancel()
				wg.Wait()
				if ctx.Err() == nil {
					a.fail(fmt.Errorf("channel %s: event stream closed", cr.id))
				}
				return
			}
			a.handleEvent(cctx, cr, ev)
		}
	}
}

func (a *App) handleEvent(ctx context.Context, cr *channelRuntime, ev channel.Event) {
	if ev.ReplyRef.Valid() {
		cr.dispatcher.Remember(ev.Scope, ev.PeerID, *ev.ReplyRef)
	}
	if ev.Kind == channel.KindInteraction {
		if a.prompts != nil && cr.access != nil && cr.access.Allows(ev.Scope, ev.PeerID) {
			if a.interceptSeen(ev.ID) {
				return
			}
			a.prompts.HandleInteraction(ev, isOwner(cr.cfg.Owners, ev.SenderID))
		}
		return
	}
	if ev.Kind == channel.KindMessage && a.prompts != nil && cr.access != nil && cr.access.Allows(ev.Scope, ev.PeerID) {
		text := strings.TrimSpace(ev.Text)
		if text != "" && !strings.HasPrefix(text, "/") {
			if a.interceptSeen(ev.ID) {
				return
			}
			if a.prompts.HandleText(ev) {
				a.markUserActive(ctx, ev.ChannelID, ev.Scope, ev.PeerID, ev.ReceivedAt)
				return
			}
		}
	}
	msg := &pipeline.Message{Ev: ev, ReceivedAt: ev.ReceivedAt}
	if msg.ReceivedAt.IsZero() {
		msg.ReceivedAt = time.Now()
	}
	tr, err := cr.chain.Run(ctx, msg)
	if err != nil {
		a.log.Warn("pipeline error", "channel", cr.id, "event", ev.ID, "err", err)
		return
	}
	if ev.Kind == channel.KindMessage && msg.Allowed && !msg.SilentDrop {
		text := msg.TriggerText
		if text == "" {
			text = ev.Text
		}
		a.publishInbound(ev, msg.SessionKey, text, tr != nil)
	}
	if tr == nil {
		return
	}
	a.dispatchTrigger(ctx, cr, tr)
}

func (a *App) dispatchTrigger(ctx context.Context, cr *channelRuntime, tr *pipeline.Trigger) {
	key, err := session.ParseKey(tr.SessionKey)
	if err != nil {
		a.log.Warn("invalid session key", "channel", cr.id, "key", tr.SessionKey, "err", err)
		return
	}
	msg := tr.Message
	ev := msg.Ev
	a.markUserActive(ctx, ev.ChannelID, ev.Scope, ev.PeerID, msg.ReceivedAt)
	ref := msg.ReplyRef.Clone()
	if ref == nil {
		ref = ev.ReplyRef.Clone()
	}
	msgID := ""
	if ref != nil {
		msgID = ref.MsgID
	}

	sess, err := a.sessions.GetOrCreate(ctx, key)
	if err != nil {
		a.log.Warn("create session failed", "channel", cr.id, "key", tr.SessionKey, "err", err)
		return
	}
	sid := sess.ID
	showReasoning := a.showReasoning()
	requireTool := a.requireToolReply()
	useStream := !requireTool && a.streamingEnabled(cr, ev.Scope)
	streamKey := ""
	if useStream {
		streamKey = fmt.Sprintf("%s:%s:%d", cr.id, sid, a.streamSeq.Add(1))
	}
	job := func(jobCtx context.Context) error {
		cur, err := a.sessions.GetByID(jobCtx, sid)
		if err != nil {
			return err
		}
		var sink *streamSink
		var sinkArg agent.StreamSink
		if useStream {
			sink = newStreamSink(jobCtx, a.streamThrottle(), streamFlushRunes, showReasoning, func(sctx context.Context, text string, final bool) error {
				return a.sendStreamPart(sctx, cr, ev.Scope, ev.PeerID, ref, streamKey, text, final)
			}, a.log.With("channel", cr.id, "session", sid))
			sinkArg = sink
		}
		res, err := a.runtime.Run(jobCtx, agent.RunRequest{
			Session:     cur,
			SenderID:    ev.SenderID,
			SenderName:  ev.SenderName,
			Tier:        msg.SenderTier,
			Text:        msg.TriggerText,
			MsgID:       msgID,
			MsgIdx:      ev.MsgIdx,
			Attachments: ev.Attachments,
			Stream:      useStream,
			RequireTool: requireTool,
		}, sinkArg)
		if a.memoryMgr != nil {
			a.memoryMgr.EnqueueBackfill(sid)
		}
		if err != nil {
			if sink != nil {
				sink.Abort()
			}
			if jobCtx.Err() != nil {
				return nil
			}
			a.log.Warn("agent turn failed", "channel", cr.id, "session", sid, "err", err)
			if rerr := a.sendText(jobCtx, cr, ev.Scope, ev.PeerID, ref, agent.FriendlyError(err)); rerr != nil {
				a.log.Warn("send error reply failed", "channel", cr.id, "err", rerr)
			}
			return nil
		}
		if requireTool {
			if sink != nil {
				sink.Abort()
			}
			if res.ToolLimitReached && len(res.Delivered) == 0 && !res.Stopped && jobCtx.Err() == nil {
				a.log.Warn("agent hit tool limit without qq_send delivery", "channel", cr.id, "session", sid)
				if rerr := a.sendText(jobCtx, cr, ev.Scope, ev.PeerID, ref, agent.ToolLimitNotice); rerr != nil {
					a.log.Warn("send tool limit reply failed", "channel", cr.id, "session", sid, "err", rerr)
				}
			}
			return nil
		}
		if res.Stopped || strings.TrimSpace(res.Text) == "" || jobCtx.Err() != nil {
			if sink != nil {
				sink.Abort()
			}
			return nil
		}
		if sink != nil {
			if ferr := sink.Close(res.Text); ferr != nil {
				a.log.Warn("send streaming reply failed", "channel", cr.id, "session", sid, "err", ferr)
				if !sink.Streamed() && jobCtx.Err() == nil {
					if rerr := a.sendText(jobCtx, cr, ev.Scope, ev.PeerID, ref, formatReasoningReply(res.Text, res.Reasoning, showReasoning)); rerr != nil {
						a.log.Warn("send reply fallback failed", "channel", cr.id, "session", sid, "err", rerr)
					}
				}
			}
			return nil
		}
		if rerr := a.sendText(jobCtx, cr, ev.Scope, ev.PeerID, ref, formatReasoningReply(res.Text, res.Reasoning, showReasoning)); rerr != nil {
			a.log.Warn("send reply failed", "channel", cr.id, "session", sid, "err", rerr)
		}
		return nil
	}

	if err := a.sessions.Submit(sid, job); err != nil {
		if errors.Is(err, session.ErrQueueFull) {
			if ctx.Err() == nil {
				if rerr := a.sendText(ctx, cr, ev.Scope, ev.PeerID, ref, "消息有点多，稍后再试。"); rerr != nil {
					a.log.Warn("send busy reply failed", "channel", cr.id, "err", rerr)
				}
			}
			return
		}
		a.log.Warn("submit session job failed", "channel", cr.id, "session", sid, "err", err)
	}
}

// releaseTrigger receives a Trigger emitted asynchronously by a quietwindow
// flush. A stopped channel or cancelled context drops the batch.
func (a *App) releaseTrigger(ctx context.Context, tr *pipeline.Trigger) {
	if tr == nil || tr.Message == nil || ctx.Err() != nil {
		return
	}
	cr := a.channelByID(tr.Message.Ev.ChannelID)
	if cr == nil {
		return
	}
	a.dispatchTrigger(ctx, cr, tr)
}

// RecordGroupMessage implements pipeline.HistorySink: untriggered group
// messages (dropped by wake) are persisted as role=context for later agent
// turns. Triggered messages never reach this sink: the agent transcript stores
// them as role=user (merged text for quietwindow batches).
func (a *App) RecordGroupMessage(ctx context.Context, m *pipeline.Message) error {
	if strings.TrimSpace(m.Ev.Text) == "" {
		return nil
	}
	a.markUserActive(ctx, m.Ev.ChannelID, m.Ev.Scope, m.Ev.PeerID, m.ReceivedAt)
	key, err := session.ParseKey(m.SessionKey)
	if err != nil {
		return err
	}
	sess, err := a.sessions.GetOrCreate(ctx, key)
	if err != nil {
		return err
	}
	ref := m.ReplyRef
	if ref == nil {
		ref = m.Ev.ReplyRef
	}
	msgID := ""
	if ref != nil {
		msgID = ref.MsgID
	}
	_, err = a.db.AppendMessage(ctx, session.Message{
		ChannelID:  m.Ev.ChannelID,
		SessionID:  sess.ID,
		Epoch:      sess.Epoch,
		Role:       "context",
		SenderID:   m.Ev.SenderID,
		SenderName: m.Ev.SenderName,
		Content:    m.Ev.Text,
		MsgID:      msgID,
	})
	if err == nil && a.memoryMgr != nil {
		a.memoryMgr.EnqueueBackfill(sess.ID)
	}
	return err
}

// Deliver implements agent.Deliverer for tool-produced outbound messages.
// SupportsButtons reports whether the channel adapter can render QQ inline
// keyboards. Unsupported channels fail approval closed.
func (a *App) interceptSeen(id string) bool {
	if id == "" || a.interceptDedup == nil {
		return false
	}
	return a.interceptDedup.Seen(id)
}

func (a *App) SupportsButtons(channelID string) bool {
	cr := a.channelByID(channelID)
	if cr == nil {
		return false
	}
	return cr.dispatcher.Capabilities().Buttons
}

func isOwner(owners []string, senderID string) bool {
	if senderID == "" {
		return false
	}
	for _, o := range owners {
		if o != "" && o == senderID {
			return true
		}
	}
	return false
}

func (a *App) Deliver(ctx context.Context, channelID string, out channel.Outbound) error {
	cr := a.channelByID(channelID)
	if cr == nil {
		return fmt.Errorf("app: unknown channel %q", channelID)
	}
	sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, err := cr.dispatcher.Send(sctx, out)
	if err == nil {
		a.markBotActive(ctx, channelID, out.Scope, out.PeerID, out.Text)
		a.publishOutbound(channelID, out)
	}
	return err
}

// streamingEnabled reports whether incremental streaming should be used for
// this turn: only C2C messages on adapters that report Streaming capability
// and channels with streaming enabled. Group chats and non-streaming adapters
// degrade to the final chunked Markdown reply.
func (a *App) streamingEnabled(cr *channelRuntime, scope channel.Scope) bool {
	if cr == nil || scope == channel.ScopeGroup || !cr.dispatcher.Capabilities().Streaming {
		return false
	}
	for _, cc := range a.cfgMgr.Current().Config().Channels {
		if cc.ID == cr.id {
			return cc.Streaming
		}
	}
	return false
}

func (a *App) requireToolReply() bool {
	return a.cfgMgr.Current().Config().Tools.QQSend.Mode == "tool"
}

func (a *App) showReasoning() bool {
	return a.cfgMgr.Current().Config().Agent.ShowReasoning
}

func (a *App) streamThrottle() time.Duration {
	ms := a.cfgMgr.Current().Config().Agent.StreamThrottleMS
	if ms <= 0 {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

func (a *App) sendText(ctx context.Context, cr *channelRuntime, scope channel.Scope, peerID string, ref *channel.ReplyRef, text string) error {
	sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out := channel.Outbound{
		Scope:   scope,
		PeerID:  peerID,
		Kind:    channel.OutKindMarkdown,
		Text:    text,
		ReplyTo: ref.Clone(),
	}
	_, err := cr.dispatcher.Send(sctx, out)
	if err == nil {
		a.markBotActive(ctx, cr.id, scope, peerID, text)
		a.publishOutbound(cr.id, out)
	}
	return err
}

func (a *App) sendStreamPart(ctx context.Context, cr *channelRuntime, scope channel.Scope, peerID string, ref *channel.ReplyRef, streamKey, text string, final bool) error {
	sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out := channel.Outbound{
		Scope:       scope,
		PeerID:      peerID,
		Kind:        channel.OutKindMarkdown,
		Text:        text,
		ReplyTo:     ref.Clone(),
		StreamKey:   streamKey,
		StreamFinal: final,
	}
	_, err := cr.dispatcher.Send(sctx, out)
	if err == nil && final {
		a.markBotActive(ctx, cr.id, scope, peerID, text)
		a.publishOutbound(cr.id, out)
	}
	return err
}

func (a *App) commandReply(ctx context.Context, req command.Request, text string) error {
	a.markUserActive(ctx, req.ChannelID, req.Scope, req.PeerID, req.ReceivedAt)
	cr := a.channelByID(req.ChannelID)
	if cr == nil {
		return fmt.Errorf("app: unknown channel %q", req.ChannelID)
	}
	return a.sendText(ctx, cr, req.Scope, req.PeerID, req.ReplyRef, text)
}

func (a *App) health(channelID string) channel.Health {
	if cr := a.channelByID(channelID); cr != nil {
		return cr.adapter.Health()
	}
	return channel.Health{State: "disconnected"}
}

func (a *App) channelStatuses() []server.ChannelStatus {
	cfg := a.cfgMgr.Current().Config()
	a.chMu.RLock()
	defer a.chMu.RUnlock()
	out := make([]server.ChannelStatus, 0, len(cfg.Channels))
	for _, cc := range cfg.Channels {
		if !cc.Enabled || cc.Kind != "qqofficial" {
			continue
		}
		bound := cc.AppID != "" && cc.AppSecret != ""
		cr := a.channelLocked(cc.ID)
		if cr == nil {
			st := server.ChannelStatus{ID: cc.ID, Bound: bound}
			if !bound {
				st.State = "unbound"
			} else {
				st.State = "disabled"
			}
			out = append(out, st)
			continue
		}
		h := cr.adapter.Health()
		out = append(out, server.ChannelStatus{
			ID:          cc.ID,
			Bound:       bound,
			State:       h.State,
			Since:       nonZeroTime(h.Since),
			LastError:   h.LastError,
			LastEventAt: nonZeroTime(h.LastEventAt),
		})
	}
	return out
}

func nonZeroTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
