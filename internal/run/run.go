// Package run defines the Run entity: one unit of work given to one agent
// (see docs/decisions/0004-runs-and-delegation.md).
package run

import "time"

// Status is where a Run is in its life.
type Status string

const (
	// AwaitingApproval is a delegated Run the user has not yet allowed. It does not run and does
	// not hold its agent's slot.
	AwaitingApproval Status = "awaiting_approval"
	Queued           Status = "queued"    // waiting for its agent to finish earlier Runs
	Running          Status = "running"   // the agent is working on it
	Waiting          Status = "waiting"   // started, and blocked on child Runs
	Done             Status = "done"      // finished with a reply
	Failed           Status = "failed"    // could not be completed; Error says why
	Cancelled        Status = "cancelled" // stopped by the user, or because its parent stopped
)

// Active reports whether the Run has not finished.
func (s Status) Active() bool {
	switch s {
	case AwaitingApproval, Queued, Running, Waiting:
		return true
	}
	return false
}

// Valid reports whether s is a known status.
func (s Status) Valid() bool { return s.Active() || s == Done || s == Failed || s == Cancelled }

// RequesterUser is the Requester of a Run that a person started. An agent's Run is requested
// as "agent:<id>".
const RequesterUser = "user"

// Run is one task given to one agent.
type Run struct {
	ID      string `json:"id"`
	AgentID string `json:"agent_id"`
	// Requester is RequesterUser, or "agent:<id>" for a delegated Run.
	Requester string `json:"requester"`
	// ParentRunID is the Run that is waiting on this one; empty for a Run a person started.
	ParentRunID string `json:"parent_run_id,omitempty"`
	// Depth is how many delegations deep this Run is; 0 for a Run a person started.
	Depth int `json:"depth"`

	// Task is a short preview of what was asked, for lists and the graph.
	Task string `json:"task,omitempty"`

	InputMessageID  string `json:"input_message_id,omitempty"`
	OutputMessageID string `json:"output_message_id,omitempty"`

	Status Status `json:"status"`
	// Error says why a Run is failed or cancelled.
	Error string `json:"error,omitempty"`

	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// Filter selects Runs. Zero fields match everything.
type Filter struct {
	AgentID     string
	Statuses    []Status
	Requester   string
	ParentRunID string
	// Limit caps the result (newest first); 0 means a default of 200.
	Limit int
}
