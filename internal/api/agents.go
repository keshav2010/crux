package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"crux/internal/agent"
	"crux/internal/ids"
	"crux/internal/providers"
	"crux/internal/store"
)

type createAgentRequest struct {
	Name      string           `json:"name"`
	Persona   string           `json:"persona"`
	Model     string           `json:"model"`
	Fallbacks []agent.Fallback `json:"fallbacks"`
	OnOutage  string           `json:"on_outage"`
	OnRemoval string           `json:"on_removal"`
	// Delegation is off unless given. Allow takes agent names or IDs.
	Delegation *agent.Delegation `json:"delegation"`
}

// resolveDelegation checks a delegation setting and turns the allowed agents into IDs. selfID is
// the agent the setting belongs to; it cannot delegate to itself.
func (s *Server) resolveDelegation(ctx context.Context, d agent.Delegation, selfID string) (agent.Delegation, error) {
	out := agent.Delegation{Enabled: d.Enabled, Allow: []string{}}
	seen := map[string]bool{}
	for _, ref := range d.Allow {
		a, _, err := s.Store.GetAgent(ctx, ref)
		if errors.Is(err, store.ErrNotFound) {
			return out, fmt.Errorf("there is no agent %q to allow", ref)
		}
		if err != nil {
			return out, err
		}
		if a.ID == selfID {
			return out, fmt.Errorf("an agent cannot delegate to itself")
		}
		if !seen[a.ID] {
			seen[a.ID] = true
			out.Allow = append(out.Allow, a.ID)
		}
	}
	return out, nil
}

// validateBinding checks a binding against the registry and returns non-fatal warnings.
func (s *Server) validateBinding(ctx context.Context, b agent.Binding) ([]string, error) {
	switch b.OnOutage {
	case agent.OutageRetry, agent.OutageRetryThenAlternative, agent.OutageFailoverUntilRecovered:
	default:
		return nil, fmt.Errorf("on_outage must be retry, retry_then_alternative or failover_until_recovered")
	}
	switch b.OnRemoval {
	case agent.RemovalFail, agent.RemovalPromoteFallback:
	default:
		return nil, fmt.Errorf("on_removal must be fail or promote_fallback")
	}
	primary, err := s.Store.GetModel(ctx, b.Model)
	if err != nil {
		return nil, fmt.Errorf("model %s is not registered; see `crux models list`", b.Model)
	}
	var warnings []string
	seen := map[string]bool{b.Model: true}
	for _, fb := range b.Fallbacks {
		if seen[fb.Model] {
			return nil, fmt.Errorf("fallback %s is listed twice or equals the primary model", fb.Model)
		}
		seen[fb.Model] = true
		m, err := s.Store.GetModel(ctx, fb.Model)
		if err != nil {
			return nil, fmt.Errorf("fallback %s is not registered; see `crux models list`", fb.Model)
		}
		if p, err := s.Store.GetProvider(ctx, m.Provider); err == nil && providers.Remote(p.Type) && !fb.AllowRemote {
			warnings = append(warnings, fmt.Sprintf("fallback %s is remote and will not be used until you allow it (--allow-remote %s)", fb.Model, fb.Model))
		}
		if m.ContextWindow > 0 && primary.ContextWindow > 0 && m.ContextWindow < primary.ContextWindow {
			warnings = append(warnings, fmt.Sprintf("fallback %s has a smaller context window (%d) than the primary (%d)", fb.Model, m.ContextWindow, primary.ContextWindow))
		}
		if primary.Vision && !m.Vision {
			warnings = append(warnings, fmt.Sprintf("fallback %s has no vision support", fb.Model))
		}
		if primary.Tools && !m.Tools {
			warnings = append(warnings, fmt.Sprintf("fallback %s has no tool support", fb.Model))
		}
	}
	return warnings, nil
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	var req createAgentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if !agent.ValidName(req.Name) {
		writeError(w, http.StatusBadRequest, "invalid_name", "agent names use letters, digits, '-' and '_'")
		return
	}
	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "model_required", "an agent always has a model: pass --model")
		return
	}
	if req.OnOutage == "" {
		req.OnOutage = agent.OutageRetry
	}
	if req.OnRemoval == "" {
		req.OnRemoval = agent.RemovalFail
	}
	a := agent.Agent{ID: ids.New("agt"), Name: req.Name, Persona: req.Persona, CreatedAt: time.Now().UTC()}
	if a.Persona == "" {
		a.Persona = "You are a helpful assistant."
	}
	if req.Delegation != nil {
		d, err := s.resolveDelegation(r.Context(), *req.Delegation, a.ID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_delegation", err.Error())
			return
		}
		a.Delegation = d
	}
	b := agent.Binding{AgentID: a.ID, Model: req.Model, Fallbacks: req.Fallbacks, OnOutage: req.OnOutage, OnRemoval: req.OnRemoval}
	warnings, err := s.validateBinding(r.Context(), b)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_binding", err.Error())
		return
	}
	if err := s.Store.CreateAgent(r.Context(), a, b); err != nil {
		if errors.Is(err, store.ErrExists) {
			writeError(w, http.StatusConflict, "exists", "agent "+req.Name+" already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	v := s.view(r.Context(), store.AgentRecord{Agent: a, Binding: b})
	v.Warnings = warnings
	writeJSON(w, http.StatusCreated, v)
}

type patchAgentRequest struct {
	Model     *string           `json:"model"`
	Persona   *string           `json:"persona"`
	Fallbacks *[]agent.Fallback `json:"fallbacks"`
	OnOutage  *string           `json:"on_outage"`
	OnRemoval *string           `json:"on_removal"`
	// Delegation replaces the agent's delegation settings. Allow takes agent names or IDs.
	Delegation *agent.Delegation `json:"delegation"`
}

func (s *Server) patchAgent(w http.ResponseWriter, r *http.Request) {
	var req patchAgentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	a, b, err := s.Store.GetAgent(r.Context(), r.PathValue("ref"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_agent", "no such agent")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	var warnings []string
	if req.Model != nil || req.Fallbacks != nil || req.OnOutage != nil || req.OnRemoval != nil {
		if req.Model != nil {
			b.Model = *req.Model
		}
		if req.Fallbacks != nil {
			b.Fallbacks = *req.Fallbacks
		}
		if req.OnOutage != nil {
			b.OnOutage = *req.OnOutage
		}
		if req.OnRemoval != nil {
			b.OnRemoval = *req.OnRemoval
		}
		if warnings, err = s.validateBinding(r.Context(), b); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_binding", err.Error())
			return
		}
		if err := s.Store.SetBinding(r.Context(), b); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	if req.Persona != nil {
		if err := s.Store.SetPersona(r.Context(), a.ID, *req.Persona); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	if req.Delegation != nil {
		d, err := s.resolveDelegation(r.Context(), *req.Delegation, a.ID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_delegation", err.Error())
			return
		}
		if err := s.Store.SetDelegation(r.Context(), a.ID, d); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	a, b, _ = s.Store.GetAgent(r.Context(), a.ID)
	v := s.view(r.Context(), store.AgentRecord{Agent: a, Binding: b})
	v.Warnings = warnings
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) deleteAgent(w http.ResponseWriter, r *http.Request) {
	a, _, err := s.Store.GetAgent(r.Context(), r.PathValue("ref"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_agent", "no such agent")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	err = s.Store.DeleteAgent(r.Context(), a.ID)
	switch {
	case errors.Is(err, store.ErrExists):
		writeError(w, http.StatusConflict, "default_agent", "the default agent cannot be deleted")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	}
}
