package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"crux/internal/agent"
	"crux/internal/fact"
	"crux/internal/provider"
	"crux/internal/registry"
	"crux/internal/router"
)

// LLMExtractor asks the agent's own model, through the router, which durable facts about the
// user a message contains. The exchange is sent to the same model that just answered it.
type LLMExtractor struct {
	Router *router.Router
}

const extractPrompt = `You extract durable facts about the user from one turn of a conversation.
Output ONLY a JSON array. Each item has:
  "fact": one short self-contained sentence about the user, written in the third person ("The user ..."),
  "confidence": a number from 0 to 1,
  "replaces": the id of an existing known fact that this one updates or contradicts, or null.
Include only stable things the USER states about themselves: identity, preferences, projects, goals,
constraints, relationships, skills. Do not include questions, temporary requests, opinions about the
assistant, or anything the assistant said. If there is nothing worth keeping, output [].`

// Extract implements Extractor.
func (x *LLMExtractor) Extract(ctx context.Context, ag agent.Agent, bd agent.Binding, related []fact.Fact, userMsg, reply string) ([]Candidate, error) {
	var b strings.Builder
	if len(related) > 0 {
		b.WriteString("Already known facts:\n")
		for _, f := range related {
			fmt.Fprintf(&b, "[%s] %s\n", f.ID, f.Content)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "User message:\n%s\n\nAssistant reply:\n%s\n\nJSON array:", userMsg, reply)
	prompt := b.String()

	o, err := x.Router.Open(ctx, ag, bd, func(m registry.Model) provider.Request {
		return provider.Request{Model: m.Name, System: extractPrompt, Messages: []provider.Message{{Role: provider.RoleUser, Content: prompt}}}
	})
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	for ev := range o.Events {
		if ev.Err != nil {
			return nil, ev.Err
		}
		out.WriteString(ev.Token)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return ParseCandidates(out.String())
}

// ParseCandidates reads the model's JSON array. Models often wrap it in prose or code fences,
// so the first "[" to the last "]" is used. Unparseable output yields no facts and an error.
func ParseCandidates(text string) ([]Candidate, error) {
	start, end := strings.Index(text, "["), strings.LastIndex(text, "]")
	if start < 0 || end < start {
		return nil, fmt.Errorf("no JSON array in the model output")
	}
	var raw []struct {
		Fact       string          `json:"fact"`
		Confidence float64         `json:"confidence"`
		Replaces   json.RawMessage `json:"replaces"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &raw); err != nil {
		return nil, fmt.Errorf("parse the model output: %w", err)
	}
	out := make([]Candidate, 0, len(raw))
	for _, r := range raw {
		var replaces string
		_ = json.Unmarshal(r.Replaces, &replaces) // null or a missing key leaves it empty
		out = append(out, Candidate{Fact: r.Fact, Confidence: r.Confidence, Replaces: replaces})
	}
	return out, nil
}
