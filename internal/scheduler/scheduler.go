// Package scheduler owns Runs while they are alive: it creates and persists them, lets each
// agent work on one Run at a time (the rest queue in first-in, first-out order), cancels them,
// and tells subscribers about every change (see docs/decisions/0004-runs-and-delegation.md).
package scheduler

import (
	"context"
	"errors"
	"sync"
	"time"

	"crux/internal/ids"
	"crux/internal/run"
	"crux/internal/store"
)

var (
	// ErrCancelled is the cause of a Run that the user cancelled.
	ErrCancelled = errors.New("cancelled by user")
	// ErrNotActive is returned when cancelling a Run that has already finished.
	ErrNotActive = errors.New("run has already finished")
	// ErrDeclined is the cause of a delegated Run the user rejected.
	ErrDeclined = errors.New("declined by user")
	// ErrApprovalTimeout is the cause of a delegated Run nobody answered in time.
	ErrApprovalTimeout = errors.New("nobody approved it in time")
	// ErrNotAwaiting is returned when approving or rejecting a Run that is not waiting for it.
	ErrNotAwaiting = errors.New("run is not waiting for approval")
)

// DefaultApprovalTimeout is how long a delegated Run waits for the user's answer.
const DefaultApprovalTimeout = 10 * time.Minute

// NewRun describes a Run to start.
type NewRun struct {
	AgentID     string
	Requester   string // run.RequesterUser or "agent:<id>"
	ParentRunID string
	Depth       int
	// Task is a short preview of what was asked.
	Task string
	// NeedsApproval starts the Run as awaiting_approval: it does not queue or run until Approve.
	NeedsApproval bool
}

// Scheduler runs Runs. The zero value is not usable; call New.
type Scheduler struct {
	st store.Store

	mu     sync.Mutex
	lanes  map[string]*lane  // by agent ID
	active map[string]*entry // by Run ID, while the Run is alive
	subs   map[int]chan run.Run
	nextID int

	// ApprovalTimeout is how long a Run waits for approval; 0 means DefaultApprovalTimeout.
	ApprovalTimeout time.Duration
}

// lane is one agent's queue. busy means a Run holds the agent's slot.
type lane struct {
	busy  bool
	queue []*waiter
}

type waiter struct {
	ready chan struct{} // closed when the slot is handed over
	ahead chan int      // the latest number of Runs in front
}

type entry struct {
	cancel   context.CancelCauseFunc
	awaiting bool      // waiting for approval; guarded by Scheduler.mu
	decide   chan bool // the user's answer: true approves
}

// New returns a scheduler that persists Runs in st.
func New(st store.Store) *Scheduler {
	return &Scheduler{
		st: st, lanes: map[string]*lane{}, active: map[string]*entry{}, subs: map[int]chan run.Run{},
	}
}

// Recover marks Runs that were still alive when the daemon last stopped as failed. Call it once
// at start-up, before any Run is started.
func (s *Scheduler) Recover(ctx context.Context) error {
	rs, err := s.st.ListRuns(ctx, run.Filter{
		Statuses: []run.Status{run.AwaitingApproval, run.Queued, run.Running, run.Waiting}, Limit: 10000,
	})
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, r := range rs {
		r.Status, r.Error, r.FinishedAt = run.Failed, "daemon restarted", &now
		if err := s.st.SaveRun(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// Subscribe returns a channel of Run changes and a function that ends the subscription. A
// subscriber that falls too far behind misses changes rather than slowing the scheduler, so
// a client should load the current state first and then apply changes.
func (s *Scheduler) Subscribe() (<-chan run.Run, func()) {
	ch := make(chan run.Run, 256)
	s.mu.Lock()
	id := s.nextID
	s.nextID++
	s.subs[id] = ch
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.subs, id)
		s.mu.Unlock()
	}
}

func (s *Scheduler) publish(r run.Run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range s.subs {
		select {
		case ch <- r:
		default:
		}
	}
}

func (s *Scheduler) save(r run.Run) {
	if err := s.st.SaveRun(context.WithoutCancel(context.Background()), r); err != nil {
		// A Run that cannot be recorded must not stop the work itself.
		logWarn("could not save a run", err)
	}
	s.publish(r)
}

// Begin creates a Run and waits until its agent is free. onQueue, when not nil, is called with
// the Run's ID and how many Runs are in front of it (0 means it starts at once), first when the
// Run is created and again each time that number changes. A Run that needs approval is reported
// once, with -1, when it starts waiting for the answer. Begin returns when the Run has
// started, or with an error if ctx ends or the Run is cancelled first (the Run is then
// recorded as cancelled).
//
// The returned Ticket's Ctx is derived from ctx and ends when the Run is cancelled, so work done
// with it stops on cancel. Pass it as the ctx of any child Run, so cancelling a parent cancels
// its children.
func (s *Scheduler) Begin(ctx context.Context, nr NewRun, onQueue func(runID string, ahead int)) (*Ticket, error) {
	cctx, cancel := context.WithCancelCause(ctx)
	r := run.Run{
		ID: ids.New("run"), AgentID: nr.AgentID, Requester: nr.Requester, ParentRunID: nr.ParentRunID,
		Depth: nr.Depth, Task: nr.Task, Status: run.Queued, CreatedAt: time.Now().UTC(),
	}
	e := &entry{cancel: cancel, decide: make(chan bool, 1)}
	if nr.NeedsApproval {
		r.Status, e.awaiting = run.AwaitingApproval, true
	}
	s.mu.Lock()
	s.active[r.ID] = e
	s.mu.Unlock()
	s.save(r)

	if nr.NeedsApproval {
		if onQueue != nil {
			onQueue(r.ID, -1)
		}
		timeout := s.ApprovalTimeout
		if timeout <= 0 {
			timeout = DefaultApprovalTimeout
		}
		timer := time.NewTimer(timeout)
		var cause error
		select {
		case ok := <-e.decide:
			if !ok {
				cause = ErrDeclined
			}
		case <-timer.C:
			cause = ErrApprovalTimeout
		case <-cctx.Done():
			cause = context.Cause(cctx)
		}
		timer.Stop()
		s.mu.Lock()
		e.awaiting = false
		s.mu.Unlock()
		if cause != nil {
			// This Run never held a slot, so finishing it must not release one.
			t := &Ticket{s: s, run: r, cancel: cancel, Ctx: cctx}
			t.Finish(run.Cancelled, causeText(cause), "")
			return nil, cause
		}
		r.Status = run.Queued
		s.save(r)
	}

	s.mu.Lock()
	l := s.lanes[nr.AgentID]
	if l == nil {
		l = &lane{}
		s.lanes[nr.AgentID] = l
	}
	var w *waiter
	ahead := 0
	if l.busy || len(l.queue) > 0 {
		w = &waiter{ready: make(chan struct{}), ahead: make(chan int, 1)}
		ahead = len(l.queue)
		if l.busy {
			ahead++
		}
		l.queue = append(l.queue, w)
	} else {
		l.busy = true
	}
	s.mu.Unlock()

	if onQueue != nil {
		onQueue(r.ID, ahead)
	}

	if w != nil {
	wait:
		for {
			select {
			case <-w.ready:
				break wait
			case n := <-w.ahead:
				if onQueue != nil {
					onQueue(r.ID, n)
				}
			case <-cctx.Done():
				s.mu.Lock()
				queued := removeWaiter(l, w)
				if queued {
					s.notifyLocked(l)
				}
				s.mu.Unlock()
				if !queued { // the slot was handed over just now: give it on
					s.release(nr.AgentID)
				}
				// This Run never held the slot, so finishing it must not release one.
				t := &Ticket{s: s, run: r, cancel: cancel, Ctx: cctx}
				t.Finish(run.Cancelled, causeText(context.Cause(cctx)), "")
				return nil, context.Cause(cctx)
			}
		}
	}

	now := time.Now().UTC()
	r.Status, r.StartedAt = run.Running, &now
	s.save(r)
	return &Ticket{s: s, run: r, cancel: cancel, Ctx: cctx, holdsSlot: true}, nil
}

func removeWaiter(l *lane, w *waiter) bool {
	for i, x := range l.queue {
		if x == w {
			l.queue = append(l.queue[:i], l.queue[i+1:]...)
			return true
		}
	}
	return false
}

// release gives an agent's slot to the next queued Run, or frees it.
func (s *Scheduler) release(agentID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.lanes[agentID]
	if l == nil {
		return
	}
	if len(l.queue) == 0 {
		l.busy = false
		return
	}
	next := l.queue[0]
	l.queue = l.queue[1:]
	close(next.ready) // the slot stays busy: it now belongs to next
	s.notifyLocked(l)
}

// notifyLocked tells each queued Run how many Runs are now in front of it. s.mu must be held.
func (s *Scheduler) notifyLocked(l *lane) {
	for i, w := range l.queue {
		select { // keep only the latest number
		case <-w.ahead:
		default:
		}
		w.ahead <- i + 1 // the Run holding the slot, plus those ahead in the queue
	}
}

// Cancel stops a Run that has not finished: a queued Run is removed from its queue, a running
// one has its context cancelled (so its model call stops and the partial reply is kept), and the
// Runs it started are cancelled with it. It returns store.ErrNotFound for an unknown Run and
// ErrNotActive for a finished one.
func (s *Scheduler) Cancel(ctx context.Context, id string) error {
	s.mu.Lock()
	e := s.active[id]
	s.mu.Unlock()
	if e != nil {
		e.cancel(ErrCancelled)
		return nil
	}
	if _, err := s.st.GetRun(ctx, id); err != nil {
		return err
	}
	return ErrNotActive
}

func causeText(cause error) string {
	switch {
	case errors.Is(cause, ErrCancelled), errors.Is(cause, ErrDeclined), errors.Is(cause, ErrApprovalTimeout):
		return cause.Error()
	}
	return "the request ended before the run started"
}

// Approve lets a Run that is awaiting approval go on to queue and run.
func (s *Scheduler) Approve(id string) error { return s.decide(id, true) }

// Reject cancels a Run that is awaiting approval.
func (s *Scheduler) Reject(id string) error { return s.decide(id, false) }

func (s *Scheduler) decide(id string, ok bool) error {
	s.mu.Lock()
	e := s.active[id]
	awaiting := e != nil && e.awaiting
	if awaiting {
		e.awaiting = false // only the first answer counts
	}
	s.mu.Unlock()
	if !awaiting {
		if e == nil {
			if _, err := s.st.GetRun(context.Background(), id); err != nil {
				return err
			}
		}
		return ErrNotAwaiting
	}
	e.decide <- ok
	return nil
}

// Ticket is a started Run. Call Finish exactly once when the work is over.
type Ticket struct {
	s      *Scheduler
	cancel context.CancelCauseFunc

	// Ctx ends when the Run is cancelled or its request ends.
	Ctx context.Context

	holdsSlot bool // false for a Run cancelled before it started

	mu   sync.Mutex
	run  run.Run
	done bool
}

// Run returns a copy of the Run as it is now.
func (t *Ticket) Run() run.Run {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.run
}

// ID returns the Run's ID.
func (t *Ticket) ID() string { return t.Run().ID }

// SetInput records the message that holds the task.
func (t *Ticket) SetInput(messageID string) {
	t.update(func(r *run.Run) { r.InputMessageID = messageID })
}

// SetStatus moves a Run between Running and Waiting.
func (t *Ticket) SetStatus(st run.Status) {
	t.update(func(r *run.Run) { r.Status = st })
}

func (t *Ticket) update(f func(*run.Run)) {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return
	}
	f(&t.run)
	r := t.run
	t.mu.Unlock()
	t.s.save(r)
}

// Finish ends the Run with a final status (done, failed or cancelled), an explanation for a
// failure, and the reply message if there is one. Only the first call counts.
func (t *Ticket) Finish(status run.Status, errText, outputMessageID string) {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return
	}
	t.done = true
	now := time.Now().UTC()
	t.run.Status, t.run.Error, t.run.FinishedAt = status, errText, &now
	if outputMessageID != "" {
		t.run.OutputMessageID = outputMessageID
	}
	r := t.run
	t.mu.Unlock()

	t.s.save(r)
	t.cancel(nil) // free the context
	t.s.mu.Lock()
	delete(t.s.active, r.ID)
	t.s.mu.Unlock()
	if t.holdsSlot {
		t.s.release(r.AgentID)
	}
}
