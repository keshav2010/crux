// Package contextengine builds what a model sees for one call, within that model's token budget
// (see docs/CONVERSATIONS.md, "Building context for a model call").
//
// Layers, in priority order: the user's latest messages (safety net), the agent persona,
// summaries of joined threads, the current thread's summary, and recent thread messages.
// Budget adherence is deterministic: when messages are dropped, they are abbreviated with a
// cheap extractive pass so their facts are not lost entirely, whether or not the LLM summary
// of the thread has caught up yet.
package contextengine

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"crux/internal/agent"
	"crux/internal/conversation"
	"crux/internal/provider"
	"crux/internal/registry"
	"crux/internal/store"
)

// Config tunes budgeting.
type Config struct {
	SafetyNet        int     // last messages of the whole stream that are always included
	ReserveOutputMin int     // tokens kept free for the reply, lower bound
	ReserveOutputMax int     // upper bound
	Margin           float64 // fraction of the remaining window to use, since token counts are estimates
	MaxLinkedThreads int
	DefaultWindow    int // used when a model's window is unknown
}

// DefaultConfig returns the default budgeting parameters.
func DefaultConfig() Config {
	return Config{SafetyNet: 4, ReserveOutputMin: 512, ReserveOutputMax: 4096, Margin: 0.85, MaxLinkedThreads: 3, DefaultWindow: 4096}
}

// Engine prepares context.
type Engine struct {
	Store store.Store
	Cfg   Config
}

// New returns an engine with the default configuration.
func New(st store.Store) *Engine { return &Engine{Store: st, Cfg: DefaultConfig()} }

// Tokens estimates the token count of s (about 4 characters per token). It is deliberately
// the same for every provider; the margin in Config absorbs the error.
func Tokens(s string) int { return (utf8.RuneCountInString(s) + 3) / 4 }

const perMessageOverhead = 4

func msgTokens(m conversation.Message) int { return Tokens(m.Content) + perMessageOverhead }

// Report says what went into a context, for the inspector, debugging and evaluation.
type Report = conversation.ContextStats

// Prepared holds everything loaded for a turn. For builds the request for one model.
type Prepared struct {
	cfg      Config
	persona  string
	known    []string // facts learned about the user that are relevant to this message
	linked   []linked
	thread   conversation.Thread
	messages []conversation.Message // current thread, unsummarised part, oldest first
	safety   []conversation.Message // last messages of the whole stream, oldest first
}

type linked struct {
	id      string
	summary string
}

// Prepare loads the thread, its joined parents and the safety-net messages for a turn.
// known are facts learned about the user that are relevant to the message (may be nil).
func (e *Engine) Prepare(ctx context.Context, ag agent.Agent, threadID string, known []string) (*Prepared, error) {
	p := &Prepared{cfg: e.Cfg, persona: ag.Persona, known: known}
	th, err := e.Store.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	p.thread = th

	for i, pid := range th.Parents {
		if i >= e.Cfg.MaxLinkedThreads {
			break
		}
		parent, err := e.Store.GetThread(ctx, pid)
		if err != nil {
			continue
		}
		summary := parent.Summary
		if summary == "" { // not summarised yet: abbreviate its messages
			msgs, err := e.Store.ThreadMessages(ctx, pid, 0)
			if err == nil {
				summary = Extract(msgs, 600)
			}
		}
		if summary != "" {
			p.linked = append(p.linked, linked{id: pid, summary: summary})
		}
	}

	msgs, err := e.Store.ThreadMessages(ctx, threadID, th.SummaryUptoSeq)
	if err != nil {
		return nil, err
	}
	const maxLoad = 400 // a thread that was never summarised could be long
	if len(msgs) > maxLoad {
		msgs = msgs[len(msgs)-maxLoad:]
	}
	p.messages = msgs

	p.safety, err = e.Store.RecentMessages(ctx, ag.ID, e.Cfg.SafetyNet, false)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// For builds the request for model m, fitting its token budget.
func (p *Prepared) For(m registry.Model) (provider.Request, Report) {
	var rep Report
	window := m.ContextWindow
	if window <= 0 {
		window = p.cfg.DefaultWindow
	}
	reserve := min(max(window/5, min(p.cfg.ReserveOutputMin, window/4)), p.cfg.ReserveOutputMax)
	budget := int(float64(max(window-reserve, 0)) * p.cfg.Margin)
	rep.Window, rep.Reserve, rep.Budget = window, reserve, budget
	rep.ThreadSize = len(p.messages)

	// 1. The persona and the safety-net messages are required.
	persona := p.persona
	used := Tokens(persona)
	var parts []conversation.ContextPart
	if persona != "" {
		parts = append(parts, conversation.ContextPart{Kind: "persona", Title: "Persona", Tokens: used, Text: persona})
	}
	safety := append([]conversation.Message(nil), p.safety...)
	safetyTokens := func() (n int) {
		for _, s := range safety {
			n += msgTokens(s)
		}
		return n
	}
	for len(safety) > 1 && used+safetyTokens() > budget { // drop the oldest, never the newest
		safety = safety[1:]
	}
	if n := len(safety); n > 0 && used+safetyTokens() > budget {
		// Even the latest message alone does not fit: shorten it, keeping its end.
		room := max(budget-used-perMessageOverhead, 16)
		last := safety[n-1]
		if Tokens(last.Content) > room {
			r := []rune(last.Content)
			keep := room * 4
			if keep < len(r) {
				last.Content = "[…] " + string(r[len(r)-keep:])
				safety[n-1] = last
				rep.Truncated = true
			}
		}
	}
	used += safetyTokens()
	inSafety := map[string]bool{}
	for _, s := range safety {
		inSafety[s.ID] = true
	}
	remaining := max(budget-used, 0)

	// 2. What is known about the user (at most a fifth of what is left), most relevant first.
	var sections []string
	if len(p.known) > 0 {
		capTokens := remaining / 5
		var b strings.Builder
		for _, k := range p.known {
			line := "- " + k + "\n"
			if Tokens(b.String())+Tokens(line) > capTokens {
				break
			}
			b.WriteString(line)
			rep.Facts++
		}
		if b.Len() > 0 {
			sections = append(sections, "What you know about the user:\n"+strings.TrimRight(b.String(), "\n"))
			remaining -= Tokens(sections[len(sections)-1])
			parts = append(parts, conversation.ContextPart{Kind: "facts", Title: "What you know about the user", Tokens: Tokens(sections[len(sections)-1]), Items: rep.Facts, Text: strings.TrimRight(b.String(), "\n")})
		}
	}

	// 2b. Summaries of joined threads (at most a fifth of what is left).
	if len(p.linked) > 0 {
		capTokens := remaining / 5
		var b strings.Builder
		for _, l := range p.linked {
			line := "- " + l.summary + "\n"
			if Tokens(b.String())+Tokens(line) > capTokens {
				line = truncateTokens(line, capTokens-Tokens(b.String()))
			}
			if strings.TrimSpace(line) == "" {
				break
			}
			b.WriteString(line)
			rep.LinkedThreads++
		}
		if b.Len() > 0 {
			sections = append(sections, "Related earlier discussions:\n"+strings.TrimRight(b.String(), "\n"))
			remaining -= Tokens(sections[len(sections)-1])
			parts = append(parts, conversation.ContextPart{Kind: "linked", Title: "Related earlier discussions", Tokens: Tokens(sections[len(sections)-1]), Items: rep.LinkedThreads, Text: strings.TrimRight(b.String(), "\n")})
		}
	}

	// 3. The current thread's summary (at most 30% of what is left).
	if p.thread.Summary != "" && remaining > 0 {
		s := truncateTokens(p.thread.Summary, remaining*3/10)
		sections = append(sections, "Earlier in this conversation:\n"+s)
		remaining -= Tokens(sections[len(sections)-1])
		parts = append(parts, conversation.ContextPart{Kind: "summary", Title: "Earlier in this conversation", Tokens: Tokens(sections[len(sections)-1]), Text: s})
		rep.SummaryUsed = true
	}

	// 4. Recent messages of the thread in full, newest first, until the budget is used.
	var inThread []conversation.Message
	var dropped []conversation.Message
	reserveAbbrev := min(remaining/5, 300) // keep room to abbreviate what does not fit
	for i := len(p.messages) - 1; i >= 0; i-- {
		msg := p.messages[i]
		if inSafety[msg.ID] {
			continue // already included
		}
		if cost := msgTokens(msg); cost <= remaining-reserveAbbrev && len(dropped) == 0 {
			inThread = append(inThread, msg)
			remaining -= cost
		} else {
			dropped = append(dropped, msg)
		}
	}
	// dropped is newest first; abbreviate oldest first.
	for i, j := 0, len(dropped)-1; i < j; i, j = i+1, j-1 {
		dropped[i], dropped[j] = dropped[j], dropped[i]
	}
	if len(dropped) > 0 && remaining >= 50 {
		abbr := Extract(dropped, remaining*4*8/10)
		if abbr != "" {
			sections = append(sections, "Earlier messages, abbreviated:\n"+abbr)
			remaining -= Tokens(sections[len(sections)-1])
			rep.Abbreviated = len(dropped)
			parts = append(parts, conversation.ContextPart{Kind: "abbreviated", Title: "Earlier messages, abbreviated", Tokens: Tokens(sections[len(sections)-1]), Items: len(dropped), Text: abbr})
		}
	}
	rep.ThreadMessages = len(inThread)

	// Assemble: system prompt first (stable, so it can be cached), then messages in log order.
	system := persona
	if len(sections) > 0 {
		system += "\n\n" + strings.Join(sections, "\n\n")
	}
	all := append(append([]conversation.Message(nil), inThread...), safety...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	seen := map[string]bool{}
	req := provider.Request{System: system, CacheSystem: true}
	for _, msg := range all {
		if seen[msg.ID] {
			continue
		}
		seen[msg.ID] = true
		source := "thread"
		if !contains(p.messages, msg.ID) {
			rep.SafetyMessages++
			source = "safety"
		}
		role := provider.RoleUser
		if msg.Role == conversation.RoleAssistant {
			role = provider.RoleAssistant
		}
		req.Messages = append(req.Messages, provider.Message{Role: role, Content: msg.Content})
		rep.Messages = append(rep.Messages, conversation.ContextMessage{ID: msg.ID, Role: string(role), Content: msg.Content, Tokens: msgTokens(msg), Source: source})
	}
	rep.Parts = parts
	rep.UsedTokens = Tokens(system)
	for _, msg := range req.Messages {
		rep.UsedTokens += Tokens(msg.Content) + perMessageOverhead
	}
	return req, rep
}

func contains(msgs []conversation.Message, id string) bool {
	for _, m := range msgs {
		if m.ID == id {
			return true
		}
	}
	return false
}

// truncateTokens shortens s to about n tokens, cutting at a word boundary.
func truncateTokens(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if Tokens(s) <= n {
		return s
	}
	r := []rune(s)
	cut := string(r[:min(len(r), n*4)])
	if i := strings.LastIndexAny(cut, " \n"); i > len(cut)/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " \n") + " […]"
}

// Extract abbreviates messages without an LLM: each becomes one short line holding its first
// sentence. When the lines do not fit maxChars, it keeps the first lines (where names and
// goals are usually set) and the most recent ones, and marks the gap.
func Extract(msgs []conversation.Message, maxChars int) string {
	lines := make([]string, 0, len(msgs))
	total := 0
	for _, m := range msgs {
		who := "User"
		if m.Role == conversation.RoleAssistant {
			who = "Assistant"
		}
		l := fmt.Sprintf("%s: %s", who, firstSentence(m.Content, 200))
		lines = append(lines, l)
		total += len(l) + 1
	}
	if maxChars <= 0 || total <= maxChars {
		return strings.Join(lines, "\n")
	}
	headBudget, tailBudget := maxChars/4, maxChars-maxChars/4
	head, headLen := 0, 0
	for head < len(lines) && (head == 0 || headLen+len(lines[head])+1 <= headBudget) {
		headLen += len(lines[head]) + 1
		head++
	}
	tail, tailLen := len(lines), 0
	for tail > head && tailLen+len(lines[tail-1])+1 <= tailBudget {
		tailLen += len(lines[tail-1]) + 1
		tail--
	}
	out := strings.Join(lines[:head], "\n")
	if tail > head {
		out += "\n[…]\n" + strings.Join(lines[tail:], "\n")
	} else if head < len(lines) {
		out += "\n[…]"
	}
	if r := []rune(out); len(r) > maxChars+8 {
		out = string(r[:maxChars]) + "…"
	}
	return out
}
func firstSentence(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	for i, r := range s {
		if (r == '.' || r == '?' || r == '!') && i > 12 && i+1 < len(s) && s[i+1] == ' ' {
			s = s[:i+1]
			break
		}
	}
	if rs := []rune(s); len(rs) > max {
		s = string(rs[:max]) + "…"
	}
	return s
}
