package scheduler_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"crux/internal/run"
	"crux/internal/scheduler"
	"crux/internal/store"
	"crux/internal/store/sqlite"
)

func setup(t *testing.T) (*scheduler.Scheduler, store.Store) {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return scheduler.New(st), st
}

// begin starts a Run in the background and returns a channel with its ticket, plus the
// numbers of Runs in front that were reported.
type started struct {
	tk    chan *scheduler.Ticket
	err   chan error
	mu    sync.Mutex
	ahead []int
	id    chan string
}

func begin(ctx context.Context, s *scheduler.Scheduler, agent string) *started {
	st := &started{tk: make(chan *scheduler.Ticket, 1), err: make(chan error, 1), id: make(chan string, 1)}
	go func() {
		tk, err := s.Begin(ctx, scheduler.NewRun{AgentID: agent, Requester: run.RequesterUser}, func(id string, n int) {
			st.mu.Lock()
			if len(st.ahead) == 0 {
				st.id <- id
			}
			st.ahead = append(st.ahead, n)
			st.mu.Unlock()
		})
		if err != nil {
			st.err <- err
			return
		}
		st.tk <- tk
	}()
	return st
}

func (s *started) reported() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.ahead...)
}

func wait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

func notYet[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s happened too early", what)
	case <-time.After(60 * time.Millisecond):
	}
}

func TestAgentRunsOneAtATimeInOrder(t *testing.T) {
	s, st := setup(t)
	ctx := context.Background()

	a := begin(ctx, s, "ag")
	ta := wait(t, a.tk, "first run to start")
	b := begin(ctx, s, "ag")
	wait(t, b.id, "second run to be created")
	c := begin(ctx, s, "ag")
	wait(t, c.id, "third run to be created")
	notYet(t, b.tk, "second run starting")
	notYet(t, c.tk, "third run starting")

	idB := ""
	if rs, _ := st.ListRuns(ctx, run.Filter{AgentID: "ag", Statuses: []run.Status{run.Queued}}); len(rs) != 2 {
		t.Fatalf("two runs should be queued, got %+v", rs)
	} else {
		idB = rs[1].ID // oldest first is the last, newest first overall
	}
	if r, _ := st.GetRun(ctx, idB); r.Status != run.Queued {
		t.Errorf("queued run has status %s", r.Status)
	}

	ta.Finish(run.Done, "", "msg_reply")
	tb := wait(t, b.tk, "second run to start")
	notYet(t, c.tk, "third run starting")
	if got := c.reported(); len(got) < 2 || got[len(got)-1] != 1 {
		t.Errorf("the third run should have been told it has 1 ahead, got %v", got)
	}
	if got := b.reported(); got[0] != 1 {
		t.Errorf("the second run should first report 1 ahead, got %v", got)
	}
	if c0 := c.reported()[0]; c0 != 2 {
		t.Errorf("the third run should first report 2 ahead, got %d", c0)
	}
	tb.Finish(run.Done, "", "")
	tc := wait(t, c.tk, "third run to start")
	tc.Finish(run.Done, "", "")

	r, err := st.GetRun(ctx, ta.ID())
	if err != nil || r.Status != run.Done || r.OutputMessageID != "msg_reply" || r.StartedAt == nil || r.FinishedAt == nil {
		t.Errorf("finished run not recorded properly: %+v, %v", r, err)
	}
}

func TestDifferentAgentsDoNotWaitForEachOther(t *testing.T) {
	s, _ := setup(t)
	a := begin(context.Background(), s, "one")
	wait(t, a.tk, "agent one's run")
	b := begin(context.Background(), s, "two")
	wait(t, b.tk, "agent two's run")
}

func TestCancelQueuedRunLeavesTheQueue(t *testing.T) {
	s, st := setup(t)
	ctx := context.Background()
	a := begin(ctx, s, "ag")
	ta := wait(t, a.tk, "first run")
	b := begin(ctx, s, "ag")
	idB := wait(t, b.id, "second run created")
	c := begin(ctx, s, "ag")
	wait(t, c.id, "third run created")

	if err := s.Cancel(ctx, idB); err != nil {
		t.Fatal(err)
	}
	if err := wait(t, b.err, "second run to report cancellation"); !errors.Is(err, scheduler.ErrCancelled) {
		t.Errorf("error = %v, want ErrCancelled", err)
	}
	r, _ := st.GetRun(ctx, idB)
	if r.Status != run.Cancelled || r.Error != "cancelled by user" {
		t.Errorf("cancelled run recorded as %+v", r)
	}
	ta.Finish(run.Done, "", "")
	tc := wait(t, c.tk, "third run to start after the cancelled one left")
	tc.Finish(run.Done, "", "")
	if got := c.reported(); got[len(got)-1] != 1 && got[len(got)-1] != 0 {
		t.Errorf("third run's last report = %v", got)
	}
}

func TestCancelRunningStopsItsContextAndChildren(t *testing.T) {
	s, st := setup(t)
	ctx := context.Background()
	parent := wait(t, begin(ctx, s, "p").tk, "parent run")

	// A child on another agent, started with the parent's context.
	child, err := s.Begin(parent.Ctx, scheduler.NewRun{AgentID: "c", Requester: "agent:p", ParentRunID: parent.ID(), Depth: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, parent.ID()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-parent.Ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("the parent's context should end")
	}
	select {
	case <-child.Ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("cancelling a parent must cancel its child")
	}
	child.Finish(run.Cancelled, "cancelled by user", "")
	parent.Finish(run.Cancelled, "cancelled by user", "")
	if r, _ := st.GetRun(ctx, child.ID()); r.ParentRunID != parent.ID() || r.Depth != 1 || r.Requester != "agent:p" {
		t.Errorf("child run: %+v", r)
	}
}

func TestCancelingAChildDoesNotCancelItsParent(t *testing.T) {
	s, _ := setup(t)
	ctx := context.Background()
	parent := wait(t, begin(ctx, s, "p").tk, "parent run")
	child, err := s.Begin(parent.Ctx, scheduler.NewRun{AgentID: "c", ParentRunID: parent.ID()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, child.ID()); err != nil {
		t.Fatal(err)
	}
	<-child.Ctx.Done()
	if parent.Ctx.Err() != nil {
		t.Error("cancelling a child must not cancel its parent")
	}
}

func TestCancelErrors(t *testing.T) {
	s, _ := setup(t)
	ctx := context.Background()
	if err := s.Cancel(ctx, "run_nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
	tk := wait(t, begin(ctx, s, "ag").tk, "run")
	tk.Finish(run.Done, "", "")
	if err := s.Cancel(ctx, tk.ID()); !errors.Is(err, scheduler.ErrNotActive) {
		t.Errorf("finished run: %v", err)
	}
}

func TestRequestEndingWhileQueuedCancelsTheRun(t *testing.T) {
	s, st := setup(t)
	bg := context.Background()
	a := wait(t, begin(bg, s, "ag").tk, "first run")
	rctx, end := context.WithCancel(bg)
	b := begin(rctx, s, "ag")
	id := wait(t, b.id, "second run created")
	end()
	if err := wait(t, b.err, "second run to stop"); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
	if r, _ := st.GetRun(bg, id); r.Status != run.Cancelled {
		t.Errorf("status = %s", r.Status)
	}
	a.Finish(run.Done, "", "")
	// The slot must be free again, not stuck on the cancelled run.
	wait(t, begin(bg, s, "ag").tk, "a later run")
}

func TestFinishIsIdempotentAndFreesTheSlotOnce(t *testing.T) {
	s, _ := setup(t)
	bg := context.Background()
	a := wait(t, begin(bg, s, "ag").tk, "first run")
	b := begin(bg, s, "ag")
	wait(t, b.id, "second run created")
	a.Finish(run.Done, "", "")
	a.Finish(run.Failed, "late", "") // ignored
	tb := wait(t, b.tk, "second run")
	c := begin(bg, s, "ag")
	wait(t, c.id, "third run created")
	notYet(t, c.tk, "third run starting while the second holds the slot")
	tb.Finish(run.Done, "", "")
	wait(t, c.tk, "third run")
}

func TestSubscribersSeeEveryChange(t *testing.T) {
	s, _ := setup(t)
	ch, stop := s.Subscribe()
	defer stop()
	tk := wait(t, begin(context.Background(), s, "ag").tk, "run")
	tk.SetInput("msg_1")
	tk.SetStatus(run.Waiting)
	tk.SetStatus(run.Running)
	tk.Finish(run.Done, "", "msg_2")
	var seen []run.Status
	for len(seen) < 6 {
		seen = append(seen, wait(t, ch, "a change").Status)
	}
	want := []run.Status{run.Queued, run.Running, run.Running, run.Waiting, run.Running, run.Done}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("changes = %v, want %v", seen, want)
		}
	}
}

func TestRecoverFailsRunsLeftAliveByARestart(t *testing.T) {
	s, st := setup(t)
	ctx := context.Background()
	now := time.Now()
	for i, status := range []run.Status{run.Queued, run.Running, run.Waiting, run.AwaitingApproval, run.Done} {
		r := run.Run{ID: "run_" + string(rune('a'+i)), AgentID: "ag", Requester: "user", Status: status, CreatedAt: now}
		if err := st.SaveRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	rs, _ := st.ListRuns(ctx, run.Filter{AgentID: "ag", Statuses: []run.Status{run.Failed}})
	if len(rs) != 4 || rs[0].Error != "daemon restarted" || rs[0].FinishedAt == nil {
		t.Errorf("four runs should have failed with a reason, got %+v", rs)
	}
	if r, _ := st.GetRun(ctx, "run_e"); r.Status != run.Done {
		t.Errorf("a finished run must be left alone, got %s", r.Status)
	}
}

func beginApproval(ctx context.Context, s *scheduler.Scheduler, agent string) *started {
	st := &started{tk: make(chan *scheduler.Ticket, 1), err: make(chan error, 1), id: make(chan string, 1)}
	go func() {
		tk, err := s.Begin(ctx, scheduler.NewRun{AgentID: agent, Requester: "agent:other", NeedsApproval: true, Task: "do xyz"}, nil)
		if err != nil {
			st.err <- err
			return
		}
		st.tk <- tk
	}()
	return st
}

func waitForStatus(t *testing.T, st store.Store, want run.Status) run.Run {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rs, _ := st.ListRuns(context.Background(), run.Filter{Statuses: []run.Status{want}})
		if len(rs) == 1 {
			return rs[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("no run reached %s", want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestApprovedRunQueuesAndRuns(t *testing.T) {
	s, st := setup(t)
	busy := wait(t, begin(context.Background(), s, "ag").tk, "a busy agent's run")
	b := beginApproval(context.Background(), s, "ag")
	r := waitForStatus(t, st, run.AwaitingApproval)
	if r.Task != "do xyz" || r.Requester != "agent:other" {
		t.Errorf("run = %+v", r)
	}
	notYet(t, b.tk, "an unapproved run starting")
	// Awaiting approval does not take the agent's slot or a place in the queue.
	if rs, _ := st.ListRuns(context.Background(), run.Filter{Statuses: []run.Status{run.Queued}}); len(rs) != 0 {
		t.Errorf("nothing should be queued yet: %+v", rs)
	}
	if err := s.Approve(r.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, st, run.Queued)
	notYet(t, b.tk, "an approved run starting while the agent is busy")
	busy.Finish(run.Done, "", "")
	wait(t, b.tk, "the approved run to start")
	if err := s.Approve(r.ID); !errors.Is(err, scheduler.ErrNotAwaiting) {
		t.Errorf("approving twice = %v", err)
	}
}

func TestRejectedRunIsCancelled(t *testing.T) {
	s, st := setup(t)
	b := beginApproval(context.Background(), s, "ag")
	r := waitForStatus(t, st, run.AwaitingApproval)
	if err := s.Reject(r.ID); err != nil {
		t.Fatal(err)
	}
	if err := wait(t, b.err, "the rejection"); !errors.Is(err, scheduler.ErrDeclined) {
		t.Errorf("error = %v", err)
	}
	got, _ := st.GetRun(context.Background(), r.ID)
	if got.Status != run.Cancelled || got.Error != "declined by user" {
		t.Errorf("run = %+v", got)
	}
	// The agent's slot was never taken.
	wait(t, begin(context.Background(), s, "ag").tk, "a later run")
}

func TestUnansweredApprovalTimesOut(t *testing.T) {
	s, st := setup(t)
	s.ApprovalTimeout = 50 * time.Millisecond
	b := beginApproval(context.Background(), s, "ag")
	if err := wait(t, b.err, "the timeout"); !errors.Is(err, scheduler.ErrApprovalTimeout) {
		t.Errorf("error = %v", err)
	}
	rs, _ := st.ListRuns(context.Background(), run.Filter{Statuses: []run.Status{run.Cancelled}})
	if len(rs) != 1 || rs[0].Error != "nobody approved it in time" {
		t.Errorf("runs = %+v", rs)
	}
}

func TestCancelWhileAwaitingApproval(t *testing.T) {
	s, st := setup(t)
	b := beginApproval(context.Background(), s, "ag")
	r := waitForStatus(t, st, run.AwaitingApproval)
	if err := s.Cancel(context.Background(), r.ID); err != nil {
		t.Fatal(err)
	}
	if err := wait(t, b.err, "the cancellation"); !errors.Is(err, scheduler.ErrCancelled) {
		t.Errorf("error = %v", err)
	}
	if got, _ := st.GetRun(context.Background(), r.ID); got.Status != run.Cancelled || got.Error != "cancelled by user" {
		t.Errorf("run = %+v", got)
	}
}
