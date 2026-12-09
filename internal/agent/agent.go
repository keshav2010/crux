// Package agent defines the Agent and Binding entities (see docs/ENTITIES.md)
// and the parsing of @agent: mentions (see docs/CLI.md).
package agent

import (
	"regexp"
	"time"
)

// Delegation says whether an agent may hand work to other agents (see
// docs/decisions/0004-runs-and-delegation.md). It is off for a new agent.
type Delegation struct {
	Enabled bool `json:"enabled"`
	// Allow lists the agents (by ID) it may delegate to without asking the user. A request for
	// any other agent waits for the user's approval.
	Allow []string `json:"allow"`
}

// Allows reports whether the agent may delegate to targetID without approval.
func (d Delegation) Allows(targetID string) bool {
	if !d.Enabled {
		return false
	}
	for _, id := range d.Allow {
		if id == targetID {
			return true
		}
	}
	return false
}

// Agent is a persistent identity. It always has a model through its Binding.
type Agent struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Persona    string     `json:"persona"`
	IsDefault  bool       `json:"is_default"`
	Delegation Delegation `json:"delegation"`
	CreatedAt  time.Time  `json:"created_at"`
}

// Policy values for Binding.OnOutage and Binding.OnRemoval.
const (
	OutageRetry                  = "retry"
	OutageRetryThenAlternative   = "retry_then_alternative"
	OutageFailoverUntilRecovered = "failover_until_recovered"
	RemovalFail                  = "fail"
	RemovalPromoteFallback       = "promote_fallback"
)

// Fallback is an alternative model. Remote fallbacks need AllowRemote to be eligible.
type Fallback struct {
	Model       string `json:"model"`
	AllowRemote bool   `json:"allow_remote"`
}

// Binding links an agent to a model and says what to do when the model is unavailable.
type Binding struct {
	AgentID   string     `json:"agent_id"`
	Model     string     `json:"model"`
	Fallbacks []Fallback `json:"fallbacks"`
	OnOutage  string     `json:"on_outage"`
	OnRemoval string     `json:"on_removal"`
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// ValidName reports whether s can be used as an agent name.
func ValidName(s string) bool { return nameRe.MatchString(s) }
