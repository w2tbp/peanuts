// Package tool defines in-session tools (LLM function calling) and their
// tier/scope-gated registry.
package tool

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"

	"peanuts/internal/auth"
	"peanuts/internal/channel"
)

var (
	ErrNotFound   = errors.New("tool: not found")
	ErrPermission = errors.New("tool: permission denied")
)

// Call is the execution context handed to a Tool.
type Call struct {
	SessionID string
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	SenderID  string
	Tier      auth.Tier
	// MsgIdx is the inbound message's quote index (REFIDX_...) for tools that
	// quote the current message; empty when the platform provides none.
	MsgIdx string
	// MsgID is the inbound trigger message's platform message ID (for QQ group
	// events d.id), used by tools such as group_admin recall current.
	MsgID string
	Args  json.RawMessage
}

// Mutation describes a side effect the runtime may need to record.
type Mutation struct {
	Kind  string
	Value string
}

// Result is what a tool returns to the runtime; Deliver carries outbound
// messages the tool wants sent (e.g. qq_send).
type Result struct {
	Text      string
	IsError   bool
	Deliver   []channel.Outbound
	Mutations []Mutation
}

// Tool is a callable capability exposed to the model.
type Tool interface {
	Name() string
	Description() string
	Schema() json.RawMessage
	MinTier() auth.Tier
	Scopes() []string // "c2c" | "group" | "both"
	Execute(ctx context.Context, call Call) (Result, error)
}

// Registry stores tools and enforces tier/scope visibility.
type Registry interface {
	Register(t Tool)
	ForTier(tier auth.Tier, scope channel.Scope) []Tool
	Execute(ctx context.Context, name string, call Call) (Result, error)
}

// MemoryRegistry is the in-process Registry implementation.
type MemoryRegistry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

func NewRegistry() *MemoryRegistry {
	return &MemoryRegistry{tools: make(map[string]Tool)}
}

func (r *MemoryRegistry) Register(t Tool) {
	if t == nil || t.Name() == "" {
		return
	}
	r.mu.Lock()
	r.tools[t.Name()] = t
	r.mu.Unlock()
}

// Unregister removes a tool by name; unknown names are ignored.
func (r *MemoryRegistry) Unregister(name string) {
	r.mu.Lock()
	delete(r.tools, name)
	r.mu.Unlock()
}

// All returns every registered tool sorted by name.
func (r *MemoryRegistry) All() []Tool {
	r.mu.RLock()
	out := make([]Tool, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, t)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// ForTier returns the tools visible to tier in scope, sorted by name.
func (r *MemoryRegistry) ForTier(tier auth.Tier, scope channel.Scope) []Tool {
	r.mu.RLock()
	out := make([]Tool, 0, len(r.tools))
	for _, t := range r.tools {
		if tier < t.MinTier() {
			continue
		}
		if !scopeAllowed(t.Scopes(), scope) {
			continue
		}
		out = append(out, t)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Execute runs a tool after re-checking tier and scope against call.
func (r *MemoryRegistry) Execute(ctx context.Context, name string, call Call) (Result, error) {
	r.mu.RLock()
	t := r.tools[name]
	r.mu.RUnlock()
	if t == nil {
		return Result{}, ErrNotFound
	}
	if call.Tier < t.MinTier() || !scopeAllowed(t.Scopes(), call.Scope) {
		return Result{}, ErrPermission
	}
	return t.Execute(ctx, call)
}

func scopeAllowed(scopes []string, scope channel.Scope) bool {
	if len(scopes) == 0 {
		return true
	}
	for _, s := range scopes {
		if s == "both" || s == string(scope) {
			return true
		}
	}
	return false
}
