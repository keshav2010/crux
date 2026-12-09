// Package orchestrator runs one turn: resolve the target agent, persist the user message,
// build context, call the bound model through the router, and persist the reply
// (see docs/ARCHITECTURE.md).
//
// Each user message is first attached to a thread by the thread engine, and the context for the
// model is built by the context engine within that model's token budget.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"crux/internal/agent"
	"crux/internal/contextengine"
	"crux/internal/conversation"
	"crux/internal/embedding"
	"crux/internal/ids"
	"crux/internal/knowledge"
	"crux/internal/provider"
	"crux/internal/providers"
	"crux/internal/registry"
	"crux/internal/router"
	"crux/internal/run"
	"crux/internal/scheduler"
	"crux/internal/store"
	"crux/internal/summarize"
	"crux/internal/thread"
)

var (
	// ErrNoDefaultAgent means `crux init` has not been run.
	ErrNoDefaultAgent = errors.New("no default agent: run `crux init` first")
	// ErrEmptyMessage is returned for a blank message.
	ErrEmptyMessage = errors.New("message is empty")
)

// UnknownAgentError is returned when a leading @agent: mention names no agent.
type UnknownAgentError struct{ Ref string }

func (e *UnknownAgentError) Error() string { return fmt.Sprintf("unknown agent %q", e.Ref) }

// UnableToServeError is returned when the agent cannot reach a usable model.
// Text is the system notice shown to the user.
type UnableToServeError struct{ Text string }

func (e *UnableToServeError) Error() string { return e.Text }

// EventKind identifies what an Event carries.
type EventKind string

const (
	EventQueued EventKind = "queued" // the agent is busy; Ahead Runs are in front of this one
	EventMeta   EventKind = "meta"   // the turn started; Agent is the receiving agent, RunID its Run
	EventToken  EventKind = "token"  // a piece of the reply
	EventNotice EventKind = "notice" // the agent could not serve; Text is the notice
	EventDone   EventKind = "done"   // the reply is complete
	// EventDelegate means the agent handed a task to another agent: Agent is the other agent,
	// RunID its Run and Text a preview of the task.
	EventDelegate EventKind = "delegate"
	// EventApproval means a task the agent wants to hand over waits for the user's approval:
	// Agent is the agent it is for, RunID the Run to approve or reject, Text a preview.
	EventApproval EventKind = "approval"
)

// Event is streamed to the caller while a turn runs.
type Event struct {
	Kind      EventKind `json:"kind"`
	Agent     string    `json:"agent,omitempty"`
	MessageID string    `json:"message_id,omitempty"`
	Token     string    `json:"token,omitempty"`
	Model     string    `json:"model,omitempty"`
	Fallback  bool      `json:"fallback,omitempty"` // the answer came from a fallback model
	Text      string    `json:"text,omitempty"`
	RunID     string    `json:"run_id,omitempty"`
	Ahead     int       `json:"ahead,omitempty"` // for EventQueued: Runs in front of this one
}

// Result summarises a finished turn.
type Result struct {
	Agent         string `json:"agent"`
	RunID         string `json:"run_id,omitempty"`
	UserMessageID string `json:"user_message_id"`
	ReplyID       string `json:"reply_id,omitempty"`
	Model         string `json:"model,omitempty"` // the model that actually answered
	Fallback      bool   `json:"fallback,omitempty"`
	Content       string `json:"content"`
	Status        string `json:"status"` // complete, incomplete, or unable_to_serve
}

// Orchestrator runs turns.
type Orchestrator struct {
	Store      store.Store
	Router     *router.Router
	Threads    *thread.Engine
	Context    *contextengine.Engine
	Embeddings *embedding.Service
	Maintain   *summarize.Maintainer
	Knowledge  *knowledge.Service
	// Sched owns Runs: each turn is one, and an agent works on one at a time.
	Sched *scheduler.Scheduler

	wg sync.WaitGroup // background summary passes
}

// New returns an orchestrator wired with the default engines. A nil builder means an
// in-memory secret store.
func New(st store.Store, b *providers.Builder) *Orchestrator {
	rt := router.New(st, b)
	emb := embedding.New(st, rt.Build)
	return &Orchestrator{
		Store:      st,
		Router:     rt,
		Threads:    thread.New(st, emb),
		Context:    contextengine.New(st),
		Embeddings: emb,
		Maintain:   summarize.NewMaintainer(st, &summarize.LLM{Router: rt}),
		Knowledge:  knowledge.New(st, emb, &knowledge.LLMExtractor{Router: rt}),
		Sched:      scheduler.New(st),
	}
}

// Wait blocks until background work (thread summaries) started by earlier turns has finished.
func (o *Orchestrator) Wait() { o.wg.Wait() }

// Ask runs one turn for text. A mention at the start of the text routes it to that agent;
// otherwise it goes to the default agent. emit is called, in order, from the calling goroutine.
func (o *Orchestrator) Ask(ctx context.Context, text string, emit func(Event)) (*Result, error) {
	return o.AskAgent(ctx, "", text, emit)
}

// AskAgent runs one turn for the named agent (by name or ID). It is the explicit form of
// routing used by clients such as the web UI; a mention at the start of the text is then
// only a reference. An empty target means: route by the text as Ask does.
func (o *Orchestrator) AskAgent(ctx context.Context, target, text string, emit func(Event)) (*Result, error) {
	if strings.TrimSpace(text) == "" {
		return nil, ErrEmptyMessage
	}
	parsed := agent.Parse(text)
	if target != "" {
		if parsed.Target != "" {
			parsed.References = append([]string{parsed.Target}, parsed.References...)
		}
		parsed.Target = target
	}

	var (
		ag  agent.Agent
		bd  agent.Binding
		err error
	)
	if parsed.Target != "" {
		ag, bd, err = o.Store.GetAgent(ctx, parsed.Target)
		if errors.Is(err, store.ErrNotFound) {
			return nil, &UnknownAgentError{Ref: parsed.Target}
		}
	} else {
		ag, bd, err = o.Store.DefaultAgent(ctx)
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrNoDefaultAgent
		}
	}
	if err != nil {
		return nil, err
	}

	// References that do not name an agent are left as plain text.
	var refs []string
	for _, r := range parsed.References {
		if a, _, err := o.Store.GetAgent(ctx, r); err == nil {
			refs = append(refs, a.ID)
		}
	}

	// Each turn is a Run, and an agent works on one Run at a time: while it is busy this one
	// waits in line, telling the caller how many are ahead.
	tk, err := o.Sched.Begin(ctx, scheduler.NewRun{AgentID: ag.ID, Requester: run.RequesterUser, Task: preview(text)},
		func(_ string, ahead int) {
			if ahead > 0 {
				emit(Event{Kind: EventQueued, Ahead: ahead})
			}
		})
	if err != nil {
		return nil, err
	}
	res := &Result{Agent: ag.Name, RunID: tk.ID()}
	var turnErr error
	defer func() { o.finishRun(tk, res, turnErr) }()
	turnErr = o.turn(tk, ag, bd, text, refs, res, emit, turnInput{Chain: []string{ag.ID}})
	return res, turnErr
}

// finishRun records how a turn's Run ended.
func (o *Orchestrator) finishRun(tk *scheduler.Ticket, res *Result, err error) {
	switch {
	case err == nil:
		tk.Finish(run.Done, "", res.ReplyID)
	case errors.Is(err, context.Canceled) || errors.Is(tk.Ctx.Err(), context.Canceled):
		tk.Finish(run.Cancelled, causeOf(tk.Ctx), res.ReplyID)
	default:
		tk.Finish(run.Failed, err.Error(), res.ReplyID)
	}
}

func causeOf(ctx context.Context) string {
	if errors.Is(context.Cause(ctx), scheduler.ErrCancelled) {
		return scheduler.ErrCancelled.Error()
	}
	return "the request ended"
}

// turn does the work of one Run once its agent is free.
func (o *Orchestrator) turn(tk *scheduler.Ticket, ag agent.Agent, bd agent.Binding, text string, refs []string,
	res *Result, emit func(Event), in turnInput) error {
	ctx := tk.Ctx
	// The thread engine decides, without any LLM, where this message belongs.
	msgID := ids.New("msg")
	attached, err := o.Threads.Attach(ctx, ag.ID, msgID, text)
	if err != nil {
		return err
	}

	// Persist the user message first, so nothing is lost if the model fails.
	user := conversation.Message{
		ID: msgID, AgentID: ag.ID, Role: conversation.RoleUser, Content: text,
		TargetAgentID: ag.ID, Mentions: refs, Status: conversation.StatusComplete, Source: in.Source, RunID: tk.ID(),
		ThreadID: attached.ThreadID, ParentID: attached.ParentMessageID, CreatedAt: time.Now().UTC(),
	}
	if err := o.Store.AppendMessage(ctx, user); err != nil {
		return err
	}
	emit(Event{Kind: EventMeta, Agent: ag.Name, MessageID: user.ID, RunID: res.RunID})

	res.UserMessageID = user.ID
	tk.SetInput(user.ID)

	// Facts learned earlier about this user, relevant to the message (reusing its embedding).
	var known []string
	if facts, err := o.Knowledge.Retrieve(ctx, ag.ID, attached.Vector, attached.VectorModel); err != nil {
		slog.Warn("knowledge retrieval failed", "err", err)
	} else {
		for _, f := range facts {
			known = append(known, f.Content)
		}
	}
	prepared, err := o.Context.Prepare(ctx, ag, attached.ThreadID, known)
	if err != nil {
		return err
	}
	// The budget depends on the model, and a fallback may have a different window.
	// Every request that is built is remembered, so the one that was actually sent (to the
	// primary or to a fallback) can be saved for the context inspector.
	type built struct {
		req provider.Request
		rep contextengine.Report
	}
	attempts := map[string]built{}
	lastTried := ""
	// Tool calls and their results from earlier rounds of this turn. They are kept only while the
	// turn runs; the stored history holds the final reply.
	var extra []provider.Message
	tool := o.delegateTool(ctx, ag, tk.Run().Depth)
	toolsOn := true
	mkReq := func(m registry.Model) provider.Request {
		req, rep := prepared.For(m)
		req.Model = m.Name
		switch {
		case tool != nil && toolsOn && m.Tools:
			req.Tools = []provider.ToolDef{*tool}
			req.System += delegateHint
			req.Messages = append(req.Messages, extra...)
		case len(extra) > 0: // this model cannot take tool messages
			req.Messages = append(req.Messages, flattenTools(extra)...)
		}
		attempts[m.ID], lastTried = built{req, rep}, m.ID
		return req
	}
	saveContext := func(modelID string, fallback bool) {
		b, ok := attempts[modelID]
		if !ok {
			return
		}
		snap := conversation.ContextSnapshot{
			MessageID: user.ID, AgentID: ag.ID, CreatedAt: time.Now().UTC(), Model: modelID, Fallback: fallback,
			ThreadID: attached.ThreadID, Outcome: attached.Decision.Outcome, Parents: attached.Decision.Parents,
			Degraded: attached.Decision.Degraded, System: b.req.System, Stats: b.rep,
		}
		if err := o.Store.SaveContext(context.WithoutCancel(ctx), snap); err != nil {
			slog.Warn("could not save the context snapshot", "err", err) // inspecting is optional: never fail the turn for it
		}
	}

	opened, err := o.Router.Open(ctx, ag, bd, mkReq)
	if err != nil {
		saveContext(lastTried, false)
		var u *router.Unable
		if errors.As(err, &u) {
			return o.unable(ctx, ag, bd, user, u.Reason, res, emit)
		}
		return err
	}
	res.Model, res.Fallback = opened.Model, opened.Fallback
	saveContext(opened.Model, opened.Fallback)

	var sb strings.Builder
	for round := 0; ; round++ {
		if round > 0 { // a later round: the model answers after a tool ran
			toolsOn = round < maxToolRounds
			if opened, err = o.Router.Open(ctx, ag, bd, mkReq); err != nil {
				if ctx.Err() != nil {
					err = ctx.Err()
				}
				return o.finish(ctx, ag, res.Model, user, sb.String(), conversation.StatusIncomplete, res, err)
			}
			res.Model, res.Fallback = opened.Model, opened.Fallback
		}
		var calls []provider.ToolCall
		var roundText strings.Builder
		if round > 0 && sb.Len() > 0 { // keep the rounds apart in what the user sees
			sb.WriteString("\n\n")
			emit(Event{Kind: EventToken, Token: "\n\n"})
		}
		// With the tool on offer, text from the first "{" is held back: a model may have written
		// the tool call as JSON text instead of making it.
		guard := tool != nil && toolsOn
		var hb holdback
		show := func(s string) {
			if s == "" {
				return
			}
			roundText.WriteString(s)
			sb.WriteString(s)
			emit(Event{Kind: EventToken, Token: s})
		}
		for ev := range opened.Events {
			if ev.Err != nil { // output already started, so this is a cut-off reply, not an outage
				show(hb.tail())
				return o.finish(ctx, ag, opened.Model, user, sb.String(), conversation.StatusIncomplete, res, ev.Err)
			}
			if ev.ToolCall != nil {
				calls = append(calls, *ev.ToolCall)
				continue
			}
			if guard {
				show(hb.push(ev.Token))
			} else {
				show(ev.Token)
			}
		}
		if err := ctx.Err(); err != nil { // cancelled mid-stream: keep the partial reply
			show(hb.tail())
			return o.finish(ctx, ag, opened.Model, user, sb.String(), conversation.StatusIncomplete, res, err)
		}
		if held := hb.tail(); held != "" {
			switch tc := textCalls(held); {
			case len(calls) == 0 && len(extra) == 0 && len(tc) > 0:
				// Nothing real was called and the model wrote the call as text: run it, and drop
				// the rest of the text, which is the model guessing the answer.
				calls = tc
				slog.Debug("recovered a delegate call written as text", "agent", ag.Name)
			case len(tc) > 0 || len(extra) > 0:
				show(scrub(held))
			default:
				show(held)
			}
		}
		if len(calls) == 0 || round >= maxToolRounds {
			break
		}
		extra = append(extra, provider.Message{Role: provider.RoleAssistant, Content: roundText.String(), ToolCalls: calls})
		for _, c := range calls {
			result := o.runTool(tk, ag, in, user, c, emit)
			extra = append(extra, provider.Message{Role: provider.RoleTool, ToolCallID: c.ID, ToolName: c.Name, Content: result})
			if ctx.Err() != nil {
				return o.finish(ctx, ag, opened.Model, user, sb.String(), conversation.StatusIncomplete, res, ctx.Err())
			}
		}
	}
	if err := o.finish(ctx, ag, opened.Model, user, sb.String(), conversation.StatusComplete, res, nil); err != nil {
		return err
	}
	emit(Event{Kind: EventDone, MessageID: res.ReplyID, Model: res.Model, Fallback: res.Fallback})
	o.maintainAsync(ag, bd, attached.ThreadID)
	if in.Source == "" { // a delegated task says nothing about the user, so nothing is learned from it
		o.learnAsync(ag, bd, msgID, text, res.Content)
	}
	return nil
}

// learnAsync extracts facts from the finished exchange in the background.
func (o *Orchestrator) learnAsync(ag agent.Agent, bd agent.Binding, messageID, userMsg, reply string) {
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := o.Knowledge.Learn(ctx, ag, bd, messageID, userMsg, reply); err != nil {
			slog.Warn("learning failed", "agent", ag.Name, "err", err)
		}
	}()
}

// maintainAsync refreshes the thread summary in the background after a reply.
func (o *Orchestrator) maintainAsync(ag agent.Agent, bd agent.Binding, threadID string) {
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := o.Maintain.Maybe(ctx, ag, bd, threadID); err != nil {
			slog.Warn("thread summary failed", "thread", threadID, "err", err)
		}
	}()
}

// unable records the system notice and reports that the agent could not serve.
// The notice is stored with role "notice", so it is never sent to a model later.
func (o *Orchestrator) unable(ctx context.Context, ag agent.Agent, bd agent.Binding, user conversation.Message,
	reason string, res *Result, emit func(Event)) error {
	text := fmt.Sprintf("Agent %s unable to serve request: underlying model %s is %s.", ag.Name, bd.Model, reason)
	notice := conversation.Message{
		ID: ids.New("msg"), AgentID: ag.ID, Role: conversation.RoleNotice, Content: text,
		Status: conversation.StatusComplete, ThreadID: user.ThreadID, ParentID: user.ID, CreatedAt: time.Now().UTC(),
	}
	if err := o.Store.AppendMessage(context.WithoutCancel(ctx), notice); err != nil {
		return err
	}
	res.Model, res.Fallback = "", false
	res.Status, res.Content = "unable_to_serve", text
	emit(Event{Kind: EventNotice, Text: text})
	return &UnableToServeError{Text: text}
}

// finish persists the assistant reply, attributed to the model that actually answered.
// cause is returned as the turn's error when non-nil.
func (o *Orchestrator) finish(ctx context.Context, ag agent.Agent, model string, user conversation.Message,
	content string, status conversation.Status, res *Result, cause error) error {
	reply := conversation.Message{
		ID: ids.New("msg"), AgentID: ag.ID, Role: conversation.RoleAssistant, Content: content,
		Model: model, Status: status, ThreadID: user.ThreadID, ParentID: user.ID, RunID: user.RunID, CreatedAt: time.Now().UTC(),
	}
	// Persist even if the request was cancelled.
	if err := o.Store.AppendMessage(context.WithoutCancel(ctx), reply); err != nil {
		return err
	}
	res.ReplyID, res.Model, res.Content, res.Status = reply.ID, model, content, string(status)
	return cause
}
