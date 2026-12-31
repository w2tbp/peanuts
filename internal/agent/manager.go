package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"peanuts/internal/config"
)

// ConfigFn returns the current configuration snapshot.
type ConfigFn func() *config.Config

type cachedProvider struct {
	key      string
	provider Provider
}

// Manager builds and caches Provider instances from the live configuration.
// Provider credentials and default provider can therefore be changed from the
// admin console without restarting the process.
type Manager struct {
	cfgFn   ConfigFn
	opts    FactoryOptions
	mu      sync.Mutex
	cache   map[string]cachedProvider
	retired []Waiter
}

func NewManager(cfgFn ConfigFn, opts FactoryOptions) *Manager {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Manager{
		cfgFn: cfgFn,
		opts:  opts,
		cache: map[string]cachedProvider{},
	}
}

func configKey(cfg config.ProviderConfig) string {
	b, _ := json.Marshal(cfg)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// Current returns the provider selected by llm.default_provider, or nil if it
// cannot be constructed.
func (m *Manager) Current() Provider {
	if m == nil || m.cfgFn == nil {
		return nil
	}
	cfg := m.cfgFn()
	if cfg == nil {
		return nil
	}
	name := strings.TrimSpace(cfg.LLM.DefaultProvider)
	if name == "" {
		return nil
	}
	p, err := m.Named(name)
	if err != nil {
		m.opts.Logger.Warn("llm provider unavailable", "provider", name, "err", err)
		return nil
	}
	return p
}

// Named returns a Provider for the named configured provider.
func (m *Manager) Named(name string) (Provider, error) {
	if m == nil || m.cfgFn == nil {
		return nil, errors.New("agent: provider manager not initialized")
	}
	cfg := m.cfgFn()
	if cfg == nil {
		return nil, errors.New("agent: configuration unavailable")
	}
	pc, ok := cfg.LLM.Providers[name]
	if !ok {
		return nil, fmt.Errorf("agent: provider %q is not configured", name)
	}
	if pc.Type == "" {
		pc.Type = config.ProviderOpenAICompatible
	}
	key := pc.Type + "|" + configKey(pc)

	m.mu.Lock()
	defer m.mu.Unlock()
	if hit, ok := m.cache[name]; ok && hit.key == key {
		return hit.provider, nil
	}
	opts := m.opts
	opts.Name = name
	p, err := NewProvider(pc, opts)
	if err != nil {
		return nil, err
	}
	if old, ok := m.cache[name]; ok {
		if w, ok := old.provider.(Waiter); ok {
			m.retired = append(m.retired, w)
		}
	}
	m.cache[name] = cachedProvider{key: key, provider: p}
	return p, nil
}

// Probe verifies connectivity of a named provider.
func (m *Manager) Probe(ctx context.Context, name string) (int, error) {
	p, err := m.Named(name)
	if err != nil {
		return 0, err
	}
	if prober, ok := p.(Prober); ok {
		return prober.Probe(ctx)
	}
	models, err := p.ListModels(ctx)
	if err != nil {
		return 0, err
	}
	return len(models), nil
}

// Wait blocks until all in-flight stream goroutines of built providers exit.
func (m *Manager) Wait() {
	m.mu.Lock()
	all := make([]Waiter, 0, len(m.cache)+len(m.retired))
	for _, c := range m.cache {
		if w, ok := c.provider.(Waiter); ok {
			all = append(all, w)
		}
	}
	all = append(all, m.retired...)
	m.retired = nil
	m.mu.Unlock()
	for _, w := range all {
		w.Wait()
	}
}
