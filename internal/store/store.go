// Package store defines the persistence interface. SQLite is the default
// implementation (internal/store/sqlite); others must be swappable without touching callers.
package store

import (
	"context"
	"errors"
	"time"

	"crux/internal/agent"
	"crux/internal/conversation"
	"crux/internal/fact"
	"crux/internal/registry"
	"crux/internal/run"
)

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
)

// AgentRecord is an agent together with its binding.
type AgentRecord struct {
	Agent   agent.Agent
	Binding agent.Binding
}

// Store persists all Crux entities.
type Store interface {
	Close() error

	UpsertProvider(ctx context.Context, p registry.Provider) error
	GetProvider(ctx context.Context, name string) (registry.Provider, error)
	ListProviders(ctx context.Context) ([]registry.Provider, error)
	// DeleteProvider fails with ErrExists while models of that provider are registered.
	DeleteProvider(ctx context.Context, name string) error

	UpsertModel(ctx context.Context, m registry.Model) error
	GetModel(ctx context.Context, id string) (registry.Model, error)
	ListModels(ctx context.Context) ([]registry.Model, error)
	// DeleteModel removes a registry entry. Bindings that name it are left as they are;
	// those agents become unavailable (their state is derived).
	DeleteModel(ctx context.Context, id string) error

	// SetBindingModel points an agent's binding at another model.
	SetBindingModel(ctx context.Context, agentID, model string) error
	// SetBinding replaces an agent's whole binding (model, fallbacks and policies).
	SetBinding(ctx context.Context, b agent.Binding) error
	// DeleteAgent removes a non-default agent with its binding and messages.
	DeleteAgent(ctx context.Context, id string) error
	SetPersona(ctx context.Context, agentID, persona string) error
	// SetDelegation replaces an agent's delegation settings.
	SetDelegation(ctx context.Context, agentID string, d agent.Delegation) error

	// CreateAgent stores an agent and its binding atomically.
	// It returns ErrExists if the name is taken or a default agent already exists.
	CreateAgent(ctx context.Context, a agent.Agent, b agent.Binding) error
	// GetAgent finds an agent by name or ID.
	GetAgent(ctx context.Context, ref string) (agent.Agent, agent.Binding, error)
	DefaultAgent(ctx context.Context) (agent.Agent, agent.Binding, error)
	ListAgents(ctx context.Context) ([]AgentRecord, error)

	// Threads (internal to the engine; see docs/CONVERSATIONS.md).
	CreateThread(ctx context.Context, t conversation.Thread) error
	GetThread(ctx context.Context, id string) (conversation.Thread, error)
	// ListThreads returns an agent's most recently active threads, newest first.
	ListThreads(ctx context.Context, agentID string, limit int) ([]conversation.Thread, error)
	// TouchThread stores a new vector, sets the last activity time and adds one message to the count.
	TouchThread(ctx context.Context, id string, vector []float32, vectorModel string, at time.Time) error
	SetThreadSummary(ctx context.Context, id, summary string, uptoSeq int64) error
	// ThreadMessages returns a thread's messages with Seq greater than afterSeq, oldest first,
	// without notices.
	ThreadMessages(ctx context.Context, threadID string, afterSeq int64) ([]conversation.Message, error)
	// LastThreadMessage returns the newest message of a thread, or ErrNotFound.
	LastThreadMessage(ctx context.Context, threadID string) (conversation.Message, error)
	AppendAttach(ctx context.Context, d conversation.AttachDecision) error
	ListAttach(ctx context.Context, agentID string, limit int) ([]conversation.AttachDecision, error)

	// SaveContext keeps what a turn sent to the model, keyed by the turn's user message, and
	// drops the agent's oldest snapshots beyond a fixed number.
	SaveContext(ctx context.Context, c conversation.ContextSnapshot) error
	// GetContext returns the snapshot of the turn that started with the user message, or ErrNotFound.
	GetContext(ctx context.Context, messageID string) (conversation.ContextSnapshot, error)

	// SaveRun inserts a Run or replaces it, and drops the agent's oldest finished Runs beyond a
	// fixed number.
	SaveRun(ctx context.Context, r run.Run) error
	GetRun(ctx context.Context, id string) (run.Run, error)
	// ListRuns returns Runs matching the filter, newest first.
	ListRuns(ctx context.Context, f run.Filter) ([]run.Run, error)

	// Knowledge facts, scoped to an agent.
	UpsertFact(ctx context.Context, f fact.Fact) error
	GetFact(ctx context.Context, id string) (fact.Fact, error)
	// ListFacts returns an agent's facts, newest first.
	ListFacts(ctx context.Context, agentID string) ([]fact.Fact, error)
	DeleteFact(ctx context.Context, id string) error

	// Settings are small key/value pairs such as the embedding model.
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error

	AppendMessage(ctx context.Context, m conversation.Message) error
	// RecentMessages returns up to n of the agent's latest messages, oldest first.
	// Notices are included only when includeNotices is true.
	RecentMessages(ctx context.Context, agentID string, n int, includeNotices bool) ([]conversation.Message, error)
}
