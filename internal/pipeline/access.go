package pipeline

import (
	"context"
	"fmt"

	"peanuts/internal/channel"
)

const (
	AccessOpen     = "open"
	AccessAllow    = "allowlist"
	AccessDisabled = "disabled"
)

// AccessConfig mirrors channel access settings; empty mode defaults to
// allowlist. Deny lists always take precedence over the mode.
type AccessConfig struct {
	C2CMode    string
	C2CAllow   []string
	C2CDeny    []string
	GroupMode  string
	GroupAllow []string
	GroupDeny  []string
}

type accessPolicy struct {
	mode  string
	allow map[string]bool
	deny  map[string]bool
}

// Access enforces allowlist/blacklist rules. Rejected events are silently
// dropped before any history write, attachment download, timer or reply.
type Access struct {
	c2c   accessPolicy
	group accessPolicy
}

func NewAccess(cfg AccessConfig) (*Access, error) {
	c2c, err := newAccessPolicy("c2c", cfg.C2CMode, cfg.C2CAllow, cfg.C2CDeny)
	if err != nil {
		return nil, err
	}
	group, err := newAccessPolicy("group", cfg.GroupMode, cfg.GroupAllow, cfg.GroupDeny)
	if err != nil {
		return nil, err
	}
	return &Access{c2c: c2c, group: group}, nil
}

func newAccessPolicy(scope, mode string, allow, deny []string) (accessPolicy, error) {
	if mode == "" {
		mode = AccessAllow
	}
	switch mode {
	case AccessOpen, AccessAllow, AccessDisabled:
	default:
		return accessPolicy{}, fmt.Errorf("pipeline: invalid %s access mode %q", scope, mode)
	}
	return accessPolicy{
		mode:  mode,
		allow: toSet(allow),
		deny:  toSet(deny),
	}, nil
}

func toSet(items []string) map[string]bool {
	if len(items) == 0 {
		return nil
	}
	set := make(map[string]bool, len(items))
	for _, it := range items {
		if it != "" {
			set[it] = true
		}
	}
	return set
}

func (a *Access) Name() string { return "access" }

func (a *Access) Handle(ctx context.Context, m *Message, next Next) error {
	var p accessPolicy
	switch m.Ev.Scope {
	case channel.ScopeC2C:
		p = a.c2c
	case channel.ScopeGroup:
		p = a.group
	default:
		m.Allowed = false
		m.SilentDrop = true
		return nil
	}
	subject := m.Ev.PeerID
	if p.deny[subject] {
		m.Allowed = false
		m.SilentDrop = true
		return nil
	}
	allowed := false
	switch p.mode {
	case AccessOpen:
		allowed = true
	case AccessAllow:
		allowed = p.allow[subject]
	}
	if !allowed {
		m.Allowed = false
		m.SilentDrop = true
		return nil
	}
	m.Allowed = true
	m.AccessMode = p.mode
	return next(ctx, m)
}
