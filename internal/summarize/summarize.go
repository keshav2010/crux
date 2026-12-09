// Package summarize keeps each thread's rolling summary up to date. A summary is a cache of
// the thread's older messages: it is rebuilt from the raw messages, never edited by hand, and
// never the source of truth (see docs/CONVERSATIONS.md).
package summarize

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"crux/internal/agent"
	"crux/internal/contextengine"
	"crux/internal/conversation"
	"crux/internal/provider"
	"crux/internal/registry"
	"crux/internal/router"
	"crux/internal/store"
)

// Summarizer produces an updated summary from the previous one and new messages.
type Summarizer interface {
	Summarize(ctx context.Context, ag agent.Agent, bd agent.Binding, previous string, msgs []conversation.Message) (string, error)
}

// Config controls when a thread is summarised.
type Config struct {
	Trigger    int // unsummarised messages beyond KeepRecent that start a summary pass
	KeepRecent int // newest messages left out of the summary so they stay verbatim
	MaxChars   int // upper bound for a summary
}

// DefaultConfig returns the default thresholds.
func DefaultConfig() Config { return Config{Trigger: 8, KeepRecent: 6, MaxChars: 2400} }

// Maintainer summarises threads that have grown.
type Maintainer struct {
	Store store.Store
	Summ  Summarizer
	Cfg   Config

	mu      sync.Mutex
	running map[string]bool
}

// NewMaintainer returns a Maintainer with the default configuration.
func NewMaintainer(st store.Store, s Summarizer) *Maintainer {
	return &Maintainer{Store: st, Summ: s, Cfg: DefaultConfig(), running: map[string]bool{}}
}

// Maybe summarises the thread's older messages if enough have piled up. It is safe to call
// concurrently; only one pass runs per thread at a time.
func (m *Maintainer) Maybe(ctx context.Context, ag agent.Agent, bd agent.Binding, threadID string) error {
	m.mu.Lock()
	if m.running[threadID] {
		m.mu.Unlock()
		return nil
	}
	m.running[threadID] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.running, threadID)
		m.mu.Unlock()
	}()

	th, err := m.Store.GetThread(ctx, threadID)
	if err != nil {
		return err
	}
	msgs, err := m.Store.ThreadMessages(ctx, threadID, th.SummaryUptoSeq)
	if err != nil {
		return err
	}
	if len(msgs) < m.Cfg.Trigger+m.Cfg.KeepRecent {
		return nil
	}
	old := msgs[:len(msgs)-m.Cfg.KeepRecent]
	summary, err := m.Summ.Summarize(ctx, ag, bd, th.Summary, old)
	if err != nil || strings.TrimSpace(summary) == "" {
		// The model could not do it. A summary is only a cache, so rebuild it mechanically from
		// the raw messages (which are all still stored): this keeps the start of the thread, where
		// names and goals are usually set, together with the most recent part.
		if err != nil {
			slog.Warn("summary failed; using extractive fallback", "thread", threadID, "err", err)
		}
		all, err := m.Store.ThreadMessages(ctx, threadID, 0)
		if err != nil {
			return err
		}
		covered := all[:0:0]
		for _, msg := range all {
			if msg.Seq <= old[len(old)-1].Seq {
				covered = append(covered, msg)
			}
		}
		summary = contextengine.Extract(covered, m.Cfg.MaxChars)
	}
	if r := []rune(summary); len(r) > m.Cfg.MaxChars {
		summary = string(r[:m.Cfg.MaxChars]) + "…" // the model was asked to stay short; keep its beginning
	}
	return m.Store.SetThreadSummary(ctx, threadID, summary, old[len(old)-1].Seq)
}

// LLM summarises with the agent's own model through the router, so the binding policy applies.
type LLM struct {
	Router *router.Router
}

const systemPrompt = `You maintain a concise running summary of a conversation between a user and an assistant.
Keep every name, number, date, decision, preference, constraint and open question. Drop pleasantries and repetition.
Write plain sentences or short bullet points. Keep it under 2000 characters. Output only the updated summary.`

// Summarize asks the model to fold msgs into the previous summary.
func (l *LLM) Summarize(ctx context.Context, ag agent.Agent, bd agent.Binding, previous string, msgs []conversation.Message) (string, error) {
	var b strings.Builder
	if previous != "" {
		fmt.Fprintf(&b, "Current summary:\n%s\n\n", previous)
	}
	b.WriteString("New messages to fold into the summary:\n")
	for _, m := range msgs {
		who := "User"
		if m.Role == conversation.RoleAssistant {
			who = "Assistant"
		}
		fmt.Fprintf(&b, "%s: %s\n", who, m.Content)
	}
	b.WriteString("\nWrite the updated summary.")
	prompt := b.String()

	o, err := l.Router.Open(ctx, ag, bd, func(mod registry.Model) provider.Request {
		return provider.Request{
			Model: mod.Name, System: systemPrompt,
			Messages: []provider.Message{{Role: provider.RoleUser, Content: prompt}},
		}
	})
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for ev := range o.Events {
		if ev.Err != nil {
			return "", ev.Err
		}
		out.WriteString(ev.Token)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s := strings.TrimSpace(out.String())
	if s == "" {
		return "", errors.New("the model returned an empty summary")
	}
	return s, nil
}
