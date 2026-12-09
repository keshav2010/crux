package conversation

import "time"

// ContextPart is one labelled piece of the system prompt (the persona, learned facts, summaries).
type ContextPart struct {
	Kind   string `json:"kind"` // persona, facts, linked, summary or abbreviated
	Title  string `json:"title"`
	Tokens int    `json:"tokens"`
	Items  int    `json:"items,omitempty"` // facts, threads or messages that went into the part
	Text   string `json:"text"`
}

// ContextMessage is one message sent to the model, in the order it was sent.
type ContextMessage struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Content string `json:"content"`
	Tokens  int    `json:"tokens"`
	// Source is "thread" for messages of the current thread, or "safety" for one of the latest
	// messages of the agent's stream that was added although it belongs to another thread.
	Source string `json:"source"`
}

// ContextStats says what went into a context and how much room it used.
type ContextStats struct {
	Window         int              `json:"window"`          // the model's context window, in estimated tokens
	Reserve        int              `json:"reserve"`         // kept free for the reply
	Budget         int              `json:"budget"`          // what the prompt may use (after the safety margin)
	UsedTokens     int              `json:"used_tokens"`     // what it did use
	ThreadMessages int              `json:"thread_messages"` // thread messages included in full
	ThreadSize     int              `json:"thread_size"`     // unsummarised messages the thread had
	SafetyMessages int              `json:"safety_messages"` // safety-net messages that belong to other threads
	Abbreviated    int              `json:"abbreviated"`     // older messages replaced by an extractive abbreviation
	Facts          int              `json:"facts"`           // learned facts included
	LinkedThreads  int              `json:"linked_threads"`  // joined threads whose summaries were included
	SummaryUsed    bool             `json:"summary_used"`    // the current thread's summary was included
	Truncated      bool             `json:"truncated"`       // the latest user message itself had to be shortened
	Parts          []ContextPart    `json:"parts"`
	Messages       []ContextMessage `json:"messages"`
}

// ContextSnapshot is what one turn sent to the model, kept so the user can inspect it. It is
// keyed by the turn's user message. It holds a copy of the prompt, so it is local data like
// the messages themselves; the newest few hundred per agent are kept.
type ContextSnapshot struct {
	MessageID string       `json:"message_id"` // the user message that started the turn
	AgentID   string       `json:"agent_id"`
	CreatedAt time.Time    `json:"created_at"`
	Model     string       `json:"model"` // registry ID of the model the request was built for
	Fallback  bool         `json:"fallback,omitempty"`
	ThreadID  string       `json:"thread_id"`
	Outcome   string       `json:"outcome"` // how the thread engine placed the message: continue, start or join
	Parents   []string     `json:"parents,omitempty"`
	Degraded  bool         `json:"degraded,omitempty"` // placed without embeddings
	System    string       `json:"system"`             // the system prompt exactly as sent
	Stats     ContextStats `json:"stats"`
}
