package orchestrator_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crux/internal/agent"
	"crux/internal/bootstrap"
	"crux/internal/conversation"
	"crux/internal/orchestrator"
	"crux/internal/run"
	"crux/internal/store"
	"crux/internal/store/sqlite"
)

func setup(t *testing.T) (*orchestrator.Orchestrator, store.Store) {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, _, err := bootstrap.Init(context.Background(), st, "main", ""); err != nil {
		t.Fatal(err)
	}
	o := orchestrator.New(st, nil)
	t.Cleanup(o.Wait) // background work must finish before the store closes
	o.Router.Cfg.Backoff = 0
	return o, st
}

func collect() (*[]orchestrator.Event, func(orchestrator.Event)) {
	var evs []orchestrator.Event
	return &evs, func(e orchestrator.Event) { evs = append(evs, e) }
}

func TestAskStreamsAndPersists(t *testing.T) {
	o, st := setup(t)
	evs, emit := collect()

	res, err := o.Ask(context.Background(), "hello world", emit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Content != "echo: hello world" || res.Status != "complete" || res.Agent != "main" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Model != "stub/echo" {
		t.Errorf("Model = %q, want stub/echo", res.Model)
	}
	if (*evs)[0].Kind != orchestrator.EventMeta || (*evs)[len(*evs)-1].Kind != orchestrator.EventDone {
		t.Errorf("events should start with meta and end with done: %+v", *evs)
	}

	ag, _, _ := st.DefaultAgent(context.Background())
	msgs, err := st.RecentMessages(context.Background(), ag.ID, 10, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Role != conversation.RoleUser || msgs[1].Role != conversation.RoleAssistant {
		t.Fatalf("expected user then assistant, got %+v", msgs)
	}
	if msgs[1].ParentID != msgs[0].ID || msgs[1].Model != "stub/echo" {
		t.Errorf("assistant message should have the user message as parent and record the model: %+v", msgs[1])
	}
	if msgs[0].Content != "hello world" {
		t.Errorf("user content must be stored exactly as written, got %q", msgs[0].Content)
	}
}

func TestLeadingMentionRoutesAndReferencesAreRecorded(t *testing.T) {
	o, st := setup(t)
	ctx := context.Background()
	coder := agent.Agent{ID: "agt_coder", Name: "coder"}
	if err := st.CreateAgent(ctx, coder, agent.Binding{AgentID: coder.ID, Model: "stub/echo", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail}); err != nil {
		t.Fatal(err)
	}

	_, emit := collect()
	res, err := o.Ask(ctx, "@agent:coder fix this", emit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Agent != "coder" {
		t.Fatalf("routed to %q, want coder", res.Agent)
	}

	// An inline mention stays with the default agent and is recorded as a reference.
	res, err = o.Ask(ctx, "hi, could u check with @agent:coder? and @agent:ghost", emit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Agent != "main" {
		t.Fatalf("inline mention must not route; got %q", res.Agent)
	}
	main, _, _ := st.GetAgent(ctx, "main")
	msgs, _ := st.RecentMessages(ctx, main.ID, 10, true)
	user := msgs[len(msgs)-2]
	if len(user.Mentions) != 1 || user.Mentions[0] != "agt_coder" {
		t.Errorf("only existing agents are recorded as references, got %v", user.Mentions)
	}
}

func TestUnknownLeadingMentionIsAnError(t *testing.T) {
	o, _ := setup(t)
	_, emit := collect()
	_, err := o.Ask(context.Background(), "@agent:ghost hello", emit)
	var unknown *orchestrator.UnknownAgentError
	if !errors.As(err, &unknown) || unknown.Ref != "ghost" {
		t.Fatalf("want UnknownAgentError for ghost, got %v", err)
	}
}

func TestNoDefaultAgent(t *testing.T) {
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	o := orchestrator.New(st, nil)
	_, emit := collect()
	if _, err := o.Ask(context.Background(), "hi", emit); !errors.Is(err, orchestrator.ErrNoDefaultAgent) {
		t.Fatalf("want ErrNoDefaultAgent, got %v", err)
	}
}

func TestUnableToServeStoresNoticeAndKeepsItOutOfContext(t *testing.T) {
	o, st := setup(t)
	ctx := context.Background()
	ag, _, _ := st.DefaultAgent(ctx)

	// Rebind the default agent to the always-failing model.
	down := agent.Agent{ID: "agt_down", Name: "down"}
	if err := st.CreateAgent(ctx, down, agent.Binding{AgentID: down.ID, Model: "stub/down", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail}); err != nil {
		t.Fatal(err)
	}
	_ = ag

	evs, emit := collect()
	res, err := o.Ask(ctx, "@agent:down are you there?", emit)
	var unable *orchestrator.UnableToServeError
	if !errors.As(err, &unable) {
		t.Fatalf("want UnableToServeError, got %v", err)
	}
	want := "Agent down unable to serve request: underlying model stub/down is unreachable."
	if unable.Text != want || res.Status != "unable_to_serve" {
		t.Errorf("notice = %q (status %q), want %q", unable.Text, res.Status, want)
	}
	if last := (*evs)[len(*evs)-1]; last.Kind != orchestrator.EventNotice {
		t.Errorf("last event should be a notice, got %+v", last)
	}

	// The user message and the notice are both persisted...
	all, _ := st.RecentMessages(ctx, down.ID, 10, true)
	if len(all) != 2 || all[0].Role != conversation.RoleUser || all[1].Role != conversation.RoleNotice {
		t.Fatalf("expected user message then notice, got %+v", all)
	}
	// ...but the notice is excluded from model context.
	ctxMsgs, _ := st.RecentMessages(ctx, down.ID, 10, false)
	if len(ctxMsgs) != 1 || strings.Contains(ctxMsgs[0].Content, "unable to serve") {
		t.Errorf("notice must not be in model context: %+v", ctxMsgs)
	}
}

func TestRemovedModelGivesRemovedNotice(t *testing.T) {
	o, st := setup(t)
	ctx := context.Background()
	ghost := agent.Agent{ID: "agt_ghost", Name: "ghost"}
	if err := st.CreateAgent(ctx, ghost, agent.Binding{AgentID: ghost.ID, Model: "stub/missing", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail}); err != nil {
		t.Fatal(err)
	}
	_, emit := collect()
	_, err := o.Ask(ctx, "@agent:ghost hi", emit)
	if err == nil || !strings.Contains(err.Error(), "stub/missing is removed") {
		t.Fatalf("want a removed notice, got %v", err)
	}
}

func TestEmptyMessage(t *testing.T) {
	o, _ := setup(t)
	_, emit := collect()
	if _, err := o.Ask(context.Background(), "   ", emit); !errors.Is(err, orchestrator.ErrEmptyMessage) {
		t.Fatalf("want ErrEmptyMessage, got %v", err)
	}
}

func TestTurnSavesTheContextItSent(t *testing.T) {
	o, st := setup(t)
	ctx := context.Background()
	if _, err := o.Ask(ctx, "my favourite colour is green", func(orchestrator.Event) {}); err != nil {
		t.Fatal(err)
	}
	res, err := o.Ask(ctx, "what did I just say?", func(orchestrator.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := st.GetContext(ctx, res.UserMessageID)
	if err != nil {
		t.Fatalf("the turn should have a saved context: %v", err)
	}
	if snap.Model != "stub/echo" || snap.Outcome == "" || snap.ThreadID == "" {
		t.Errorf("snapshot should name the model and where the message was placed: %+v", snap)
	}
	if snap.System == "" || len(snap.Stats.Parts) == 0 || snap.Stats.Parts[0].Kind != "persona" {
		t.Errorf("snapshot should hold the system prompt and its parts: %+v", snap)
	}
	var sawEarlier, sawLatest bool
	for _, m := range snap.Stats.Messages {
		sawEarlier = sawEarlier || strings.Contains(m.Content, "favourite colour is green")
		sawLatest = sawLatest || (m.ID == res.UserMessageID && m.Role == "user")
		if m.Tokens <= 0 || (m.Source != "thread" && m.Source != "safety") {
			t.Errorf("each message needs tokens and a source: %+v", m)
		}
	}
	if !sawEarlier || !sawLatest {
		t.Errorf("the saved context should include the earlier message and the new one: %+v", snap.Stats.Messages)
	}
	if st := snap.Stats; st.Window <= 0 || st.Budget <= 0 || st.UsedTokens <= 0 || st.UsedTokens > st.Budget {
		t.Errorf("stats should show the window, budget and a use within it: %+v", st)
	}
}

func TestEveryTurnIsARun(t *testing.T) {
	o, st := setup(t)
	ctx := context.Background()
	res, err := o.Ask(ctx, "hello", func(orchestrator.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.GetRun(ctx, res.RunID)
	if err != nil {
		t.Fatalf("the turn should have a run: %v", err)
	}
	if r.Status != run.Done || r.Requester != run.RequesterUser || r.InputMessageID != res.UserMessageID ||
		r.OutputMessageID != res.ReplyID || r.StartedAt == nil || r.FinishedAt == nil {
		t.Errorf("run = %+v, result = %+v", r, res)
	}
}

func TestFailedTurnFailsItsRun(t *testing.T) {
	o, st := setup(t)
	ctx := context.Background()
	ag, _, _ := st.DefaultAgent(ctx)
	if err := st.SetBindingModel(ctx, ag.ID, "stub/down"); err != nil {
		t.Fatal(err)
	}
	res, err := o.Ask(ctx, "hello", func(orchestrator.Event) {})
	var unable *orchestrator.UnableToServeError
	if !errors.As(err, &unable) {
		t.Fatalf("err = %v", err)
	}
	r, _ := st.GetRun(ctx, res.RunID)
	if r.Status != run.Failed || r.Error == "" {
		t.Errorf("run = %+v", r)
	}
}

func TestBusyAgentQueuesAndCancelKeepsThePartialReply(t *testing.T) {
	o, st := setup(t)
	ctx := context.Background()

	started := make(chan string, 1)
	var res1 *orchestrator.Result
	var err1 error
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		res1, err1 = o.Ask(ctx, strings.Repeat("alpha ", 2000), func(e orchestrator.Event) {
			if e.Kind == orchestrator.EventMeta {
				started <- e.RunID
			}
		})
	}()
	run1 := <-started

	evs2, emit2 := collect()
	var res2 *orchestrator.Result
	var err2 error
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		res2, err2 = o.Ask(ctx, "second", emit2)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		q, _ := st.ListRuns(ctx, run.Filter{Statuses: []run.Status{run.Queued}})
		if len(q) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the second turn should be queued while the first runs")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := o.Sched.Cancel(ctx, run1); err != nil {
		t.Fatal(err)
	}
	<-done1
	<-done2

	if !errors.Is(err1, context.Canceled) || res1.Status != "incomplete" {
		t.Errorf("cancelled turn: err=%v result=%+v", err1, res1)
	}
	if err2 != nil || res2.Content != "echo: second" {
		t.Errorf("queued turn: err=%v result=%+v", err2, res2)
	}
	r1, _ := st.GetRun(ctx, run1)
	r2, _ := st.GetRun(ctx, res2.RunID)
	if r1.Status != run.Cancelled || r1.Error != "cancelled by user" || r1.OutputMessageID != res1.ReplyID {
		t.Errorf("first run = %+v", r1)
	}
	if r2.Status != run.Done {
		t.Errorf("second run = %+v", r2)
	}
	if first := (*evs2)[0]; first.Kind != orchestrator.EventQueued || first.Ahead != 1 {
		t.Errorf("the queued turn should first report 1 ahead: %+v", *evs2)
	}
	ag, _, _ := st.DefaultAgent(ctx)
	msgs, _ := st.RecentMessages(ctx, ag.ID, 10, true)
	if len(msgs) != 4 || msgs[1].Status != conversation.StatusIncomplete || msgs[1].Content == "" || msgs[3].Content != "echo: second" {
		t.Errorf("history should be: question, partial reply, second question, its reply: %+v", msgs)
	}
}
