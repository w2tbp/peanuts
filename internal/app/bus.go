package app

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/kernel"
	"peanuts/internal/usage"
)

const busPreviewRunes = 80

type messageSummary struct {
	Direction  string    `json:"direction"`
	ChannelID  string    `json:"channel_id"`
	Scope      string    `json:"scope,omitempty"`
	PeerID     string    `json:"peer_id,omitempty"`
	SessionID  string    `json:"session_id,omitempty"`
	SessionKey string    `json:"session_key,omitempty"`
	SenderID   string    `json:"sender_id,omitempty"`
	SenderName string    `json:"sender_name,omitempty"`
	Kind       string    `json:"kind,omitempty"`
	Preview    string    `json:"preview,omitempty"`
	Length     int       `json:"length"`
	Triggered  bool      `json:"triggered,omitempty"`
	Time       time.Time `json:"time"`
}

type usageSummary struct {
	SessionID    string    `json:"session_id,omitempty"`
	ChannelID    string    `json:"channel_id,omitempty"`
	Provider     string    `json:"provider,omitempty"`
	Model        string    `json:"model,omitempty"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	CachedTokens int       `json:"cached_tokens"`
	DurationMS   int       `json:"duration_ms"`
	IsError      bool      `json:"is_error"`
	Time         time.Time `json:"time"`
}

func summarizeText(text string, limit int) (preview string, length int) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", 0
	}
	runes := []rune(text)
	if limit > 0 && len(runes) > limit {
		return string(runes[:limit]) + "…", len(runes)
	}
	return text, len(runes)
}

func (a *App) publishBus(topic string, ev kernel.Event) {
	if a == nil || a.bus == nil {
		return
	}
	ev.Topic = topic
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := a.bus.Publish(ctx, ev); err != nil && a.log != nil {
		a.log.Debug("bus publish skipped", "topic", topic, "err", err)
	}
}

func (a *App) publishInbound(ev channel.Event, sessionKey, text string, triggered bool) {
	preview, length := summarizeText(text, busPreviewRunes)
	at := ev.ReceivedAt
	if at.IsZero() {
		at = time.Now()
	}
	a.publishBus(kernel.TopicMessageInbound, kernel.Event{
		ChannelID: ev.ChannelID,
		Payload: messageSummary{
			Direction:  "inbound",
			ChannelID:  ev.ChannelID,
			Scope:      string(ev.Scope),
			PeerID:     ev.PeerID,
			SessionKey: sessionKey,
			SenderID:   ev.SenderID,
			SenderName: ev.SenderName,
			Kind:       string(ev.Kind),
			Preview:    preview,
			Length:     length,
			Triggered:  triggered,
			Time:       at,
		},
		Time: at,
	})
}

func (a *App) publishOutbound(channelID string, out channel.Outbound) {
	preview, length := summarizeText(out.Text, busPreviewRunes)
	now := time.Now()
	a.publishBus(kernel.TopicMessageOutbound, kernel.Event{
		ChannelID: channelID,
		Payload: messageSummary{
			Direction: "outbound",
			ChannelID: channelID,
			Scope:     string(out.Scope),
			PeerID:    out.PeerID,
			Kind:      string(out.Kind),
			Preview:   preview,
			Length:    length,
			Time:      now,
		},
		Time: now,
	})
}

func (a *App) publishSessionEvent(channelID, sessionID, action string) {
	now := time.Now()
	a.publishBus(kernel.TopicSession, kernel.Event{
		ChannelID: channelID,
		SessionID: sessionID,
		Time:      now,
		Payload: map[string]any{
			"action":     action,
			"session_id": sessionID,
			"channel_id": channelID,
			"time":       now,
		},
	})
}

// busUsageStore persists usage first, then publishes a non-blocking summary
// event so the admin SSE stream can update live usage without polling.
type busUsageStore struct {
	inner usage.Store
	bus   kernel.Bus
	log   *slog.Logger
}

func (s *busUsageStore) RecordUsage(ctx context.Context, r usage.Record) error {
	if err := s.inner.RecordUsage(ctx, r); err != nil {
		return err
	}
	if s.bus == nil {
		return nil
	}
	at := r.CreatedAt
	if at.IsZero() {
		at = time.Now()
	}
	err := s.bus.Publish(ctx, kernel.Event{
		Topic:     kernel.TopicUsage,
		ChannelID: r.ChannelID,
		SessionID: r.SessionID,
		Time:      at,
		Payload: usageSummary{
			SessionID:    r.SessionID,
			ChannelID:    r.ChannelID,
			Provider:     r.Provider,
			Model:        r.Model,
			InputTokens:  r.InputTokens,
			OutputTokens: r.OutputTokens,
			CachedTokens: r.CachedTokens,
			DurationMS:   r.DurationMS,
			IsError:      r.IsError,
			Time:         at,
		},
	})
	if err != nil && s.log != nil {
		s.log.Debug("usage event publish skipped", "err", err)
	}
	return nil
}
