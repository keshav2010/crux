// Package fact defines the Knowledge fact entity: one thing Crux has learned about the user,
// scoped to an agent. Everything learned is viewable, editable and deletable by the user.
package fact

import "time"

// Fact is a single self-contained statement, for example "The user is allergic to peanuts".
type Fact struct {
	ID string `json:"id"`
	// Scope is "agent:<agent id>". A shared user profile scope is reserved but not built.
	Scope   string `json:"scope"`
	AgentID string `json:"agent_id"`
	Content string `json:"content"`
	// SourceMessageID is the message the fact was learned from; empty when added by hand.
	SourceMessageID string `json:"source_message_id,omitempty"`
	// Confidence is 0..1. Facts added by the user are 1.
	Confidence  float64   `json:"confidence"`
	Source      string    `json:"source"` // "learned" or "user"
	Vector      []float32 `json:"-"`
	VectorModel string    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Sources of a fact.
const (
	SourceLearned = "learned"
	SourceUser    = "user"
)

// ScopeOf returns the scope string for an agent.
func ScopeOf(agentID string) string { return "agent:" + agentID }
