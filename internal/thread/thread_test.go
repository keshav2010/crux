package thread_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"crux/internal/agent"
	"crux/internal/conversation"
	"crux/internal/store"
	"crux/internal/store/sqlite"
	"crux/internal/thread"
)

// vecEmbedder returns a fixed vector per text, so tests control similarity exactly.
type vecEmbedder struct {
	vecs  map[string][]float32
	model string
	err   error
}

func (e *vecEmbedder) Embed(_ context.Context, text string) ([]float32, string, error) {
	if e.err != nil {
		return nil, "", e.err
	}
	v, ok := e.vecs[text]
	if !ok {
		return nil, "", errors.New("test embedder: no vector for " + text)
	}
	model := e.model
	if model == "" {
		model = "test/model"
	}
	return append([]float32(nil), v...), model, nil
}

// Topic axes: cooking, golang, travel. A mix puts weight on several axes.
var (
	cooking = []float32{1, 0, 0}
	golang  = []float32{0, 1, 0}
	travel  = []float32{0, 0, 1}
	both    = []float32{0.7, 0.7, 0} // close to cooking and golang
)

type fixture struct {
	t   *testing.T
	st  store.Store
	e   *thread.Engine
	emb *vecEmbedder
	now time.Time
	n   int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a := agent.Agent{ID: "agt_1", Name: "main", IsDefault: true}
	if err := st.CreateAgent(context.Background(), a, agent.Binding{AgentID: a.ID, Model: "m", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail}); err != nil {
		t.Fatal(err)
	}
	emb := &vecEmbedder{vecs: map[string][]float32{}}
	f := &fixture{t: t, st: st, emb: emb, now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	f.e = thread.New(st, emb)
	f.e.Now = func() time.Time { return f.now }
	return f
}

// say attaches a message with the given text and vector, and stores it like the orchestrator does.
func (f *fixture) say(text string, vec []float32) *thread.Result {
	f.t.Helper()
	f.emb.vecs[text] = vec
	f.n++
	id := "msg_" + string(rune('a'+f.n))
	res, err := f.e.Attach(context.Background(), "agt_1", id, text)
	if err != nil {
		f.t.Fatal(err)
	}
	err = f.st.AppendMessage(context.Background(), conversation.Message{
		ID: id, AgentID: "agt_1", Role: conversation.RoleUser, Content: text, Status: conversation.StatusComplete,
		ThreadID: res.ThreadID, ParentID: res.ParentMessageID, CreatedAt: f.now,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.now = f.now.Add(time.Minute)
	return res
}

func TestStartContinueAndReturnToEarlierThread(t *testing.T) {
	f := newFixture(t)

	a1 := f.say("how do I make a sourdough starter please", cooking)
	if a1.Decision.Outcome != conversation.OutcomeStart {
		t.Fatalf("first message starts a thread, got %s", a1.Decision.Outcome)
	}
	a2 := f.say("what flour should I feed the sourdough with", cooking)
	if a2.Decision.Outcome != conversation.OutcomeContinue || a2.ThreadID != a1.ThreadID {
		t.Fatalf("same topic continues: %+v", a2.Decision)
	}
	if a2.ParentMessageID != "msg_b" {
		t.Errorf("the parent is the previous message in the thread, got %q", a2.ParentMessageID)
	}

	g1 := f.say("explain goroutines and channels in detail", golang)
	if g1.Decision.Outcome != conversation.OutcomeStart || g1.ThreadID == a1.ThreadID {
		t.Fatalf("a new topic starts a new thread: %+v", g1.Decision)
	}
	if g1.ParentMessageID != "" {
		t.Errorf("a new thread's first message has no parent, got %q", g1.ParentMessageID)
	}

	// Back to cooking, although golang is now the latest thread: similarity wins, not recency.
	a3 := f.say("how long should the sourdough rise overnight", cooking)
	if a3.Decision.Outcome != conversation.OutcomeContinue || a3.ThreadID != a1.ThreadID {
		t.Fatalf("returning to the first topic continues it: %+v", a3.Decision)
	}
}

func TestJoinWhenSeveralThreadsMatchStrongly(t *testing.T) {
	f := newFixture(t)
	c := f.say("sourdough starter feeding schedule", cooking)
	g := f.say("goroutine leak debugging strategies", golang)

	j := f.say("write a go program that tracks my sourdough feeding schedule", both)
	if j.Decision.Outcome != conversation.OutcomeJoin {
		t.Fatalf("a message matching two threads joins them: %+v", j.Decision)
	}
	if j.ThreadID == c.ThreadID || j.ThreadID == g.ThreadID {
		t.Error("a join starts a new thread")
	}
	th, err := f.st.GetThread(context.Background(), j.ThreadID)
	if err != nil || len(th.Parents) != 2 {
		t.Fatalf("join thread parents = %v, %v", th.Parents, err)
	}
	if j.ParentMessageID != "" {
		t.Errorf("a joined thread starts without a message parent, got %q", j.ParentMessageID)
	}

	// The next similar message continues the joined thread.
	next := f.say("add unit tests for the feeding schedule program", both)
	if next.Decision.Outcome != conversation.OutcomeContinue || next.ThreadID != j.ThreadID {
		t.Fatalf("follow-up continues the join: %+v", next.Decision)
	}
}

func TestShortMessagesContinueTheLatestThread(t *testing.T) {
	f := newFixture(t)
	f.say("explain goroutines and channels in detail", golang)
	c := f.say("sourdough starter feeding schedule", cooking)
	// "thanks" would embed anywhere; it must stay with the latest thread.
	r := f.say("thanks a lot", travel)
	if r.Decision.Outcome != conversation.OutcomeContinue || r.ThreadID != c.ThreadID {
		t.Fatalf("short message: %+v", r.Decision)
	}
}

func TestIdleThreadsScoreLower(t *testing.T) {
	f := newFixture(t)
	f.e.Cfg.ContinueThreshold = 0.9
	first := f.say("sourdough starter feeding schedule", cooking)
	// Four days later the same topic is a fresh discussion: the time-gap penalty (0.15)
	// pushes a perfect match of 1.0 down to 0.85, below the 0.9 threshold.
	f.now = f.now.Add(96 * time.Hour)
	again := f.say("sourdough hydration percentages explained", cooking)
	if again.Decision.Outcome != conversation.OutcomeStart || again.ThreadID == first.ThreadID {
		t.Fatalf("a long idle gap should make a new thread more likely: %+v", again.Decision)
	}
	if c := again.Decision.Candidates; len(c) != 1 || c[0].Score >= c[0].Similarity {
		t.Errorf("the logged score must show the time penalty: %+v", c)
	}
}

func TestDegradedWithoutEmbeddings(t *testing.T) {
	f := newFixture(t)
	f.emb.err = errors.New("ollama is down")
	first := f.say("hello there friend", cooking)
	if first.Decision.Outcome != conversation.OutcomeStart || !first.Decision.Degraded {
		t.Fatalf("with no threads, a degraded decision starts one: %+v", first.Decision)
	}
	second := f.say("something completely different about golang", golang)
	if second.Decision.Outcome != conversation.OutcomeContinue || second.ThreadID != first.ThreadID || !second.Decision.Degraded {
		t.Fatalf("degraded decisions continue the latest thread and say so: %+v", second.Decision)
	}

	// The thread engine without any embedder behaves the same way.
	f.e.Embed = nil
	third := f.say("and again a longer message here", travel)
	if !third.Decision.Degraded || third.ThreadID != first.ThreadID {
		t.Fatalf("nil embedder: %+v", third.Decision)
	}
}

func TestVectorsFromDifferentModelsAreNotCompared(t *testing.T) {
	f := newFixture(t)
	old := f.say("sourdough starter feeding schedule", cooking)
	f.emb.model = "other/model" // the user switched embedding models
	r := f.say("sourdough hydration percentages explained", cooking)
	if r.Decision.Outcome != conversation.OutcomeStart || r.ThreadID == old.ThreadID {
		t.Fatalf("old vectors are incomparable, so a new thread starts: %+v", r.Decision)
	}
	if len(r.Decision.Candidates) != 0 {
		t.Errorf("incomparable threads must not be listed as candidates: %+v", r.Decision.Candidates)
	}
}

func TestDecisionsAreLoggedWithCandidates(t *testing.T) {
	f := newFixture(t)
	f.say("sourdough starter feeding schedule", cooking)
	f.say("goroutine leak debugging strategies", golang)
	f.say("what flour should I feed the sourdough with", cooking)

	log, err := f.st.ListAttach(context.Background(), "agt_1", 10)
	if err != nil || len(log) != 3 {
		t.Fatalf("log = %d entries, %v", len(log), err)
	}
	last := log[0] // newest first
	if last.Outcome != conversation.OutcomeContinue || last.MessageID != "msg_d" || last.Reason == "" || len(last.Candidates) != 2 {
		t.Errorf("newest decision = %+v", last)
	}
	if last.Candidates[0].Score < last.Candidates[1].Score {
		t.Errorf("candidates are listed best first: %+v", last.Candidates)
	}
}
