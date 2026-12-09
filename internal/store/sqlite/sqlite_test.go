package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crux/internal/agent"
	"crux/internal/conversation"
	"crux/internal/registry"
	"crux/internal/run"
	"crux/internal/store"
	"crux/internal/store/sqlite"
)

func open(t *testing.T) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func newAgent(id, name string, def bool) (agent.Agent, agent.Binding) {
	return agent.Agent{ID: id, Name: name, Persona: "p", IsDefault: def},
		agent.Binding{AgentID: id, Model: "stub/echo", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail,
			Fallbacks: []agent.Fallback{{Model: "stub/down", AllowRemote: true}}}
}

func TestAgentCRUD(t *testing.T) {
	st, ctx := open(t), context.Background()
	a, b := newAgent("agt_1", "main", true)
	if err := st.CreateAgent(ctx, a, b); err != nil {
		t.Fatal(err)
	}

	for _, ref := range []string{"main", "agt_1"} {
		got, gb, err := st.GetAgent(ctx, ref)
		if err != nil {
			t.Fatalf("GetAgent(%q): %v", ref, err)
		}
		if got.Name != "main" || !got.IsDefault || gb.Model != "stub/echo" ||
			len(gb.Fallbacks) != 1 || !gb.Fallbacks[0].AllowRemote {
			t.Errorf("GetAgent(%q) = %+v %+v", ref, got, gb)
		}
	}
	if def, _, err := st.DefaultAgent(ctx); err != nil || def.ID != "agt_1" {
		t.Errorf("DefaultAgent = %+v, %v", def, err)
	}
	if _, _, err := st.GetAgent(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}

	// Names are unique and only one agent can be the default.
	dup, dupB := newAgent("agt_2", "main", false)
	if err := st.CreateAgent(ctx, dup, dupB); !errors.Is(err, store.ErrExists) {
		t.Errorf("duplicate name: want ErrExists, got %v", err)
	}
	second, secondB := newAgent("agt_3", "other", true)
	if err := st.CreateAgent(ctx, second, secondB); !errors.Is(err, store.ErrExists) {
		t.Errorf("second default: want ErrExists, got %v", err)
	}
	// A failed create must leave no half-written agent behind.
	if _, _, err := st.GetAgent(ctx, "agt_3"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("failed create left an agent behind: %v", err)
	}

	list, err := st.ListAgents(ctx)
	if err != nil || len(list) != 1 {
		t.Errorf("ListAgents = %v, %v", list, err)
	}
}

func TestRegistry(t *testing.T) {
	st, ctx := open(t), context.Background()
	if err := st.UpsertProvider(ctx, registry.Provider{Name: "stub", Type: "stub"}); err != nil {
		t.Fatal(err)
	}
	m := registry.Model{ID: "stub/echo", Provider: "stub", Name: "echo", ContextWindow: 100}
	if err := st.UpsertModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	m.ContextWindow = 200
	if err := st.UpsertModel(ctx, m); err != nil { // upsert updates in place
		t.Fatal(err)
	}
	got, err := st.GetModel(ctx, "stub/echo")
	if err != nil || got.ContextWindow != 200 {
		t.Errorf("GetModel = %+v, %v", got, err)
	}
	if _, err := st.GetModel(ctx, "stub/none"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}
	if err := st.UpsertModel(ctx, registry.Model{ID: "x/y", Provider: "missing", Name: "y"}); err == nil {
		t.Error("a model must reference an existing provider")
	}
}

func TestMessagesOrderAndNoticeFilter(t *testing.T) {
	st, ctx := open(t), context.Background()
	a, b := newAgent("agt_1", "main", true)
	if err := st.CreateAgent(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	other, otherB := newAgent("agt_2", "other", false)
	if err := st.CreateAgent(ctx, other, otherB); err != nil {
		t.Fatal(err)
	}

	add := func(id string, agentID string, role conversation.Role) {
		t.Helper()
		err := st.AppendMessage(ctx, conversation.Message{
			ID: id, AgentID: agentID, Role: role, Content: id, Status: conversation.StatusComplete, ThreadID: "t",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	add("m1", "agt_1", conversation.RoleUser)
	add("m2", "agt_1", conversation.RoleAssistant)
	add("n1", "agt_1", conversation.RoleNotice)
	add("m3", "agt_1", conversation.RoleUser)
	add("x1", "agt_2", conversation.RoleUser)

	ids := func(ms []conversation.Message) (out []string) {
		for _, m := range ms {
			out = append(out, m.ID)
		}
		return out
	}
	all, _ := st.RecentMessages(ctx, "agt_1", 10, true)
	if got := ids(all); len(got) != 4 || got[0] != "m1" || got[3] != "m3" {
		t.Errorf("all = %v, want m1 m2 n1 m3 oldest first", got)
	}
	noNotice, _ := st.RecentMessages(ctx, "agt_1", 10, false)
	if got := ids(noNotice); len(got) != 3 {
		t.Errorf("without notices = %v", got)
	}
	last2, _ := st.RecentMessages(ctx, "agt_1", 2, true)
	if got := ids(last2); len(got) != 2 || got[0] != "n1" || got[1] != "m3" {
		t.Errorf("last 2 = %v, want n1 m3", got)
	}
}

func TestContextSnapshots(t *testing.T) {
	st, ctx := open(t), context.Background()
	a, b := newAgent("agt_1", "main", true)
	if err := st.CreateAgent(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetContext(ctx, "msg_none"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing snapshot = %v, want ErrNotFound", err)
	}
	snap := conversation.ContextSnapshot{MessageID: "msg_1", AgentID: a.ID, Model: "stub/echo", System: "persona", Stats: conversation.ContextStats{Window: 4096}}
	if err := st.SaveContext(ctx, snap); err != nil {
		t.Fatal(err)
	}
	snap.System = "changed" // saving again replaces
	if err := st.SaveContext(ctx, snap); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetContext(ctx, "msg_1")
	if err != nil || got.System != "changed" || got.Stats.Window != 4096 {
		t.Fatalf("GetContext = %+v, %v", got, err)
	}
	// The oldest snapshots are dropped past the limit.
	for i := 0; i < 520; i++ {
		s := conversation.ContextSnapshot{MessageID: fmt.Sprintf("m%03d", i), AgentID: a.ID, CreatedAt: time.Now().Add(time.Duration(i+1) * time.Second)}
		if err := st.SaveContext(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.GetContext(ctx, "msg_1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the oldest snapshot should have been pruned, got %v", err)
	}
	if _, err := st.GetContext(ctx, "m519"); err != nil {
		t.Errorf("the newest snapshot must be kept: %v", err)
	}
}

func TestRuns(t *testing.T) {
	st, ctx := open(t), context.Background()
	a, b := newAgent("agt_1", "main", true)
	if err := st.CreateAgent(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetRun(ctx, "run_none"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing run = %v, want ErrNotFound", err)
	}
	now := time.Now().UTC()
	r := run.Run{ID: "run_1", AgentID: a.ID, Requester: run.RequesterUser, Status: run.Queued, CreatedAt: now}
	if err := st.SaveRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Status, r.StartedAt, r.InputMessageID = run.Running, &now, "msg_1" // saving again replaces
	if err := st.SaveRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetRun(ctx, "run_1")
	if err != nil || got.Status != run.Running || got.StartedAt == nil || got.FinishedAt != nil || got.InputMessageID != "msg_1" {
		t.Fatalf("GetRun = %+v, %v", got, err)
	}

	child := run.Run{ID: "run_2", AgentID: "agt_other", Requester: "agent:agt_1", ParentRunID: "run_1", Depth: 1,
		Status: run.Waiting, CreatedAt: now.Add(time.Second)}
	if err := st.SaveRun(ctx, child); err != nil {
		t.Fatal(err)
	}
	ids := func(f run.Filter) string {
		rs, err := st.ListRuns(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rs {
			out = append(out, r.ID)
		}
		return strings.Join(out, ",")
	}
	for name, c := range map[string]struct {
		f    run.Filter
		want string
	}{
		"all, newest first": {run.Filter{}, "run_2,run_1"},
		"by agent":          {run.Filter{AgentID: a.ID}, "run_1"},
		"by status":         {run.Filter{Statuses: []run.Status{run.Waiting, run.Queued}}, "run_2"},
		"by parent":         {run.Filter{ParentRunID: "run_1"}, "run_2"},
		"by requester":      {run.Filter{Requester: "agent:agt_1"}, "run_2"},
		"limit":             {run.Filter{Limit: 1}, "run_2"},
	} {
		if got := ids(c.f); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}

	// Only the newest finished runs are kept; active ones are never dropped.
	for i := 0; i < 520; i++ {
		fin := run.Run{ID: fmt.Sprintf("f%03d", i), AgentID: a.ID, Requester: run.RequesterUser, Status: run.Done,
			CreatedAt: now.Add(time.Duration(i+10) * time.Second)}
		if err := st.SaveRun(ctx, fin); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.GetRun(ctx, "f000"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the oldest finished run should have been pruned, got %v", err)
	}
	if _, err := st.GetRun(ctx, "f519"); err != nil {
		t.Errorf("the newest finished run must be kept: %v", err)
	}
	if _, err := st.GetRun(ctx, "run_1"); err != nil {
		t.Errorf("an active run must never be pruned: %v", err)
	}
	if err := st.DeleteAgent(ctx, a.ID); !errors.Is(err, store.ErrExists) { // the default agent stays
		t.Fatalf("DeleteAgent(default) = %v", err)
	}
	other, ob := newAgent("agt_2", "other", false)
	if err := st.CreateAgent(ctx, other, ob); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveRun(ctx, run.Run{ID: "run_x", AgentID: other.ID, Requester: run.RequesterUser, Status: run.Done, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteAgent(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetRun(ctx, "run_x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleting an agent should delete its runs, got %v", err)
	}
}
