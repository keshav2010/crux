// Package conversation defines the Message entity (see docs/ENTITIES.md).
// A message is a single string. Threading is internal to the engine
// (see docs/CONVERSATIONS.md); in M0 each agent has one linear stream.
package conversation

import "time"

// Role of a message. A notice is a system notice (for example "unable to serve")
// and is never sent to a model.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleNotice    Role = "notice"
)

// Status of a message. Incomplete means a stream was cut short.
type Status string

const (
	StatusComplete   Status = "complete"
	StatusIncomplete Status = "incomplete"
)

// Message is stored provider-neutral and exactly as written or produced.
type Message struct {
	ID      string `json:"id"`
	AgentID string `json:"agent_id"`
	Role    Role   `json:"role"`
	Content string `json:"content"`
	// TargetAgentID is set on user messages: the agent the message was routed to.
	TargetAgentID string `json:"target_agent_id,omitempty"`
	// Mentions are the agent IDs referenced inside a user message.
	Mentions []string `json:"mentions,omitempty"`
	// Model is set on assistant messages: the model that actually answered.
	Model  string `json:"model,omitempty"`
	Status Status `json:"status"`
	// Source says who wrote a user message: empty for the user, "agent:<id>" for a task another
	// agent delegated. RunID is the Run the message belongs to, if any.
	Source    string    `json:"source,omitempty"`
	RunID     string    `json:"run_id,omitempty"`
	ThreadID  string    `json:"thread_id"`
	ParentID  string    `json:"parent_id,omitempty"` // the previous message in the same thread
	CreatedAt time.Time `json:"created_at"`
	// Seq is the message's position in the agent's append-only log. The store sets it when
	// reading; it is not part of the API.
	Seq int64 `json:"-"`
}
