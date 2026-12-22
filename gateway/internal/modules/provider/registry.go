package provider

import (
	"fmt"
	"sort"
	"sync"

	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
)

// Registry is a concurrency-safe, in-memory collection of named providers.
// Registering a provider under an existing name is rejected so an already
// resolved instance is never replaced. It implements
// contractinference.ProviderResolver for future multi-provider routing without
// changing the existing TokenHub integration.
type Registry struct {
	mu        sync.RWMutex
	providers map[string]contractprovider.Provider
}

var _ contractinference.ProviderResolver = (*Registry)(nil)

// NewRegistry returns an empty Registry ready for concurrent use.
func NewRegistry() *Registry {
	return &Registry{providers: make(map[string]contractprovider.Provider)}
}

// Register adds p under name. An empty name, a nil provider, or a duplicate
// name returns an explicit error and leaves the registry unchanged; a duplicate
// never overwrites the existing instance.
func (r *Registry) Register(name string, p contractprovider.Provider) error {
	if name == "" {
		return fmt.Errorf("provider name must not be empty")
	}
	if p == nil {
		return fmt.Errorf("provider %q must not be nil", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.providers == nil {
		r.providers = make(map[string]contractprovider.Provider)
	}
	if _, exists := r.providers[name]; exists {
		return fmt.Errorf("provider %q already registered", name)
	}
	r.providers[name] = p
	return nil
}

// Resolve implements contractinference.ProviderResolver. ok=false means no
// provider is registered under name.
func (r *Registry) Resolve(name string) (contractprovider.Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[name]
	return p, ok
}

// Names returns a sorted snapshot of the currently registered provider names.
// Mutating the returned slice does not affect the registry.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.providers))
	for name := range r.providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
