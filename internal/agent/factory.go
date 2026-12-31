package agent

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"peanuts/internal/config"
)

// FactoryOptions carries shared dependencies when constructing a Provider.
type FactoryOptions struct {
	Name       string // configured provider name, e.g. deepseek
	HTTPClient *http.Client
	RetryBase  time.Duration
	Logger     *slog.Logger
}

// ProviderFactory builds a Provider for a given provider type. New platform
// integrations register one factory instead of modifying callers.
type ProviderFactory func(cfg config.ProviderConfig, opts FactoryOptions) (Provider, error)

var (
	factoryMu sync.RWMutex
	factories = map[string]ProviderFactory{}
)

// RegisterProviderFactory registers (or replaces) a provider type factory.
func RegisterProviderFactory(providerType string, fn ProviderFactory) {
	factoryMu.Lock()
	defer factoryMu.Unlock()
	factories[providerType] = fn
}

// NewProvider constructs the Provider implementation selected by cfg.Type.
func NewProvider(cfg config.ProviderConfig, opts FactoryOptions) (Provider, error) {
	factoryMu.RLock()
	fn, ok := factories[cfg.Type]
	factoryMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("agent: unsupported provider type %q", cfg.Type)
	}
	return fn(cfg, opts)
}

func init() {
	RegisterProviderFactory(config.ProviderOpenAICompatible, func(cfg config.ProviderConfig, opts FactoryOptions) (Provider, error) {
		if cfg.EffectiveBaseURL() == "" {
			return nil, fmt.Errorf("agent: %s requires base_url", cfg.Type)
		}
		return NewOpenAI(OpenAIConfig{
			Name:       opts.Name,
			BaseURL:    cfg.EffectiveBaseURL(),
			APIKey:     cfg.APIKey,
			Models:     cfg.Models,
			HTTPClient: opts.HTTPClient,
			RetryBase:  opts.RetryBase,
			Logger:     opts.Logger,
		}), nil
	})

	RegisterProviderFactory(config.ProviderAnthropicCompatible, func(cfg config.ProviderConfig, opts FactoryOptions) (Provider, error) {
		if cfg.EffectiveBaseURL() == "" {
			return nil, fmt.Errorf("agent: %s requires base_url", cfg.Type)
		}
		return NewAnthropic(AnthropicConfig{
			Name:       opts.Name,
			BaseURL:    cfg.EffectiveBaseURL(),
			APIKey:     cfg.APIKey,
			Models:     cfg.Models,
			HTTPClient: opts.HTTPClient,
			RetryBase:  opts.RetryBase,
			Logger:     opts.Logger,
		}), nil
	})
}

// Prober is implemented by providers that can report connectivity and model
// availability for configuration checks and the admin console.
type Prober interface {
	Probe(ctx context.Context) (int, error)
}

// Waiter is implemented by providers that spawn background stream goroutines.
type Waiter interface {
	Wait()
}
