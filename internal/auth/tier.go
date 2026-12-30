// Package auth defines sender trust tiers shared by pipeline, commands and tools.
package auth

// Tier is the sender trust level; higher values are more trusted.
type Tier int

const (
	TierStranger Tier = iota // allowed in open mode only; chat only, no tools
	TierMember               // explicitly allowlisted peer
	TierAdmin                // group admin (reserved for P1 group role events)
	TierOwner                // bot owner from channel owners list
)

func (t Tier) String() string {
	switch t {
	case TierOwner:
		return "owner"
	case TierAdmin:
		return "admin"
	case TierMember:
		return "member"
	default:
		return "stranger"
	}
}

// AtLeast reports whether t is at least as trusted as min.
func (t Tier) AtLeast(min Tier) bool { return t >= min }
