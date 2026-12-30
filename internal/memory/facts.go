package memory

import (
	"context"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"peanuts/internal/channel"
)

// AddFact stores a durable fact/note for one conversation peer. Attribution
// is mandatory and the memory feature must be enabled.
func (s *Service) AddFact(ctx context.Context, f Fact) (int64, error) {
	if s == nil || !s.Enabled() {
		return 0, ErrDisabled
	}
	if s.facts == nil {
		return 0, ErrUnavailable
	}
	if !validAttribution(f.ChannelID, f.Scope, f.PeerID) {
		return 0, fmt.Errorf("%w: attribution required", ErrInvalid)
	}
	f.Statement = strings.TrimSpace(f.Statement)
	if f.Statement == "" {
		return 0, fmt.Errorf("%w: statement is required", ErrInvalid)
	}
	if utf8.RuneCountInString(f.Statement) > MaxFactStatementRunes {
		return 0, fmt.Errorf("%w: statement exceeds %d runes", ErrInvalid, MaxFactStatementRunes)
	}
	fields := []struct {
		name string
		val  *string
	}{
		{"subject", &f.Subject},
		{"predicate", &f.Predicate},
		{"object", &f.Object},
	}
	for _, field := range fields {
		*field.val = strings.TrimSpace(*field.val)
		if utf8.RuneCountInString(*field.val) > MaxFactFieldRunes {
			return 0, fmt.Errorf("%w: %s exceeds %d runes", ErrInvalid, field.name, MaxFactFieldRunes)
		}
	}
	if f.Status == "" {
		f.Status = StatusActive
	}
	switch f.Status {
	case StatusActive, StatusArchived, StatusForgotten:
	default:
		return 0, fmt.Errorf("%w: invalid status %q", ErrInvalid, f.Status)
	}
	f.Confidence = clampFactScore(f.Confidence, DefaultFactConfidence)
	f.Importance = clampFactScore(f.Importance, DefaultFactImportance)
	if f.CreatedAt.IsZero() {
		f.CreatedAt = s.now()
	}
	if f.UpdatedAt.IsZero() {
		f.UpdatedAt = f.CreatedAt
	}
	return s.facts.InsertFact(ctx, f)
}

func clampFactScore(v, def float64) float64 {
	if v <= 0 || math.IsNaN(v) {
		return def
	}
	if v > 1 {
		return 1
	}
	return v
}

// SearchFacts finds active facts/notes for one peer matching the query terms.
func (s *Service) SearchFacts(ctx context.Context, q Query) ([]Fact, error) {
	if s == nil || !s.Enabled() {
		return nil, ErrDisabled
	}
	if s.facts == nil {
		return nil, ErrUnavailable
	}
	if !validAttribution(q.ChannelID, q.Scope, q.PeerID) {
		return nil, fmt.Errorf("%w: attribution required", ErrInvalid)
	}
	terms := ExtractTerms(q.Text)
	if len(terms) == 0 {
		return nil, nil
	}
	topK := q.TopK
	if topK <= 0 {
		topK = s.topK
	}
	if topK <= 0 {
		topK = DefaultTopK
	}
	if topK > MaxTopK {
		topK = MaxTopK
	}
	return s.facts.SearchFacts(ctx, FactQuery{
		ChannelID: q.ChannelID,
		Scope:     q.Scope,
		PeerID:    q.PeerID,
		Terms:     terms,
		Limit:     topK,
	})
}

// Forget applies one of the three forget modes to a peer's memory. It works
// even when memory is disabled so users can always erase stored data.
func (s *Service) Forget(ctx context.Context, channelID string, scope channel.Scope, peerID string, mode ForgetMode) (ForgetResult, error) {
	if s == nil || s.forget == nil {
		return ForgetResult{}, ErrUnavailable
	}
	peerID = strings.TrimSpace(peerID)
	if peerID == "" {
		return ForgetResult{}, fmt.Errorf("%w: peer id is required", ErrInvalid)
	}
	mode = ForgetMode(strings.ToLower(strings.TrimSpace(string(mode))))
	if mode == "" {
		mode = ForgetBreak
	}
	switch mode {
	case ForgetBreak, ForgetArchive, ForgetDelete:
	default:
		return ForgetResult{}, fmt.Errorf("%w: mode must be break, archive or delete", ErrInvalid)
	}
	return s.forget.ForgetPeer(ctx, strings.TrimSpace(channelID), scope, peerID, mode)
}
