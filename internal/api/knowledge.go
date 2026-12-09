package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"crux/internal/agent"
	"crux/internal/knowledge"
	"crux/internal/store"
)

func (s *Server) registerKnowledgeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/knowledge", s.auth(s.listFacts))
	mux.HandleFunc("POST /v1/knowledge", s.auth(s.addFact))
	mux.HandleFunc("GET /v1/knowledge/{id}", s.auth(s.getFact))
	mux.HandleFunc("PATCH /v1/knowledge/{id}", s.auth(s.editFact))
	mux.HandleFunc("DELETE /v1/knowledge/{id}", s.auth(s.deleteFact))
}

// agentFor resolves the agent named in the request, or the default agent.
func (s *Server) agentFor(w http.ResponseWriter, r *http.Request, ref string) (agent.Agent, bool) {
	var (
		a   agent.Agent
		err error
	)
	if ref == "" {
		a, _, err = s.Store.DefaultAgent(r.Context())
	} else {
		a, _, err = s.Store.GetAgent(r.Context(), ref)
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_agent", "no such agent")
		return a, false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return a, false
	}
	return a, true
}

func (s *Server) listFacts(w http.ResponseWriter, r *http.Request) {
	a, ok := s.agentFor(w, r, r.URL.Query().Get("agent"))
	if !ok {
		return
	}
	facts, err := s.Orch.Knowledge.List(r.Context(), a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if facts == nil {
		writeJSON(w, http.StatusOK, []struct{}{})
		return
	}
	writeJSON(w, http.StatusOK, facts)
}

type addFactRequest struct {
	Agent   string `json:"agent"`
	Content string `json:"content"`
}

func (s *Server) addFact(w http.ResponseWriter, r *http.Request) {
	var req addFactRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	a, ok := s.agentFor(w, r, req.Agent)
	if !ok {
		return
	}
	f, err := s.Orch.Knowledge.Add(r.Context(), a.ID, req.Content)
	if errors.Is(err, knowledge.ErrEmpty) {
		writeError(w, http.StatusBadRequest, "empty", err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) getFact(w http.ResponseWriter, r *http.Request) {
	f, err := s.Store.GetFact(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_fact", "no such fact")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) editFact(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	f, err := s.Orch.Knowledge.Edit(r.Context(), r.PathValue("id"), req.Content)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "unknown_fact", "no such fact")
	case errors.Is(err, knowledge.ErrEmpty):
		writeError(w, http.StatusBadRequest, "empty", err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	default:
		writeJSON(w, http.StatusOK, f)
	}
}

func (s *Server) deleteFact(w http.ResponseWriter, r *http.Request) {
	err := s.Orch.Knowledge.Delete(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "unknown_fact", "no such fact")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	}
}
