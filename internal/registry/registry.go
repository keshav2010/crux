// Package registry defines the Provider and Model entities (see docs/ENTITIES.md).
// Models are a shared registry; no model belongs to an agent.
package registry

import (
	"regexp"
	"time"
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// ValidName reports whether s can be used as a provider name.
func ValidName(s string) bool { return nameRe.MatchString(s) }

// Provider is a connection to a source of models, for example Ollama or Anthropic.
type Provider struct {
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	Endpoint  string    `json:"endpoint,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Model is a registry entry. ID is "<provider>/<name>".
type Model struct {
	ID            string    `json:"id"`
	Provider      string    `json:"provider"`
	Name          string    `json:"name"`
	ContextWindow int       `json:"context_window"`
	Vision        bool      `json:"vision"`
	Tools         bool      `json:"tools"`
	CreatedAt     time.Time `json:"created_at"`
}

// ModelID builds the registry ID for a provider and model name.
func ModelID(provider, name string) string { return provider + "/" + name }
