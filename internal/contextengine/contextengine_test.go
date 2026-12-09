package contextengine_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crux/internal/agent"
	"crux/internal/contextengine"
	"crux/internal/conversation"
	"crux/internal/registry"
	"crux/internal/store"
	"crux/internal/store/sqlite"
)

type env struct {
	t   *testing.T
	st  store.Store
	ag  agent.Agent
	eng *contextengine.Engine
	n   int
}

func newEnv(t *testing.T, persona string) *env {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ag := agent.Agent{ID: "agt_1", Name: "main", Persona: persona, IsDefault: true}
	if err := st.CreateAgent(context.Background(), ag, agent.Binding{AgentID: ag.ID, Model: "m", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail}); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, st: st, ag: ag, eng: contextengine.New(st)}
}

func (e *env) thread(id string, parents ...string) {
	e.t.Helper()
	now := time.Now()
	err := e.st.CreateThread(context.Background(), conversation.Thread{ID: id, AgentID: e.ag.ID, CreatedAt: now, LastActiveAt: now, Parents: parents})
	if err != nil {
		e.t.Fatal(err)
	}
}

// add appends a message; user and assistant messages alternate by role.
func (e *env) add(threadID string, role conversation.Role, text string) conversation.Message {
	e.t.Helper()
	e.n++
	m := conversation.Message{
		ID: fmt.Sprintf("msg_%04d", e.n), AgentID: e.ag.ID, Role: role, Content: text,
		Status: conversation.StatusComplete, ThreadID: threadID, CreatedAt: time.Now(),
	}
	if err := e.st.AppendMessage(context.Background(), m); err != nil {
		e.t.Fatal(err)
	}
	return m
}

// conversation fills a thread with n user/assistant exchanges of filler text, then the final user message.
func (e *env) fill(threadID string, n int, final string) {
	for i := 0; i < n; i++ {
		e.add(threadID, conversation.RoleUser, fmt.Sprintf("Filler question number %d about assorted everyday topics and nothing important at all.", i))
		e.add(threadID, conversation.RoleAssistant, fmt.Sprintf("Filler answer number %d with a few sentences of generic text. It rambles a little. It says nothing special.", i))
	}
	e.add(threadID, conversation.RoleUser, final)
}

func (e *env) build(threadID string, window int) (string, []string, contextengine.Report) {
	e.t.Helper()
	p, err := e.eng.Prepare(context.Background(), e.ag, threadID, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	req, rep := p.For(registry.Model{ContextWindow: window})
	var msgs []string
	for _, m := range req.Messages {
		msgs = append(msgs, m.Content)
	}
	return req.System, msgs, rep
}

func TestBudgetIsRespectedAcrossWindowsAndLengths(t *testing.T) {
	for _, window := range []int{512, 1024, 4096, 16384, 128000} {
		for _, exchanges := range []int{0, 2, 40, 400} {
			e := newEnv(t, "You are a helpful assistant.")
			e.thread("t1")
			e.fill("t1", exchanges, "the final question")
			system, msgs, rep := e.build("t1", window)

			reserve := min(max(window/5, min(512, window/4)), 4096)
			if rep.UsedTokens > window-reserve {
				t.Errorf("window %d, %d exchanges: used %d tokens, hard limit %d", window, exchanges, rep.UsedTokens, window-reserve)
			}
			if got := msgs[len(msgs)-1]; got != "the final question" {
				t.Errorf("window %d, %d exchanges: the latest message must come last, got %q", window, exchanges, got)
			}
			if !strings.HasPrefix(system, "You are a helpful assistant.") {
				t.Errorf("window %d: the persona must lead the system prompt: %q", window, system)
			}
		}
	}
}

func TestSafetyNetIncludesLatestMessagesOfOtherThreads(t *testing.T) {
	e := newEnv(t, "p")
	e.thread("cooking")
	e.thread("golang")
	e.add("cooking", conversation.RoleUser, "My sourdough starter is called Doug.")
	e.add("cooking", conversation.RoleAssistant, "Nice name for a starter!")
	e.add("golang", conversation.RoleUser, "Explain goroutines.") // latest message, attached to the golang thread

	_, msgs, rep := e.build("golang", 4096)
	joined := strings.Join(msgs, "\n")
	if !strings.Contains(joined, "called Doug") {
		t.Errorf("a message attached to the wrong thread must still reach the model through the safety net:\n%s", joined)
	}
	if rep.SafetyMessages == 0 {
		t.Errorf("report should count safety-net messages: %+v", rep)
	}
}

func TestOnlyTheSafetyNetSizeOfOtherThreadMessagesIsIncluded(t *testing.T) {
	e := newEnv(t, "p")
	e.thread("a")
	e.thread("b")
	for i := 0; i < 10; i++ {
		e.add("a", conversation.RoleUser, fmt.Sprintf("topic a message %d", i))
	}
	e.add("b", conversation.RoleUser, "topic b now")
	_, msgs, _ := e.build("b", 4096)
	if len(msgs) != 4 { // the default safety net is 4 messages
		t.Errorf("want the last 4 messages of the stream, got %d: %v", len(msgs), msgs)
	}
}

func TestSummaryAndLinkedThreadsAreIncluded(t *testing.T) {
	e := newEnv(t, "p")
	e.thread("cooking")
	e.thread("golang")
	e.thread("joined", "cooking", "golang")
	if err := e.st.SetThreadSummary(context.Background(), "cooking", "User keeps a sourdough starter named Doug.", 0); err != nil {
		t.Fatal(err)
	}
	// golang has no summary yet: its messages are abbreviated on the fly.
	e.add("golang", conversation.RoleUser, "I am writing a Go service called Bakery.")
	e.add("joined", conversation.RoleUser, "Write a Go program that tracks my starter.")

	system, _, rep := e.build("joined", 4096)
	for _, want := range []string{"Related earlier discussions", "named Doug", "service called Bakery"} {
		if !strings.Contains(system, want) {
			t.Errorf("system prompt lacks %q:\n%s", want, system)
		}
	}
	if rep.LinkedThreads != 2 {
		t.Errorf("LinkedThreads = %d, want 2", rep.LinkedThreads)
	}

	if err := e.st.SetThreadSummary(context.Background(), "joined", "The user is building a starter tracker.", 0); err != nil {
		t.Fatal(err)
	}
	system, _, rep = e.build("joined", 4096)
	if !strings.Contains(system, "Earlier in this conversation:\nThe user is building a starter tracker.") || !rep.SummaryUsed {
		t.Errorf("the thread summary should be included: %+v\n%s", rep, system)
	}
}

func TestMessagesCoveredByTheSummaryAreNotRepeated(t *testing.T) {
	e := newEnv(t, "p")
	e.thread("t")
	for i := 0; i < 6; i++ {
		e.add("t", conversation.RoleUser, fmt.Sprintf("old message %d that the summary covers", i))
	}
	covered, _ := e.st.ThreadMessages(context.Background(), "t", 0) // read back to learn the log positions
	e.add("t", conversation.RoleUser, "newer message after the summary")
	e.st.SetThreadSummary(context.Background(), "t", "Summary of the old messages.", covered[5].Seq)

	p, _ := e.eng.Prepare(context.Background(), e.ag, "t", nil)
	// Use a large safety net? default is 4, so the oldest covered messages are excluded.
	req, _ := p.For(registry.Model{ContextWindow: 8192})
	joined := req.System
	for _, m := range req.Messages {
		joined += "\n" + m.Content
	}
	if strings.Contains(joined, "old message 0") || strings.Contains(joined, "old message 1") {
		t.Errorf("messages covered by the summary must not be sent again:\n%s", joined)
	}
}

func TestOversizedLatestMessageIsShortenedNotDropped(t *testing.T) {
	e := newEnv(t, "p")
	e.thread("t")
	huge := strings.Repeat("word ", 5000) + "THE-END-MARKER"
	e.add("t", conversation.RoleUser, huge)
	_, msgs, rep := e.build("t", 1024)
	if !rep.Truncated || !strings.Contains(msgs[len(msgs)-1], "THE-END-MARKER") {
		t.Errorf("a too-long latest message keeps its end: truncated=%v", rep.Truncated)
	}
	if rep.UsedTokens > 1024 {
		t.Errorf("used %d tokens in a 1024 window", rep.UsedTokens)
	}
}

func TestExtractKeepsTheStartAndTheEnd(t *testing.T) {
	var msgs []conversation.Message
	msgs = append(msgs, conversation.Message{Role: conversation.RoleUser, Content: "My name is Priya and I am planning a trip to Lisbon."})
	for i := 0; i < 60; i++ {
		msgs = append(msgs, conversation.Message{Role: conversation.RoleAssistant, Content: fmt.Sprintf("Generic reply number %d with nothing in it.", i)})
	}
	msgs = append(msgs, conversation.Message{Role: conversation.RoleUser, Content: "Please remember the budget is 2000 euros."})

	out := contextengine.Extract(msgs, 500)
	if len(out) > 520 {
		t.Errorf("Extract exceeded its limit: %d chars", len(out))
	}
	for _, want := range []string{"Priya", "Lisbon", "2000 euros", "[…]"} {
		if !strings.Contains(out, want) {
			t.Errorf("abbreviation lacks %q:\n%s", want, out)
		}
	}
	if full := contextengine.Extract(msgs[:2], 5000); strings.Contains(full, "[…]") {
		t.Error("nothing is cut when everything fits")
	}
}
