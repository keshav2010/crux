// Package api is the daemon's local HTTP API: REST for management, SSE for streaming.
// Every /v1 endpoint except health requires the local bearer token.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"crux/internal/agent"
	"crux/internal/bootstrap"
	"crux/internal/orchestrator"
	"crux/internal/providers"
	"crux/internal/scheduler"
	"crux/internal/store"
	"crux/internal/web"
)

// Server serves the API.
type Server struct {
	Orch     *orchestrator.Orchestrator
	Store    store.Store
	Token    string
	Version  string
	Shutdown func() // called by POST /v1/shutdown; may be nil
}

// ErrorBody is the JSON shape of every error response.
type ErrorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Result *orchestrator.Result `json:"result,omitempty"`
}

// AgentView is an agent as returned by the API, with its binding and derived state.
type AgentView struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Persona   string           `json:"persona"`
	IsDefault bool             `json:"is_default"`
	Model     string           `json:"model"`
	Fallbacks []agent.Fallback `json:"fallbacks"`
	OnOutage  string           `json:"on_outage"`
	OnRemoval string           `json:"on_removal"`
	// Delegation says whether this agent may hand work to others; Allow holds agent IDs.
	Delegation agent.Delegation `json:"delegation"`
	State      string           `json:"state"`              // ready, degraded (on a fallback) or unavailable
	Warnings   []string         `json:"warnings,omitempty"` // set when creating or editing
}

// builder returns the provider builder shared with the router.
func (s *Server) builder() *providers.Builder { return s.Orch.Router.Build }

// Handler returns the HTTP handler for the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.health)
	mux.HandleFunc("POST /v1/init", s.auth(s.init))
	mux.HandleFunc("GET /v1/agents", s.auth(s.listAgents))
	mux.HandleFunc("GET /v1/agents/{ref}", s.auth(s.getAgent))
	mux.HandleFunc("GET /v1/agents/{ref}/messages", s.auth(s.agentMessages))
	mux.HandleFunc("GET /v1/messages/{id}/context", s.auth(s.messageContext))
	mux.HandleFunc("POST /v1/ask", s.auth(s.ask))
	mux.HandleFunc("GET /v1/runs", s.auth(s.listRuns))
	mux.HandleFunc("GET /v1/runs/{id}", s.auth(s.getRun))
	mux.HandleFunc("POST /v1/runs/{id}/cancel", s.auth(s.cancelRun))
	mux.HandleFunc("POST /v1/runs/{id}/approve", s.auth(s.approveRun))
	mux.HandleFunc("POST /v1/runs/{id}/reject", s.auth(s.rejectRun))
	mux.HandleFunc("GET /v1/events", s.auth(s.events))
	mux.HandleFunc("POST /v1/shutdown", s.auth(s.shutdown))
	s.registerRegistryRoutes(mux)
	s.registerThreadRoutes(mux)
	s.registerKnowledgeRoutes(mux)
	mux.Handle("GET /", web.Handler())
	return localOnly(mux)
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid token")
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	var b ErrorBody
	b.Error.Code, b.Error.Message = code, msg
	writeJSON(w, status, b)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.Version})
}

func (s *Server) shutdown(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "shutting down"})
	if s.Shutdown != nil {
		go s.Shutdown()
	}
}

// --- init and agents ---

type initRequest struct {
	Name    string `json:"name"`
	Persona string `json:"persona"`
}

func (s *Server) init(w http.ResponseWriter, r *http.Request) {
	var req initRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.Name == "" {
		req.Name = "main"
	}
	a, b, err := bootstrap.Init(r.Context(), s.Store, req.Name, req.Persona)
	switch {
	case errors.Is(err, bootstrap.ErrAlreadyInitialised):
		writeError(w, http.StatusConflict, "already_initialised", err.Error())
	case err != nil:
		writeError(w, http.StatusBadRequest, "init_failed", err.Error())
	default:
		writeJSON(w, http.StatusCreated, s.view(r.Context(), store.AgentRecord{Agent: a, Binding: b}))
	}
}

func (s *Server) view(ctx context.Context, rec store.AgentRecord) AgentView {
	state := "ready"
	if _, err := s.Store.GetModel(ctx, rec.Binding.Model); err != nil {
		state = "unavailable"
	} else if _, degraded := s.Orch.Router.Degraded(rec.Agent.ID); degraded {
		state = "degraded"
	}
	fb := rec.Binding.Fallbacks
	if fb == nil {
		fb = []agent.Fallback{}
	}
	return AgentView{
		ID: rec.Agent.ID, Name: rec.Agent.Name, Persona: rec.Agent.Persona, IsDefault: rec.Agent.IsDefault,
		Model: rec.Binding.Model, Fallbacks: fb, OnOutage: rec.Binding.OnOutage, OnRemoval: rec.Binding.OnRemoval,
		Delegation: rec.Agent.Delegation, State: state,
	}
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	recs, err := s.Store.ListAgents(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]AgentView, 0, len(recs))
	for _, rec := range recs {
		out = append(out, s.view(r.Context(), rec))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	a, b, err := s.Store.GetAgent(r.Context(), r.PathValue("ref"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_agent", "no such agent")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.view(r.Context(), store.AgentRecord{Agent: a, Binding: b}))
}

// --- ask ---

type askRequest struct {
	Message string `json:"message"`
	// Agent routes the message to this agent (name or ID). Without it, a mention at the start
	// of the message routes it, and otherwise it goes to the default agent.
	Agent string `json:"agent"`
	// Stream selects Server-Sent Events (default) or a single JSON response.
	Stream *bool `json:"stream"`
}

func (s *Server) ask(w http.ResponseWriter, r *http.Request) {
	var req askRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.Stream == nil || *req.Stream {
		s.askStream(w, r, req.Agent, req.Message)
		return
	}
	res, err := s.Orch.AskAgent(r.Context(), req.Agent, req.Message, func(orchestrator.Event) {})
	if err != nil {
		status, code := classify(err)
		var b ErrorBody
		b.Error.Code, b.Error.Message, b.Result = code, err.Error(), res
		writeJSON(w, status, b)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// classify maps a turn error to an HTTP status and a stable error code.
func classify(err error) (int, string) {
	var unknown *orchestrator.UnknownAgentError
	var unable *orchestrator.UnableToServeError
	switch {
	case errors.As(err, &unknown):
		return http.StatusNotFound, "unknown_agent"
	case errors.As(err, &unable):
		return http.StatusServiceUnavailable, "unable_to_serve"
	case errors.Is(err, orchestrator.ErrNoDefaultAgent):
		return http.StatusConflict, "not_initialised"
	case errors.Is(err, orchestrator.ErrEmptyMessage):
		return http.StatusBadRequest, "empty_message"
	case errors.Is(err, context.Canceled), errors.Is(err, scheduler.ErrCancelled):
		return 499, "cancelled"
	default:
		return http.StatusInternalServerError, "internal"
	}
}

func (s *Server) askStream(w http.ResponseWriter, r *http.Request, target, message string) {
	sse, ok := newSSE(w)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "streaming not supported")
		return
	}
	send := sse.send
	_, err := s.Orch.AskAgent(r.Context(), target, message, func(e orchestrator.Event) { send(string(e.Kind), e) })
	if err == nil {
		return
	}
	status, code := classify(err)
	if !sse.started { // failed before anything streamed: a normal JSON error
		writeError(w, status, code, err.Error())
		return
	}
	var unable *orchestrator.UnableToServeError
	if errors.As(err, &unable) {
		return // the notice event already told the client
	}
	var b ErrorBody
	b.Error.Code, b.Error.Message = code, err.Error()
	send("error", b)
}

// localOnly rejects requests whose Host header is not a loopback name. The daemon listens on
// localhost only, but a web page on another site could still reach it through DNS rebinding;
// this check (together with the bearer token) stops that.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		switch strings.ToLower(strings.Trim(host, "[]")) {
		case "127.0.0.1", "localhost", "::1":
			next.ServeHTTP(w, r)
		default:
			writeError(w, http.StatusForbidden, "forbidden_host", "this API only answers on localhost")
		}
	})
}

// MessageView is a message as shown to clients. Threads are internal and not exposed.
type MessageView struct {
	ID        string    `json:"id"`
	Role      string    `json:"role"` // user, assistant or notice
	Content   string    `json:"content"`
	Model     string    `json:"model,omitempty"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	// ParentID is, for an assistant reply or a notice, the user message it answers. That ID is
	// what GET /v1/messages/{id}/context takes.
	ParentID string `json:"parent_id,omitempty"`
	// Source is empty for a message the user wrote, or "agent:<id>" for a task another agent
	// delegated; SourceName is that agent's name. RunID is the Run the message belongs to.
	Source     string `json:"source,omitempty"`
	SourceName string `json:"source_name,omitempty"`
	RunID      string `json:"run_id,omitempty"`
}

func (s *Server) agentMessages(w http.ResponseWriter, r *http.Request) {
	a, _, err := s.Store.GetAgent(r.Context(), r.PathValue("ref"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_agent", "no such agent")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	limit := 100
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 500 {
		limit = n
	}
	msgs, err := s.Store.RecentMessages(r.Context(), a.ID, limit, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	names := map[string]string{}
	if recs, err := s.Store.ListAgents(r.Context()); err == nil {
		for _, rec := range recs {
			names[rec.Agent.ID] = rec.Agent.Name
		}
	}
	out := make([]MessageView, 0, len(msgs))
	for _, m := range msgs {
		v := MessageView{ID: m.ID, Role: string(m.Role), Content: m.Content, Model: m.Model, Status: string(m.Status), CreatedAt: m.CreatedAt,
			ParentID: m.ParentID, Source: m.Source, RunID: m.RunID}
		if id, ok := strings.CutPrefix(m.Source, "agent:"); ok {
			v.SourceName = names[id]
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

// messageContext returns what the turn that started with the user message sent to the model:
// the full prompt and statistics about it.
func (s *Server) messageContext(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetContext(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no_context", "no context was recorded for this message (it is older than context recording, was cut by the per-agent limit, or is not a user message)")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, c)
}
