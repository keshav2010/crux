package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"crux/internal/run"
	"crux/internal/scheduler"
	"crux/internal/store"
)

// RunView is a Run as shown to clients, with the agent's name added.
type RunView struct {
	run.Run
	Agent string `json:"agent"` // the agent doing the work
	// RequesterName is the name of the requesting agent; empty for a Run a person started.
	RequesterName string `json:"requester_name,omitempty"`
}

// runViews adds agent names to Runs.
func (s *Server) runViews(r *http.Request, runs []run.Run) ([]RunView, error) {
	recs, err := s.Store.ListAgents(r.Context())
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, rec := range recs {
		names[rec.Agent.ID] = rec.Agent.Name
	}
	out := make([]RunView, 0, len(runs))
	for _, ru := range runs {
		v := RunView{Run: ru, Agent: names[ru.AgentID]}
		if id, ok := strings.CutPrefix(ru.Requester, "agent:"); ok {
			v.RequesterName = names[id]
		}
		out = append(out, v)
	}
	return out, nil
}

// GET /v1/runs?agent=<name|id>&status=queued,running&requester=<user|agent:id>&parent=<run id>&limit=<n>
func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := run.Filter{Requester: q.Get("requester"), ParentRunID: q.Get("parent")}
	if ref := q.Get("agent"); ref != "" {
		a, _, err := s.Store.GetAgent(r.Context(), ref)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "unknown_agent", "no such agent")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		f.AgentID = a.ID
	}
	if v := q.Get("status"); v != "" {
		for _, name := range strings.Split(v, ",") {
			st := run.Status(strings.TrimSpace(name))
			if !st.Valid() {
				writeError(w, http.StatusBadRequest, "bad_request", "unknown status "+strconv.Quote(name))
				return
			}
			f.Statuses = append(f.Statuses, st)
		}
	}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && n <= 500 {
		f.Limit = n
	}
	runs, err := s.Store.ListRuns(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	views, err := s.runViews(r, runs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, views)
}

// GET /v1/runs/{id}: the Run, and the IDs of the Runs it started.
func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	ru, err := s.Store.GetRun(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_run", "no such run")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	kids, err := s.Store.ListRuns(r.Context(), run.Filter{ParentRunID: ru.ID, Limit: 500})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	views, err := s.runViews(r, []run.Run{ru})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	children := make([]string, 0, len(kids))
	for i := len(kids) - 1; i >= 0; i-- { // oldest first
		children = append(children, kids[i].ID)
	}
	writeJSON(w, http.StatusOK, struct {
		RunView
		Children []string `json:"children"`
	}{views[0], children})
}

// POST /v1/runs/{id}/cancel
func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	err := s.Orch.Sched.Cancel(r.Context(), r.PathValue("id"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "cancelling"})
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "unknown_run", "no such run")
	case errors.Is(err, scheduler.ErrNotActive):
		writeError(w, http.StatusConflict, "run_finished", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// POST /v1/runs/{id}/approve lets a delegated Run that is waiting for the user go ahead. With
// {"remember": true} the requesting agent may delegate to this agent from now on without asking.
func (s *Server) approveRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Remember bool `json:"remember"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
	}
	s.decideRun(w, r, func(id string) error { return s.Orch.ApproveRun(r.Context(), id, req.Remember) })
}

// POST /v1/runs/{id}/reject cancels a delegated Run that is waiting for the user.
func (s *Server) rejectRun(w http.ResponseWriter, r *http.Request) {
	s.decideRun(w, r, s.Orch.Sched.Reject)
}

func (s *Server) decideRun(w http.ResponseWriter, r *http.Request, f func(id string) error) {
	err := f(r.PathValue("id"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ok"})
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "unknown_run", "no such run")
	case errors.Is(err, scheduler.ErrNotAwaiting):
		writeError(w, http.StatusConflict, "not_awaiting_approval", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// GET /v1/events streams Run changes as server-sent events: a "snapshot" event with every Run
// that has not finished, then a "run" event with the Run's new state each time one changes.
// The subscription starts before the snapshot is read, so no change is missed; a change may
// repeat what the snapshot already showed.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	sse, ok := newSSE(w)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "streaming not supported")
		return
	}
	changes, stop := s.Orch.Sched.Subscribe()
	defer stop()
	active, err := s.Store.ListRuns(r.Context(), run.Filter{
		Statuses: []run.Status{run.AwaitingApproval, run.Queued, run.Running, run.Waiting}, Limit: 500,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	views, err := s.runViews(r, active)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	sse.send("snapshot", views)
	for {
		select {
		case <-r.Context().Done():
			return
		case ru := <-changes:
			vs, err := s.runViews(r, []run.Run{ru})
			if err != nil {
				continue
			}
			sse.send("run", vs[0])
		}
	}
}
