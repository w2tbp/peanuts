package pipeline

import (
	"context"

	"peanuts/internal/auth"
)

// TierOptions lists trusted sender openids. Owners live in channel config;
// admins is reserved for group role events (P1).
type TierOptions struct {
	Owners []string
	Admins []string
}

// Tier resolves the sender trust tier: owner > admin > member (allowlisted
// peer) > stranger (e.g. open-mode users, or anything unrecognized).
type Tier struct {
	owners map[string]bool
	admins map[string]bool
}

func NewTier(opts TierOptions) *Tier {
	return &Tier{owners: toSet(opts.Owners), admins: toSet(opts.Admins)}
}

func (t *Tier) Name() string { return "tier" }

func (t *Tier) Handle(ctx context.Context, m *Message, next Next) error {
	sender := m.Ev.SenderID
	switch {
	case t.owners[sender]:
		m.SenderTier = auth.TierOwner
	case t.admins[sender]:
		m.SenderTier = auth.TierAdmin
	case m.Allowed && m.AccessMode == AccessAllow:
		m.SenderTier = auth.TierMember
	default:
		m.SenderTier = auth.TierStranger
	}
	return next(ctx, m)
}
