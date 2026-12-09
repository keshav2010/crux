package conversation

import "time"

// Thread is an internal chain of messages about one subject (see docs/CONVERSATIONS.md).
// Users never see threads. A thread with Parents is a join: it was started by a message
// that matched several earlier threads, and its context is built by walking the parents.
type Thread struct {
	ID             string
	AgentID        string
	CreatedAt      time.Time
	LastActiveAt   time.Time
	Summary        string // a rebuildable cache of the messages up to SummaryUptoSeq
	SummaryUptoSeq int64
	Vector         []float32 // running representation of the thread's subject; nil until embedded
	VectorModel    string    // the embedding model that produced Vector
	MsgCount       int
	Parents        []string // thread IDs this thread joined
}

// Attach outcomes.
const (
	OutcomeContinue = "continue"
	OutcomeStart    = "start"
	OutcomeJoin     = "join"
)

// Candidate is one thread considered for a message, with its scores.
type Candidate struct {
	ThreadID   string  `json:"thread_id"`
	Similarity float64 `json:"similarity"` // cosine similarity to the thread's vector
	Score      float64 `json:"score"`      // similarity adjusted by the time-gap signal
}

// AttachDecision records why a message was attached the way it was. It is the developer
// debug view of the thread engine; there is no user feature to inspect or change it.
type AttachDecision struct {
	ID         string      `json:"id"`
	MessageID  string      `json:"message_id"`
	AgentID    string      `json:"agent_id"`
	CreatedAt  time.Time   `json:"created_at"`
	Outcome    string      `json:"outcome"`
	ThreadID   string      `json:"thread_id"`
	Parents    []string    `json:"parents,omitempty"`
	Candidates []Candidate `json:"candidates,omitempty"`
	Degraded   bool        `json:"degraded,omitempty"` // decided without embeddings
	Reason     string      `json:"reason,omitempty"`
}
