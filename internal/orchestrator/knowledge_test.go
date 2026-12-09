package orchestrator_test

// M4 acceptance: facts learned in one conversation are used later, are scoped to the agent that
// learned them, and can be reviewed and deleted.

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"crux/internal/agent"
	"crux/internal/bootstrap"
	"crux/internal/embedding"
	"crux/internal/orchestrator"
	"crux/internal/provider"
	"crux/internal/providers"
	"crux/internal/registry"
	"crux/internal/store/sqlite"
)

// factModel is a scripted model: asked to extract facts it returns JSON for the allergy
// statement, otherwise it records the chat request and answers "ok.".
type factModel struct {
	mu    sync.Mutex
	chats []provider.Request
}

func (m *factModel) Name() string { return "fm" }
func (m *factModel) Capabilities(string) provider.Capabilities {
	return provider.Capabilities{ContextWindow: 8192}
}
func (m *factModel) CountTokens(context.Context, string, provider.Request) (int, error) {
	return 0, nil
}
func (m *factModel) Stream(_ context.Context, req provider.Request) (<-chan provider.Event, error) {
	reply := "ok."
	switch {
	case strings.HasPrefix(req.System, "You extract durable facts"):
		reply = "[]"
		if strings.Contains(req.Messages[0].Content, "allergic to peanuts") {
			reply = `Here: [{"fact":"The user is allergic to peanuts","confidence":0.9,"replaces":null}]`
		}
	case strings.HasPrefix(req.System, "You maintain a concise running summary"):
		reply = "summary"
	default:
		m.mu.Lock()
		m.chats = append(m.chats, req)
		m.mu.Unlock()
	}
	ch := make(chan provider.Event, 1)
	ch <- provider.Event{Token: reply}
	close(ch)
	return ch, nil
}

func (m *factModel) lastSystem() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.chats[len(m.chats)-1].System
}

func TestM4FactsAreLearnedUsedScopedAndDeletable(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, _, err := bootstrap.Init(ctx, st, "main", ""); err != nil {
		t.Fatal(err)
	}
	fm := &factModel{}
	b := providers.NewBuilder(nil)
	b.Override = func(rp registry.Provider) provider.Provider {
		if rp.Name == "fm" {
			return fm
		}
		return nil
	}
	o := orchestrator.New(st, b)
	t.Cleanup(o.Wait)
	o.Router.Build, o.Embeddings.Build = b, b
	o.Router.Cfg.Backoff = 0

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.UpsertProvider(ctx, registry.Provider{Name: "fm", Type: "stub"}))
	must(st.UpsertModel(ctx, registry.Model{ID: "fm/m", Provider: "fm", Name: "m", ContextWindow: 8192}))
	for _, name := range []string{"main", "coder"} {
		if name == "coder" {
			a := agent.Agent{ID: "agt_coder", Name: "coder", Persona: "You write code."}
			must(st.CreateAgent(ctx, a, agent.Binding{AgentID: a.ID, Model: "fm/m", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail}))
			continue
		}
		main, _, _ := st.GetAgent(ctx, "main")
		must(st.SetBindingModel(ctx, main.ID, "fm/m"))
	}
	must(o.Embeddings.Save(ctx, embedding.Config{Provider: "stub", Model: "hash"}))

	ask := func(msg string) {
		t.Helper()
		if _, err := o.Ask(ctx, msg, func(orchestrator.Event) {}); err != nil {
			t.Fatalf("ask %q: %v", msg, err)
		}
		o.Wait()
	}
	const question = "Is this peanuts snack safe given allergic"

	// 1. Nothing is known yet.
	ask(question)
	if strings.Contains(fm.lastSystem(), "What you know about the user") {
		t.Fatal("no facts yet, so the context must not claim any")
	}

	// 2. The user mentions something about themselves; the agent learns it in the background.
	ask("I am allergic to peanuts, please remember that for later")
	main, _, _ := st.GetAgent(ctx, "main")
	facts, _ := o.Knowledge.List(ctx, main.ID)
	if len(facts) != 1 || facts[0].Content != "The user is allergic to peanuts" || facts[0].Source != "learned" {
		t.Fatalf("learned facts = %+v", facts)
	}

	// 3. A later, unrelated-in-thread question gets the fact in its context.
	ask(question)
	sys := fm.lastSystem()
	if !strings.Contains(sys, "What you know about the user:\n- The user is allergic to peanuts") {
		t.Errorf("the learned fact should reach the model:\n%s", sys)
	}

	// 4. Another agent did not learn it, so it does not know it.
	ask("@agent:coder " + question)
	if strings.Contains(fm.lastSystem(), "allergic to peanuts") {
		t.Errorf("knowledge is scoped per agent, but coder received it:\n%s", fm.lastSystem())
	}

	// 5. The user can edit it, and the edit is what the model sees.
	if _, err := o.Knowledge.Edit(ctx, facts[0].ID, "The user is allergic to peanuts sesame"); err != nil {
		t.Fatal(err)
	}
	ask(question)
	if !strings.Contains(fm.lastSystem(), "peanuts sesame") {
		t.Errorf("the edited fact should be used:\n%s", fm.lastSystem())
	}

	// 6. And delete it: it is gone from the next context.
	if err := o.Knowledge.Delete(ctx, facts[0].ID); err != nil {
		t.Fatal(err)
	}
	ask(question)
	if strings.Contains(fm.lastSystem(), "allergic to peanuts") {
		t.Errorf("a deleted fact must not be used:\n%s", fm.lastSystem())
	}
}
