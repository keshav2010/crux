package knowledge_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"crux/internal/agent"
	"crux/internal/fact"
	"crux/internal/knowledge"
	"crux/internal/provider/stub"
	"crux/internal/store"
	"crux/internal/store/sqlite"
)

// lexical embeds with the stub's bag-of-words hash, normalised.
type lexical struct{ stub *stub.Stub }

func (l lexical) Embed(ctx context.Context, text string) ([]float32, string, error) {
	vs, _ := l.stub.Embed(ctx, "", []string{text})
	v := vs[0]
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n > 0 {
		for i := range v {
			v[i] /= float32(sqrt(n))
		}
	}
	return v, "stub/hash", nil
}

func sqrt(f float64) float64 {
	z := f
	for i := 0; i < 30; i++ {
		z = (z + f/z) / 2
	}
	return z
}

// scripted returns fixed candidates and records what it was shown.
type scripted struct {
	cands   []knowledge.Candidate
	err     error
	calls   int
	related []fact.Fact
}

func (s *scripted) Extract(_ context.Context, _ agent.Agent, _ agent.Binding, related []fact.Fact, _, _ string) ([]knowledge.Candidate, error) {
	s.calls++
	s.related = related
	return s.cands, s.err
}

type fixture struct {
	st  store.Store
	svc *knowledge.Service
	x   *scripted
	a   agent.Agent
	b   agent.Agent
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	mk := func(id, name string, def bool) agent.Agent {
		a := agent.Agent{ID: id, Name: name, IsDefault: def}
		if err := st.CreateAgent(context.Background(), a, agent.Binding{AgentID: id, Model: "m", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail}); err != nil {
			t.Fatal(err)
		}
		return a
	}
	x := &scripted{}
	return &fixture{st: st, svc: knowledge.New(st, lexical{stub.New("stub")}, x), x: x, a: mk("agt_a", "main", true), b: mk("agt_b", "coder", false)}
}

func (f *fixture) learn(msg string) error {
	return f.svc.Learn(context.Background(), f.a, agent.Binding{}, "msg_1", msg, "ok")
}

func (f *fixture) contents(agentID string) []string {
	facts, _ := f.svc.List(context.Background(), agentID)
	var out []string
	for _, x := range facts {
		out = append(out, x.Content)
	}
	return out
}

func TestLearnStoresAutomaticallyScopedToTheAgent(t *testing.T) {
	f := newFixture(t)
	f.x.cands = []knowledge.Candidate{
		{Fact: "The user is allergic to peanuts", Confidence: 0.9},
		{Fact: "The user maybe likes jazz", Confidence: 0.3}, // too unsure
		{Fact: "   ", Confidence: 0.9},                       // empty
	}
	if err := f.learn("I am allergic to peanuts so please remember that"); err != nil {
		t.Fatal(err)
	}
	got := f.contents("agt_a")
	if len(got) != 1 || got[0] != "The user is allergic to peanuts" {
		t.Fatalf("learned = %v", got)
	}
	if other := f.contents("agt_b"); len(other) != 0 {
		t.Errorf("facts are scoped to the agent that learned them, other agent has %v", other)
	}
	facts, _ := f.svc.List(context.Background(), "agt_a")
	if facts[0].Scope != "agent:agt_a" || facts[0].Source != fact.SourceLearned || facts[0].SourceMessageID != "msg_1" {
		t.Errorf("fact metadata = %+v", facts[0])
	}
}

func TestLearnSkipsMessagesThatCannotHoldAFact(t *testing.T) {
	f := newFixture(t)
	f.x.cands = []knowledge.Candidate{{Fact: "The user has a dog", Confidence: 1}}
	for _, msg := range []string{"What is the capital of France?", "ok", "Explain goroutines and channels in detail"} {
		if err := f.learn(msg); err != nil {
			t.Fatal(err)
		}
	}
	if f.x.calls != 0 {
		t.Errorf("no extraction call should be made for messages that never mention the user, got %d", f.x.calls)
	}
	if err := f.learn("I have a dog named Biscuit and my dog loves walks"); err != nil || f.x.calls != 1 {
		t.Errorf("a first-person message is extracted: calls=%d err=%v", f.x.calls, err)
	}
}

func TestDuplicatesAreNotStoredTwice(t *testing.T) {
	f := newFixture(t)
	f.x.cands = []knowledge.Candidate{{Fact: "The user lives in Lisbon", Confidence: 0.9}}
	f.learn("I live in Lisbon and I love it here")
	f.learn("I live in Lisbon these days, as I said")
	f.x.cands = []knowledge.Candidate{{Fact: "the user lives in lisbon", Confidence: 0.9}}
	f.learn("Remember that I live in Lisbon please")
	if got := f.contents("agt_a"); len(got) != 1 {
		t.Errorf("duplicates must collapse, got %v", got)
	}
}

func TestAnUpdateReplacesTheOldFactInPlace(t *testing.T) {
	f := newFixture(t)
	f.x.cands = []knowledge.Candidate{{Fact: "The user lives in Lisbon Portugal", Confidence: 0.9}}
	f.learn("I live in Lisbon Portugal and I love it here")
	old, _ := f.svc.List(context.Background(), "agt_a")

	f.x.cands = []knowledge.Candidate{{Fact: "The user lives in Berlin", Confidence: 0.9, Replaces: old[0].ID}}
	if err := f.learn("I now live in Berlin, no longer in Lisbon Portugal"); err != nil {
		t.Fatal(err)
	}
	if len(f.x.related) != 1 || f.x.related[0].Content != "The user lives in Lisbon Portugal" {
		t.Errorf("the extractor must be shown the related known facts, got %+v", f.x.related)
	}
	now, _ := f.svc.List(context.Background(), "agt_a")
	if len(now) != 1 || now[0].ID != old[0].ID || now[0].Content != "The user lives in Berlin" {
		t.Errorf("the fact should be updated in place: %+v", now)
	}

	// A replaces id that belongs to another agent is ignored: scopes never leak.
	other, _ := f.svc.Add(context.Background(), "agt_b", "The coder agent knows this")
	f.x.cands = []knowledge.Candidate{{Fact: "The user likes tea", Confidence: 0.9, Replaces: other.ID}}
	f.learn("I like tea in the morning and my favourite is green")
	if got, _ := f.st.GetFact(context.Background(), other.ID); got.Content != "The coder agent knows this" {
		t.Errorf("another agent's fact was overwritten: %+v", got)
	}
}

func TestExtractionFailureIsAnErrorNotACrash(t *testing.T) {
	f := newFixture(t)
	f.x.err = errors.New("model unavailable")
	if err := f.learn("I have a dog named Biscuit and my dog loves walks"); err == nil {
		t.Error("the error should be reported to the caller, which logs it")
	}
	if got := f.contents("agt_a"); len(got) != 0 {
		t.Errorf("nothing learned: %v", got)
	}
	f.svc.Cfg.Learn = false
	f.x.err = nil
	f.x.cands = []knowledge.Candidate{{Fact: "x", Confidence: 1}}
	f.learn("I have a dog named Biscuit and my dog loves walks")
	if got := f.contents("agt_a"); len(got) != 0 {
		t.Errorf("learning can be turned off: %v", got)
	}
}

func TestRetrieveReturnsRelevantFactsOfTheAgentOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.Add(ctx, "agt_a", "The user is allergic to peanuts and tree nuts")
	f.svc.Add(ctx, "agt_a", "The user prefers dark mode editors")
	f.svc.Add(ctx, "agt_b", "The user is allergic to shellfish allergy")

	emb := lexical{stub.New("stub")}
	vec, model, _ := emb.Embed(ctx, "Which snacks are safe given my peanuts allergic nuts situation")
	got, err := f.svc.Retrieve(ctx, "agt_a", vec, model)
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Content, "peanuts") {
		t.Fatalf("retrieved %+v, %v", got, err)
	}

	// Without a vector the most recent facts are returned.
	got, _ = f.svc.Retrieve(ctx, "agt_a", nil, "")
	if len(got) != 2 || !strings.Contains(got[0].Content, "dark mode") {
		t.Errorf("fallback = %+v", got)
	}
	// Vectors made by a different embedding model are not compared.
	got, _ = f.svc.Retrieve(ctx, "agt_a", vec, "other/model")
	if len(got) != 0 {
		t.Errorf("incomparable vectors must not match: %+v", got)
	}
}

func TestAddEditDelete(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	added, err := f.svc.Add(ctx, "agt_a", "  The user  plays   the cello ")
	if err != nil || added.Content != "The user plays the cello" || added.Source != fact.SourceUser || added.Confidence != 1 {
		t.Fatalf("Add = %+v, %v", added, err)
	}
	if _, err := f.svc.Add(ctx, "agt_a", "   "); !errors.Is(err, knowledge.ErrEmpty) {
		t.Errorf("empty fact: %v", err)
	}
	edited, err := f.svc.Edit(ctx, added.ID, "The user plays the violin")
	if err != nil || edited.Content != "The user plays the violin" || len(edited.Vector) == 0 {
		t.Fatalf("Edit = %+v, %v", edited, err)
	}
	// The edit is re-embedded, so it is retrievable by its new content.
	emb := lexical{stub.New("stub")}
	vec, model, _ := emb.Embed(ctx, "which instrument violin do I play")
	if got, _ := f.svc.Retrieve(ctx, "agt_a", vec, model); len(got) != 1 {
		t.Errorf("edited fact should be retrievable by new content: %+v", got)
	}
	if err := f.svc.Delete(ctx, added.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.GetFact(ctx, added.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleted fact still exists: %v", err)
	}
	if err := f.svc.Delete(ctx, added.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleting twice: %v", err)
	}
}

func TestParseCandidatesToleratesProseAndFences(t *testing.T) {
	out, err := knowledge.ParseCandidates("Sure! Here you go:\n```json\n[{\"fact\":\"The user is a nurse\",\"confidence\":0.8,\"replaces\":null},{\"fact\":\"The user lives in Oslo\",\"confidence\":1,\"replaces\":\"fct_1\"}]\n```")
	if err != nil || len(out) != 2 || out[0].Fact != "The user is a nurse" || out[0].Replaces != "" || out[1].Replaces != "fct_1" {
		t.Fatalf("got %+v, %v", out, err)
	}
	if out, err := knowledge.ParseCandidates("[]"); err != nil || len(out) != 0 {
		t.Errorf("empty array: %+v, %v", out, err)
	}
	for _, bad := range []string{"", "no json here", "[{\"fact\": }]"} {
		if _, err := knowledge.ParseCandidates(bad); err == nil {
			t.Errorf("%q should not parse", bad)
		}
	}
}
