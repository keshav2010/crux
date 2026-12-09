// Package providers builds a provider adapter from a registry.Provider entity,
// fetching credentials from the secret store.
package providers

import (
	"fmt"

	"crux/internal/provider"
	"crux/internal/provider/anthropic"
	"crux/internal/provider/ollama"
	"crux/internal/provider/stub"
	"crux/internal/registry"
	"crux/internal/secrets"
)

// UserTypes are the provider types a user can add with `crux providers add`.
// The stub type is created only by `crux init`.
var UserTypes = []string{"ollama", "anthropic"}

// Remote reports whether a provider type sends data to a third party.
func Remote(typ string) bool { return typ == "anthropic" }

// NeedsKey reports whether a provider type requires an API key.
func NeedsKey(typ string) bool { return typ == "anthropic" }

// DefaultEndpoint returns the usual endpoint for a provider type, or "".
func DefaultEndpoint(typ string) string {
	switch typ {
	case "ollama":
		return ollama.DefaultEndpoint
	case "anthropic":
		return anthropic.DefaultEndpoint
	}
	return ""
}

// Builder creates provider adapters.
type Builder struct {
	Secrets secrets.Store
	// Override lets tests substitute an adapter. Returning nil falls through to the real one.
	Override func(registry.Provider) provider.Provider
}

// NewBuilder returns a Builder using s, or an in-memory store when s is nil.
func NewBuilder(s secrets.Store) *Builder {
	if s == nil {
		s = secrets.NewMemory()
	}
	return &Builder{Secrets: s}
}

// New returns the adapter for a registered provider. New provider types are added here.
func (b *Builder) New(rp registry.Provider) (provider.Provider, error) {
	if b.Override != nil {
		if p := b.Override(rp); p != nil {
			return p, nil
		}
	}
	switch rp.Type {
	case "stub":
		return stub.New(rp.Name), nil
	case "ollama":
		return ollama.New(rp.Name, rp.Endpoint), nil
	case "anthropic":
		key, err := b.Secrets.Get(secrets.ProviderKey(rp.Name))
		if err != nil {
			return nil, fmt.Errorf("%w: no API key stored for provider %q", provider.ErrAuth, rp.Name)
		}
		return anthropic.New(rp.Name, rp.Endpoint, key), nil
	default:
		return nil, fmt.Errorf("unsupported provider type %q", rp.Type)
	}
}
