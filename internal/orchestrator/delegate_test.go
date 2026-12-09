package orchestrator_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"crux/internal/agent"
	"crux/internal/conversation"
	"crux/internal/orchestrator"
	"crux/internal/provider"
	"crux/internal/registry"
	"crux/internal/run"
	"crux/internal/store"
)

// toolModel is a scripted model that can call the delegate tool.
//   - A user message "please ask <agent>" makes it call delegate(agent, "xyz").
//   - "please loop via coder" makes it call delegate(coder, "loop"), and the task "loop" makes
//     coder call delegate(main, "again"): a cycle the orchestrator must refuse.
//   - After a tool result it answers "<name> got: <result>".
//   - Otherwise it answers "<name> done: <message>".
type toolModel struct {
	mu     sync.Mutex
	offers []bool // whether each request offered tools
}

func (m *toolModel) Name() string { return "tp" }
func (m *toolModel) Capabilities(string) provider.Capabilities {
	return provider.Capabilities{ContextWindow: 8192, Tools: true}
}
func (m *toolModel) CountTokens(context.Context, string, provider.Request) (int, error) {
	return 0, nil
}
func (m *toolModel) Stream(_ context.Context, req provider.Request) (<-chan provider.Event, error) {
	m.mu.Lock()
	m.offers = append(m.offers, len(req.Tools) > 0)
	m.mu.Unlock()
	name := strings.Fields(req.System + " ")[0] // the persona starts with the agent's name
	last := req.Messages[len(req.Messages)-1]
	ch := make(chan provider.Event, 4)
	defer close(ch)
	switch {
	case last.Role == provider.RoleTool:
		ch <- provider.Event{Token: name + " got: " + last.Content}
	case len(req.Tools) > 0 && strings.HasPrefix(last.Content, "please ask "):
		args, _ := json.Marshal(map[string]string{"agent": strings.TrimPrefix(last.Content, "please ask "), "task": "xyz"})
		ch <- provider.Event{Token: "Asking."}
		ch <- provider.Event{ToolCall: &provider.ToolCall{ID: "c1", Name: "delegate", Arguments: args}}
	case len(req.Tools) > 0 && last.Content == "please write the call":
		// A small model writes the call as JSON text (here with a closing brace missing) and then
		// invents the other agent's answer.
		ch <- provider.Event{Token: "I will ask. "}
		ch <- provider.Event{Token: `{"type":"function","function":{"name":"delegate","parameters":{"agent":"coder","task":"xyz"}}`}
		ch <- provider.Event{Token: "\nResponse from coder: made up"}
	case len(req.Tools) > 0 && last.Content == "please loop via coder":
		ch <- provider.Event{ToolCall: &provider.ToolCall{ID: "c1", Name: "delegate", Arguments: json.RawMessage(`{"agent":"coder","task":"loop"}`)}}
	case len(req.Tools) > 0 && last.Content == "loop":
		ch <- provider.Event{ToolCall: &provider.ToolCall{ID: "c2", Name: "delegate", Arguments: json.RawMessage(`{"agent":"main","task":"again"}`)}}
	default:
		ch <- provider.Event{Token: name + " done: " + last.Content}
	}
	return ch, nil
}

// delegationSetup creates main (delegating, allowed to ask coder) and coder, both on toolModel.
func delegationSetup(t *testing.T, mainDelegation agent.Delegation) (*orchestrator.Orchestrator, store.Store, agent.Agent, agent.Agent, *toolModel) {
	t.Helper()
	o, st := setup(t)
	ctx := context.Background()
	tm := &toolModel{}
	o.Router.Build.Override = func(rp registry.Provider) provider.Provider {
		if rp.Name == "tp" {
			return tm
		}
		return nil
	}
	if err := st.UpsertProvider(ctx, registry.Provider{Name: "tp", Type: "stub", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertModel(ctx, registry.Model{ID: "tp/m", Provider: "tp", Name: "m", ContextWindow: 8192, Tools: true, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	mainAg, _, _ := st.DefaultAgent(ctx)
	if err := st.SetBindingModel(ctx, mainAg.ID, "tp/m"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPersona(ctx, mainAg.ID, "main the general agent"); err != nil {
		t.Fatal(err)
	}
	coder := agent.Agent{ID: "agt_coder", Name: "coder", Persona: "coder writes code", CreatedAt: time.Now()}
	if err := st.CreateAgent(ctx, coder, agent.Binding{AgentID: coder.ID, Model: "tp/m", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail}); err != nil {
		t.Fatal(err)
	}
	if mainDelegation.Allow != nil || mainDelegation.Enabled {
		for i, id := range mainDelegation.Allow {
			if id == "coder" {
				mainDelegation.Allow[i] = coder.ID
			}
		}
		if err := st.SetDelegation(ctx, mainAg.ID, mainDelegation); err != nil {
			t.Fatal(err)
		}
	}
	mainAg, _, _ = st.GetAgent(ctx, mainAg.ID)
	return o, st, mainAg, coder, tm
}

func TestAgentDelegatesToAnAllowedAgent(t *testing.T) {
	o, st, mainAg, coder, _ := delegationSetup(t, agent.Delegation{Enabled: true, Allow: []string{"coder"}})
	ctx := context.Background()
	evs, emit := collect()
	res, err := o.Ask(ctx, "please ask coder", emit)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Asking.\n\nmain got: Reply from coder:\ncoder done: xyz"; res.Content != want || res.Status != "complete" {
		t.Errorf("content = %q (%s), want %q", res.Content, res.Status, want)
	}
	var sawDelegate bool
	for _, e := range *evs {
		sawDelegate = sawDelegate || (e.Kind == orchestrator.EventDelegate && e.Agent == "coder" && e.RunID != "")
	}
	if !sawDelegate {
		t.Errorf("the caller's stream should announce the delegation: %+v", *evs)
	}

	parent, _ := st.GetRun(ctx, res.RunID)
	kids, _ := st.ListRuns(ctx, run.Filter{ParentRunID: res.RunID})
	if parent.Status != run.Done || len(kids) != 1 {
		t.Fatalf("parent %+v, children %+v", parent, kids)
	}
	k := kids[0]
	if k.Status != run.Done || k.AgentID != coder.ID || k.Requester != "agent:"+mainAg.ID || k.Depth != 1 || k.Task != "xyz" ||
		k.InputMessageID == "" || k.OutputMessageID == "" {
		t.Errorf("child run = %+v", k)
	}

	// coder's chat shows the task, labelled with who sent it, and its reply.
	msgs, _ := st.RecentMessages(ctx, coder.ID, 10, true)
	if len(msgs) != 2 || msgs[0].Content != "xyz" || msgs[0].Source != "agent:"+mainAg.ID || msgs[0].RunID != k.ID ||
		msgs[1].Content != "coder done: xyz" || msgs[1].RunID != k.ID {
		t.Errorf("coder's chat = %+v", msgs)
	}
	// main's chat has a note about what it handed off, which never reaches a model.
	mm, _ := st.RecentMessages(ctx, mainAg.ID, 10, true)
	var notes int
	for _, m := range mm {
		if m.Role == conversation.RoleNotice && m.RunID == k.ID && strings.Contains(m.Content, "Asked agent coder") {
			notes++
		}
	}
	if notes != 1 {
		t.Errorf("main's chat should hold one note about the delegation: %+v", mm)
	}
	// Nothing is learned from a delegated task.
	o.Wait()
	if facts, _ := st.ListFacts(ctx, coder.ID); len(facts) != 0 {
		t.Errorf("a delegated task must not create facts: %+v", facts)
	}
}

func TestDelegateCallWrittenAsTextIsRun(t *testing.T) {
	o, st, _, coder, _ := delegationSetup(t, agent.Delegation{Enabled: true, Allow: []string{"coder"}})
	ctx := context.Background()
	evs, emit := collect()
	res, err := o.Ask(ctx, "please write the call", emit)
	if err != nil {
		t.Fatal(err)
	}
	want := "I will ask. \n\nmain got: Reply from coder:\ncoder done: xyz"
	if res.Content != want {
		t.Errorf("content = %q, want %q (the invented answer must not appear)", res.Content, want)
	}
	if strings.Contains(res.Content, "made up") || strings.Contains(res.Content, `"function"`) {
		t.Errorf("text of the guess leaked: %q", res.Content)
	}
	kids, _ := st.ListRuns(ctx, run.Filter{ParentRunID: res.RunID})
	if len(kids) != 1 || kids[0].AgentID != coder.ID || kids[0].Status != run.Done {
		t.Errorf("the call written as text should start one run for coder: %+v", kids)
	}
	var streamed strings.Builder
	for _, e := range *evs {
		if e.Kind == orchestrator.EventToken {
			streamed.WriteString(e.Token)
		}
	}
	if streamed.String() != want {
		t.Errorf("streamed %q, want %q", streamed.String(), want)
	}
}

func TestDelegationIsOffOnlyWhenNotEnabled(t *testing.T) {
	o, _, _, _, tm := delegationSetup(t, agent.Delegation{})
	res, err := o.Ask(context.Background(), "please ask coder", func(orchestrator.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if res.Content != "main done: please ask coder" {
		t.Errorf("content = %q", res.Content)
	}
	for _, offered := range tm.offers {
		if offered {
			t.Error("an agent that cannot delegate must not be offered the tool")
		}
	}
}

func askAsync(o *orchestrator.Orchestrator, text string) (func() (*orchestrator.Result, error), *[]orchestrator.Event) {
	var res *orchestrator.Result
	var err error
	var mu sync.Mutex
	var evs []orchestrator.Event
	done := make(chan struct{})
	go func() {
		defer close(done)
		res, err = o.Ask(context.Background(), text, func(e orchestrator.Event) { mu.Lock(); evs = append(evs, e); mu.Unlock() })
	}()
	return func() (*orchestrator.Result, error) { <-done; return res, err }, &evs
}

func waitForRun(t *testing.T, st store.Store, status run.Status) run.Run {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rs, _ := st.ListRuns(context.Background(), run.Filter{Statuses: []run.Status{status}})
		if len(rs) == 1 {
			return rs[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("no run reached %s", status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDelegationOffTheAllowlistWaitsForApproval(t *testing.T) {
	o, st, _, _, _ := delegationSetup(t, agent.Delegation{Enabled: true}) // allowed to delegate, but to nobody
	result, _ := askAsync(o, "please ask coder")
	pending := waitForRun(t, st, run.AwaitingApproval)
	if pending.Task != "xyz" || !strings.HasPrefix(pending.Requester, "agent:") {
		t.Errorf("pending run = %+v", pending)
	}
	// The caller waits, and the target's chat has nothing yet.
	if parent, _ := st.GetRun(context.Background(), pending.ParentRunID); parent.Status != run.Waiting {
		t.Errorf("the caller should be waiting, got %s", parent.Status)
	}
	if err := o.Sched.Approve(pending.ID); err != nil {
		t.Fatal(err)
	}
	res, err := result()
	if err != nil || !strings.Contains(res.Content, "Reply from coder:\ncoder done: xyz") {
		t.Fatalf("after approval: %v %+v", err, res)
	}
}

func TestRejectedDelegationTellsTheModel(t *testing.T) {
	o, st, _, coder, _ := delegationSetup(t, agent.Delegation{Enabled: true})
	result, _ := askAsync(o, "please ask coder")
	pending := waitForRun(t, st, run.AwaitingApproval)
	if err := o.Sched.Reject(pending.ID); err != nil {
		t.Fatal(err)
	}
	res, err := result()
	if err != nil || !strings.Contains(res.Content, "The user declined to let you delegate to coder") {
		t.Fatalf("after rejection: %v %+v", err, res)
	}
	if msgs, _ := st.RecentMessages(context.Background(), coder.ID, 10, true); len(msgs) != 0 {
		t.Errorf("the rejected agent must have received nothing: %+v", msgs)
	}
}

func TestDelegationCycleIsRefused(t *testing.T) {
	// main asks coder to "loop"; coder's model then tries to ask main, which is already waiting.
	o, st, mainAg, coder, _ := delegationSetup(t, agent.Delegation{Enabled: true, Allow: []string{"coder"}})
	if err := st.SetDelegation(context.Background(), coder.ID, agent.Delegation{Enabled: true, Allow: []string{mainAg.ID}}); err != nil {
		t.Fatal(err)
	}
	res, err := o.Ask(context.Background(), "please loop via coder", func(orchestrator.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "coder got: Error: main is already waiting on this request") {
		t.Errorf("coder should have been told the loop is refused: %q", res.Content)
	}
	kids, _ := st.ListRuns(context.Background(), run.Filter{AgentID: mainAg.ID})
	if len(kids) != 1 {
		t.Errorf("no run for main may be created by the refused delegation: %+v", kids)
	}
}
