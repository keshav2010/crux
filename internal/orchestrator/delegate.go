package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"crux/internal/agent"
	"crux/internal/conversation"
	"crux/internal/ids"
	"crux/internal/provider"
	"crux/internal/run"
	"crux/internal/scheduler"
	"crux/internal/store"
)

// Limits on delegation (see docs/decisions/0004-runs-and-delegation.md).
const (
	// MaxDelegationDepth is how many agents deep a chain of delegations may go.
	MaxDelegationDepth = 3
	// maxToolRounds bounds how many times one turn may call tools before it must answer. Providers
	// do not report token use per reply, so this stands in for a per-Run token cap.
	maxToolRounds = 4
	// maxToolResultRunes caps the delegated agent's reply that is handed back to the caller.
	maxToolResultRunes = 8000
	// taskPreviewRunes is how much of a task is kept on its Run for lists and the graph.
	taskPreviewRunes = 200
)

// rosterBlurbRunes caps how much of each agent's persona the delegate tool shows.
const rosterBlurbRunes = 240

// DelegateTool is the name of the built-in tool that hands work to another agent.
const DelegateTool = "delegate"

// turnInput says where a turn's message came from.
type turnInput struct {
	// Source is empty for a message from the user, or "agent:<id>" for a delegated task.
	Source string
	// Chain holds the IDs of the agents this turn is working for, ending with its own agent. A
	// delegation to an agent in the chain would wait on itself, so it is refused.
	Chain []string
}

func preview(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= taskPreviewRunes {
		return s
	}
	return string([]rune(s)[:taskPreviewRunes]) + "…"
}

func truncateRunes(s string, n int) (string, bool) {
	if utf8.RuneCountInString(s) <= n {
		return s, false
	}
	return string([]rune(s)[:n]), true
}

// delegateHint is added to the system prompt of a model that is offered the delegate tool. Small
// models tend to play the other agent's part themselves instead of calling the tool.
const delegateHint = "\n\nYou can work with other agents, and the only way to reach one is to call the delegate function. " +
	"When the user asks you to involve, ask, teach, test or collaborate with another agent (written @agent:name or just by name), " +
	"call delegate now, with agent set to the plain name, and a task that stands on its own. " +
	"Never write another agent's reply, never write the call as text or JSON, and never say an agent answered unless delegate returned its answer. " +
	"Another agent cannot talk to you on its own: for a back-and-forth, call delegate again with your follow-up. " +
	"When you have the answers, summarise them for the user."

// rosterBlurb says what an agent is for, taken from the start of its persona: lines joined,
// cut at rosterBlurbRunes. The first line alone is often just "You are a helpful assistant".
func rosterBlurb(persona string) string {
	text, cut := truncateRunes(strings.Join(strings.Fields(persona), " "), rosterBlurbRunes)
	if text == "" {
		return "(no description)"
	}
	if cut {
		text += "…"
	}
	return text
}

// delegateTool returns the tool definition to offer a model, or nil when the agent may not
// delegate or there is nobody to delegate to.
func (o *Orchestrator) delegateTool(ctx context.Context, ag agent.Agent, depth int) *provider.ToolDef {
	if !ag.Delegation.Enabled || depth >= MaxDelegationDepth {
		return nil
	}
	recs, err := o.Store.ListAgents(ctx)
	if err != nil {
		return nil
	}
	var lines []string
	for _, r := range recs {
		if r.Agent.ID == ag.ID {
			continue
		}
		who := r.Agent.Name
		if ag.Delegation.Allows(r.Agent.ID) {
			who += " (allowed)"
		} else {
			who += " (the user must approve first)"
		}
		first, _, _ := strings.Cut(strings.TrimSpace(r.Agent.Persona), "\n")
		lines = append(lines, "- "+who+": "+preview(first))
	}
	if len(lines) == 0 {
		return nil
	}
	return &provider.ToolDef{
		Name: DelegateTool,
		Description: "Hand a task to another agent and wait for its answer. Write the task so that it makes sense on its own: " +
			"the other agent cannot see this conversation or what you know about the user.\nAgents:\n" + strings.Join(lines, "\n"),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"agent": map[string]any{"type": "string", "description": "the name of the agent"},
				"task":  map[string]any{"type": "string", "description": "what you want the agent to do"},
			},
			"required": []string{"agent", "task"},
		},
	}
}

// runTool runs one tool call from the model and returns the text to hand back to it.
func (o *Orchestrator) runTool(tk *scheduler.Ticket, caller agent.Agent, in turnInput, user conversation.Message,
	call provider.ToolCall, emit func(Event)) string {
	if call.Name != DelegateTool {
		return fmt.Sprintf("Error: there is no tool called %q.", call.Name)
	}
	var args struct {
		Agent string `json:"agent"`
		Task  string `json:"task"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.Agent) == "" || strings.TrimSpace(args.Task) == "" {
		return `Error: delegate needs an "agent" and a "task".`
	}
	return o.delegate(tk, caller, in, user, strings.TrimSpace(args.Agent), strings.TrimSpace(args.Task), emit)
}

// delegate hands a task to another agent as a child Run, waits for it, and returns its answer
// (or why there is none) as the tool result.
func (o *Orchestrator) delegate(tk *scheduler.Ticket, caller agent.Agent, in turnInput, user conversation.Message,
	targetRef, task string, emit func(Event)) string {
	ctx := tk.Ctx
	// Read the caller again: the user may have changed its allowlist while this turn ran.
	if fresh, _, err := o.Store.GetAgent(ctx, caller.ID); err == nil {
		caller = fresh
	}
	if !caller.Delegation.Enabled {
		return "Error: you are not allowed to delegate."
	}
	target, tbd, err := o.Store.GetAgent(ctx, targetRef)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Sprintf("Error: there is no agent named %q.", targetRef)
	}
	if err != nil {
		return "Error: could not look up the agent."
	}
	for _, id := range in.Chain {
		if id == target.ID {
			return fmt.Sprintf("Error: %s is already waiting on this request, so asking it would never finish.", target.Name)
		}
	}
	depth := tk.Run().Depth + 1
	if depth > MaxDelegationDepth {
		return fmt.Sprintf("Error: delegations may only go %d agents deep.", MaxDelegationDepth)
	}

	tk.SetStatus(run.Waiting)
	defer tk.SetStatus(run.Running)
	child, err := o.Sched.Begin(ctx, scheduler.NewRun{
		AgentID: target.ID, Requester: "agent:" + caller.ID, ParentRunID: tk.ID(), Depth: depth,
		Task: preview(task), NeedsApproval: !caller.Delegation.Allows(target.ID),
	}, func(runID string, ahead int) {
		if ahead < 0 { // waiting for the user: say so, since nothing else will move
			emit(Event{Kind: EventApproval, Agent: target.Name, RunID: runID, Text: preview(task)})
		}
	})
	if err != nil {
		switch {
		case errors.Is(err, scheduler.ErrDeclined):
			return fmt.Sprintf("The user declined to let you delegate to %s. Do not ask again; answer without it.", target.Name)
		case errors.Is(err, scheduler.ErrApprovalTimeout):
			return fmt.Sprintf("Nobody approved delegating to %s in time. Answer without it.", target.Name)
		case ctx.Err() != nil:
			return "Cancelled."
		}
		return "The user cancelled that request."
	}

	// A note in the caller's chat, so its window shows what it handed off. Notices never reach a model.
	notice := conversation.Message{
		ID: ids.New("msg"), AgentID: caller.ID, Role: conversation.RoleNotice, RunID: child.ID(),
		Content: fmt.Sprintf("Asked agent %s: %s", target.Name, preview(task)),
		Status:  conversation.StatusComplete, ThreadID: user.ThreadID, ParentID: user.ID, CreatedAt: time.Now().UTC(),
	}
	if err := o.Store.AppendMessage(context.WithoutCancel(ctx), notice); err != nil {
		return "Error: could not record the delegation."
	}
	emit(Event{Kind: EventDelegate, Agent: target.Name, RunID: child.ID(), Text: preview(task)})

	res := &Result{Agent: target.Name, RunID: child.ID()}
	cerr := o.turn(child, target, tbd, task, nil, res, func(Event) {},
		turnInput{Source: "agent:" + caller.ID, Chain: append(append([]string(nil), in.Chain...), target.ID)})
	o.finishRun(child, res, cerr)

	switch {
	case cerr == nil:
		out, cut := truncateRunes(res.Content, maxToolResultRunes)
		if cut {
			out += fmt.Sprintf("\n[reply cut short; the full reply is message %s]", res.ReplyID)
		}
		return fmt.Sprintf("Reply from %s:\n%s", target.Name, out)
	case errors.Is(child.Ctx.Err(), context.Canceled) && ctx.Err() == nil:
		return fmt.Sprintf("The task for %s was cancelled by the user.", target.Name)
	case ctx.Err() != nil:
		return "Cancelled."
	}
	var unable *UnableToServeError
	if errors.As(cerr, &unable) {
		return "Error: " + unable.Text
	}
	return fmt.Sprintf("Error: %s could not finish the task.", target.Name)
}

// ApproveRun lets a delegated Run that awaits the user's approval go ahead. With remember, the
// agent that asked is also allowed to delegate to the target without asking from now on.
func (o *Orchestrator) ApproveRun(ctx context.Context, id string, remember bool) error {
	r, err := o.Store.GetRun(ctx, id)
	if err != nil {
		return err
	}
	if r.Status != run.AwaitingApproval {
		return scheduler.ErrNotAwaiting
	}
	if remember {
		if callerID, ok := strings.CutPrefix(r.Requester, "agent:"); ok {
			if caller, _, err := o.Store.GetAgent(ctx, callerID); err == nil && !caller.Delegation.Allows(r.AgentID) {
				d := caller.Delegation
				d.Allow = append(append([]string(nil), d.Allow...), r.AgentID)
				if err := o.Store.SetDelegation(ctx, caller.ID, d); err != nil {
					return err
				}
			}
		}
	}
	return o.Sched.Approve(id)
}

// flattenTools turns tool calls and results into plain messages, for a model that cannot take
// tool messages (a fallback without tool support).
func flattenTools(in []provider.Message) []provider.Message {
	var out []provider.Message
	for _, m := range in {
		switch {
		case m.Role == provider.RoleTool:
			out = append(out, provider.Message{Role: provider.RoleUser, Content: m.Content})
		case len(m.ToolCalls) > 0:
			text := m.Content
			if text == "" {
				text = "(asking another agent)"
			}
			out = append(out, provider.Message{Role: provider.RoleAssistant, Content: text})
		default:
			out = append(out, m)
		}
	}
	return out
}
