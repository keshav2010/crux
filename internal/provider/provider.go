// Package provider defines the interface every model provider adapter implements.
// All provider-specific formatting and quirks live in adapters, never elsewhere.
package provider

import (
	"context"
	"encoding/json"
	"errors"
)

// ErrModelNotFound is returned (wrapped) when the provider does not have the requested model.
var ErrModelNotFound = errors.New("model not found")

var (
	// ErrTransient marks an error worth retrying: the provider is unreachable, overloaded or
	// rate limited. Auth failures and bad requests are not transient.
	ErrTransient = errors.New("temporary provider failure")
	// ErrAuth means the provider rejected the credentials.
	ErrAuth = errors.New("provider rejected the credentials")
)

// IsTransient reports whether err is a temporary failure.
func IsTransient(err error) bool { return errors.Is(err, ErrTransient) }

// ModelChecker is implemented by providers that can probe one specific model cheaply,
// without generating text. It is used to detect recovery after an outage.
type ModelChecker interface {
	CheckModel(ctx context.Context, model string) error
}

// Progress reports a model download.
type Progress struct {
	Status    string `json:"status"`
	Completed int64  `json:"completed,omitempty"`
	Total     int64  `json:"total,omitempty"`
}

// Checker is implemented by providers that can report whether they are reachable.
type Checker interface {
	Check(ctx context.Context) error
}

// InstalledModel is a model a provider already has on disk.
type InstalledModel struct {
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// Lister is implemented by providers that can list the models they already host, so a user can
// register models that were installed outside Crux.
type Lister interface {
	ListInstalled(ctx context.Context) ([]InstalledModel, error)
}

// Manager is implemented by providers that host models locally and can install them.
type Manager interface {
	// Pull downloads a model, calling progress as it goes.
	Pull(ctx context.Context, model string, progress func(Progress)) error
	// Describe returns the capabilities of an installed model.
	Describe(ctx context.Context, model string) (Capabilities, error)
	// Remove deletes the model from the provider's own storage.
	Remove(ctx context.Context, model string) error
}

// Role of a message sent to a model.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	// RoleTool is the result of a tool call, sent back so the model can carry on.
	RoleTool Role = "tool"
)

// ToolDef describes a tool the model may call. Parameters is a JSON Schema object.
type ToolDef struct {
	Name        string
	Description string
	Parameters  map[string]any
}

// ToolCall is the model asking for a tool to be run. Arguments is a JSON object.
type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage
}

// Message is one turn of context in provider-neutral form.
type Message struct {
	Role    Role
	Content string
	// ToolCalls are the calls an assistant message made (Content may be empty).
	ToolCalls []ToolCall
	// ToolCallID and ToolName identify, on a RoleTool message, the call it answers.
	ToolCallID string
	ToolName   string
}

// Request is what the context engine hands to a provider.
type Request struct {
	Model    string
	System   string
	Messages []Message
	// CacheSystem hints that System is stable across calls, so a provider that supports
	// prompt caching (Claude) may cache it. Other providers ignore it.
	CacheSystem bool
	// Tools the model may call. Only set for a model whose Capabilities report Tools.
	Tools []ToolDef
}

// Embedder is implemented by providers that can turn text into vectors.
type Embedder interface {
	Embed(ctx context.Context, model string, input []string) ([][]float32, error)
}

// Capabilities describe what a model can do.
type Capabilities struct {
	ContextWindow int
	Vision        bool
	Tools         bool
}

// Event is one item of a streamed response. A closed channel means the stream ended;
// an Event with Err set is the last item and means it ended abnormally.
type Event struct {
	Token string
	// ToolCall is set when the model asks for a tool to be run; the reply then ends and the
	// caller answers with a RoleTool message.
	ToolCall *ToolCall
	Err      error
}

// Provider is implemented by each adapter (stub, ollama, anthropic).
type Provider interface {
	Name() string
	Capabilities(model string) Capabilities
	CountTokens(ctx context.Context, model string, req Request) (int, error)
	// Stream starts a streamed completion. The returned channel is closed when done.
	// Implementations must stop and close the channel when ctx is cancelled.
	Stream(ctx context.Context, req Request) (<-chan Event, error)
}
