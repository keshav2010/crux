package orchestrator_test

// Evaluation harness for the context engine (M3). It drives long conversations through the
// whole turn pipeline against a small-context "model" that records exactly what it is sent, and
// checks the properties the roadmap requires: the token budget is never exceeded, and key
// facts survive summarisation.
//
// What this does NOT measure is how well a real LLM summarises. The scripted model keeps lines
// that start with "FACT:" when asked to summarise, standing in for a good summariser; the second
// scenario shows that facts still survive when the model's summary fails altogether.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"crux/internal/bootstrap"
	"crux/internal/contextengine"
	"crux/internal/embedding"
	"crux/internal/orchestrator"
	"crux/internal/provider"
	"crux/internal/providers"
	"crux/internal/registry"
	"crux/internal/store/sqlite"
)

const (
	evalWindow  = 1200
	evalReserve = 300 // what the engine keeps free for the reply at this window
)

// recorder is a scripted model: it records every chat request and, when asked to summarise,
// keeps the FACT lines it is shown.
type recorder struct {
	mu          sync.Mutex
	chats       []provider.Request
	failSummary bool
}

func (r *recorder) Name() string { return "rec" }
func (r *recorder) Capabilities(string) provider.Capabilities {
	return provider.Capabilities{ContextWindow: evalWindow}
}
func (r *recorder) CountTokens(context.Context, string, provider.Request) (int, error) { return 0, nil }

func (r *recorder) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	isSummary := strings.HasPrefix(req.System, "You maintain a concise running summary")
	reply := "ok."
	if isSummary {
		if r.failSummary {
			return nil, errors.New("summary model unavailable") // permanent, not retried
		}
		seen := map[string]bool{}
		var facts []string
		for _, line := range strings.Split(req.Messages[0].Content, "\n") {
			for _, part := range strings.Split(line, "FACT:") {
				if strings.Contains(line, "FACT:") && part != line {
					f := "FACT:" + strings.TrimSpace(strings.SplitN(part, "Please", 2)[0])
					if !seen[f] {
						seen[f] = true
						facts = append(facts, f)
					}
				}
			}
		}
		reply = strings.Join(facts, "\n")
		if reply == "" {
			reply = "nothing notable"
		}
	} else {
		r.mu.Lock()
		cp := req
		cp.Messages = append([]provider.Message(nil), req.Messages...)
		r.chats = append(r.chats, cp)
		r.mu.Unlock()
	}
	ch := make(chan provider.Event, 1)
	ch <- provider.Event{Token: reply}
	close(ch)
	return ch, nil
}

func newEval(t *testing.T, failSummary bool) (*orchestrator.Orchestrator, *recorder, func(string)) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, _, err := bootstrap.Init(ctx, st, "main", "You are a helpful assistant."); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{failSummary: failSummary}
	b := providers.NewBuilder(nil)
	b.Override = func(rp registry.Provider) provider.Provider {
		if rp.Name == "rec" {
			return rec
		}
		return nil
	}
	o := orchestrator.New(st, b)
	t.Cleanup(o.Wait) // background summaries must finish before the store closes
	o.Router.Build = b
	o.Router.Cfg.Backoff = 0
	o.Embeddings.Build = b

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.UpsertProvider(ctx, registry.Provider{Name: "rec", Type: "stub"}))
	must(st.UpsertModel(ctx, registry.Model{ID: "rec/small", Provider: "rec", Name: "small", ContextWindow: evalWindow}))
	main, _, _ := st.GetAgent(ctx, "main")
	must(st.SetBindingModel(ctx, main.ID, "rec/small"))
	must(o.Embeddings.Save(ctx, embedding.Config{Provider: "stub", Model: "hash"}))
	// One conversation: always continue the single thread, so the test isolates the context
	// engine (threading has its own tests).
	o.Threads.Cfg.ContinueThreshold, o.Threads.Cfg.JoinThreshold = -1, 2

	ask := func(msg string) {
		t.Helper()
		if _, err := o.Ask(ctx, msg, func(orchestrator.Event) {}); err != nil {
			t.Fatalf("ask %q: %v", msg, err)
		}
	}
	return o, rec, ask
}

func promptText(r provider.Request) string {
	var sb strings.Builder
	sb.WriteString(r.System)
	for _, m := range r.Messages {
		sb.WriteString("\n" + m.Content)
	}
	return sb.String()
}

func promptTokens(r provider.Request) int {
	n := contextengine.Tokens(r.System)
	for _, m := range r.Messages {
		n += contextengine.Tokens(m.Content) + 4
	}
	return n
}

func runLongConversation(ask func(string), o *orchestrator.Orchestrator) {
	ask("FACT: the project codename is Zephyr and the budget is 4200 euros. Please acknowledge.")
	for i := 0; i < 60; i++ {
		ask(fmt.Sprintf("Filler message number %d about nothing in particular, so please just reply briefly and move on.", i))
		if i%10 == 9 {
			o.Wait() // let background summaries catch up, as they would between real messages
		}
	}
	o.Wait()
	ask("What is the project codename and the budget?")
}

func TestEvalLongConversationStaysInBudgetAndKeepsFacts(t *testing.T) {
	o, rec, ask := newEval(t, false)
	runLongConversation(ask, o)

	// 1. The token budget is never exceeded, however long the conversation gets.
	limit := evalWindow - evalReserve
	for i, req := range rec.chats {
		if n := promptTokens(req); n > limit {
			t.Fatalf("request %d used %d tokens, limit %d", i, n, limit)
		}
	}
	if len(rec.chats) != 62 {
		t.Fatalf("recorded %d chat requests, want 62", len(rec.chats))
	}

	// 2. The fact stated in the very first message survives 60 further messages.
	final := promptText(rec.chats[len(rec.chats)-1])
	for _, fact := range []string{"Zephyr", "4200 euros"} {
		if !strings.Contains(final, fact) {
			t.Errorf("the final prompt lost %q:\n%s", fact, final)
		}
	}
	if !strings.Contains(rec.chats[len(rec.chats)-1].System, "Earlier in this conversation") {
		t.Error("a long conversation should reach the model as a summary plus recent messages")
	}
	if !rec.chats[len(rec.chats)-1].CacheSystem {
		t.Error("the stable system prompt is marked for prompt caching")
	}

	// 3. The summary is a rebuildable cache: the raw messages are all still stored.
	ctx := context.Background()
	main, _, _ := o.Store.GetAgent(ctx, "main")
	threads, _ := o.Store.ListThreads(ctx, main.ID, 10)
	if len(threads) != 1 || !strings.Contains(threads[0].Summary, "Zephyr") {
		t.Fatalf("one thread with a summary holding the fact, got %+v", threads)
	}
	msgs, _ := o.Store.RecentMessages(ctx, main.ID, 1000, true)
	if len(msgs) != 2*62 {
		t.Errorf("raw history must stay complete: %d messages stored, want %d", len(msgs), 2*62)
	}
}

func TestEvalFactsSurviveWhenTheSummaryModelFails(t *testing.T) {
	o, rec, ask := newEval(t, true)
	runLongConversation(ask, o)

	final := promptText(rec.chats[len(rec.chats)-1])
	for _, fact := range []string{"Zephyr", "4200 euros"} {
		if !strings.Contains(final, fact) {
			t.Errorf("with the extractive fallback the prompt lost %q:\n%s", fact, final)
		}
	}
	limit := evalWindow - evalReserve
	for i, req := range rec.chats {
		if n := promptTokens(req); n > limit {
			t.Fatalf("request %d used %d tokens, limit %d", i, n, limit)
		}
	}
}
