package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"crux/internal/agent"
	"crux/internal/hardware"
	"crux/internal/provider"
	"crux/internal/providers"
	"crux/internal/registry"
	"crux/internal/secrets"
	"crux/internal/store"
)

// ProviderView is a provider with its current health.
type ProviderView struct {
	registry.Provider
	Health string `json:"health"` // healthy or unreachable
	Error  string `json:"error,omitempty"`
}

// ModelView is a registry model with the health of its provider.
type ModelView struct {
	registry.Model
	Health string `json:"health"`
}

// BoundAgent says what happens to an agent if its model goes away.
type BoundAgent struct {
	Name      string `json:"name"`
	OnRemoval string `json:"on_removal"`
	Outcome   string `json:"outcome"`
}

// ModelDetail is a model plus the agents bound to it (the removal impact preview).
type ModelDetail struct {
	ModelView
	Agents []BoundAgent `json:"agents"`
}

// SystemView describes the machine and suggests local models.
type SystemView struct {
	RAMGB       float64               `json:"ram_gb"`
	Suggestions []hardware.Suggestion `json:"suggestions"`
}

func (s *Server) registerRegistryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/system", s.auth(s.system))
	mux.HandleFunc("GET /v1/catalog", s.auth(s.catalog))
	mux.HandleFunc("GET /v1/providers/{name}/installed", s.auth(s.installedModels))
	mux.HandleFunc("POST /v1/providers", s.auth(s.addProvider))
	mux.HandleFunc("GET /v1/providers", s.auth(s.listProviders))
	mux.HandleFunc("GET /v1/providers/{name}", s.auth(s.getProvider))
	mux.HandleFunc("DELETE /v1/providers/{name}", s.auth(s.deleteProvider))
	mux.HandleFunc("POST /v1/provider-tests", s.auth(s.testProvider))
	mux.HandleFunc("POST /v1/models", s.auth(s.addModel))
	mux.HandleFunc("GET /v1/models", s.auth(s.listModels))
	mux.HandleFunc("GET /v1/models/{id...}", s.auth(s.getModel))
	mux.HandleFunc("DELETE /v1/models/{id...}", s.auth(s.deleteModel))
	mux.HandleFunc("POST /v1/model-tests", s.auth(s.testModel))
	mux.HandleFunc("POST /v1/agents", s.auth(s.createAgent))
	mux.HandleFunc("PATCH /v1/agents/{ref}", s.auth(s.patchAgent))
	mux.HandleFunc("DELETE /v1/agents/{ref}", s.auth(s.deleteAgent))
}

func (s *Server) system(w http.ResponseWriter, _ *http.Request) {
	info := hardware.Detect()
	writeJSON(w, http.StatusOK, SystemView{RAMGB: info.RAMGB(), Suggestions: hardware.Suggest(info)})
}

// CatalogView is the built-in model catalog with how well each model fits this machine.
type CatalogView struct {
	RAMGB  float64                 `json:"ram_gb"`
	Models []hardware.CatalogEntry `json:"models"`
}

func (s *Server) catalog(w http.ResponseWriter, _ *http.Request) {
	info := hardware.Detect()
	writeJSON(w, http.StatusOK, CatalogView{RAMGB: info.RAMGB(), Models: hardware.Catalog(info)})
}

// installedModels lists the models a provider already hosts, so they can be registered without a download.
func (s *Server) installedModels(w http.ResponseWriter, r *http.Request) {
	rp, err := s.Store.GetProvider(r.Context(), r.PathValue("name"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_provider", "no such provider")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	impl, err := s.builder().New(rp)
	if err != nil {
		writeError(w, http.StatusBadRequest, "unsupported_type", err.Error())
		return
	}
	l, ok := impl.(provider.Lister)
	if !ok {
		writeJSON(w, http.StatusOK, []provider.InstalledModel{})
		return
	}
	out, err := l.ListInstalled(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "provider_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// --- providers ---

func (s *Server) providerHealth(ctx context.Context, p registry.Provider) (string, string) {
	impl, err := s.builder().New(p)
	if err != nil {
		return "unreachable", err.Error()
	}
	if c, ok := impl.(provider.Checker); ok {
		if err := c.Check(ctx); err != nil {
			return "unreachable", err.Error()
		}
	}
	return "healthy", ""
}

func (s *Server) providerView(ctx context.Context, p registry.Provider) ProviderView {
	h, e := s.providerHealth(ctx, p)
	return ProviderView{Provider: p, Health: h, Error: e}
}

type addProviderRequest struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Endpoint string `json:"endpoint"`
	// APIKey is stored in the OS keychain and never returned or logged.
	APIKey string `json:"api_key"`
}

func supportedType(t string) bool {
	for _, u := range providers.UserTypes {
		if u == t {
			return true
		}
	}
	return false
}

func (s *Server) addProvider(w http.ResponseWriter, r *http.Request) {
	var req addProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if !supportedType(req.Type) {
		writeError(w, http.StatusBadRequest, "unsupported_type", "supported provider types: "+joinTypes())
		return
	}
	if req.Name == "" {
		req.Name = req.Type
	}
	if !registry.ValidName(req.Name) {
		writeError(w, http.StatusBadRequest, "invalid_name", "provider names use letters, digits, '-' and '_'")
		return
	}
	if req.Endpoint == "" {
		req.Endpoint = providers.DefaultEndpoint(req.Type)
	}
	if _, err := s.Store.GetProvider(r.Context(), req.Name); err == nil {
		writeError(w, http.StatusConflict, "exists", "provider "+req.Name+" already exists")
		return
	}
	if providers.NeedsKey(req.Type) {
		if req.APIKey == "" {
			writeError(w, http.StatusBadRequest, "api_key_required", req.Type+" needs an API key")
			return
		}
		if err := s.builder().Secrets.Set(secrets.ProviderKey(req.Name), req.APIKey); err != nil {
			writeError(w, http.StatusInternalServerError, "keychain", "could not store the API key in the OS keychain: "+err.Error())
			return
		}
	}
	p := registry.Provider{Name: req.Name, Type: req.Type, Endpoint: req.Endpoint, CreatedAt: time.Now().UTC()}
	if err := s.Store.UpsertProvider(r.Context(), p); err != nil {
		_ = s.builder().Secrets.Delete(secrets.ProviderKey(req.Name))
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, s.providerView(r.Context(), p))
}

func joinTypes() string {
	out := ""
	for i, t := range providers.UserTypes {
		if i > 0 {
			out += ", "
		}
		out += t
	}
	return out
}

func (s *Server) listProviders(w http.ResponseWriter, r *http.Request) {
	ps, err := s.Store.ListProviders(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]ProviderView, 0, len(ps))
	for _, p := range ps {
		out = append(out, s.providerView(r.Context(), p))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getProvider(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.GetProvider(r.Context(), r.PathValue("name"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_provider", "no such provider")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.providerView(r.Context(), p))
}

func (s *Server) deleteProvider(w http.ResponseWriter, r *http.Request) {
	err := s.Store.DeleteProvider(r.Context(), r.PathValue("name"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "unknown_provider", "no such provider")
	case errors.Is(err, store.ErrExists):
		writeError(w, http.StatusConflict, "in_use", "remove the provider's models first")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	default:
		_ = s.builder().Secrets.Delete(secrets.ProviderKey(r.PathValue("name")))
		writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
	}
}

type testRequest struct {
	ID string `json:"id"` // provider name for provider tests, model ID for model tests
}

func (s *Server) testProvider(w http.ResponseWriter, r *http.Request) {
	var req testRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	p, err := s.Store.GetProvider(r.Context(), req.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_provider", "no such provider")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.providerView(r.Context(), p))
}

// --- models ---

type addModelRequest struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
}

// addModel installs a model through its provider (streaming download progress) and registers it.
func (s *Server) addModel(w http.ResponseWriter, r *http.Request) {
	var req addModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Provider == "" || req.Name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "provider and name are required")
		return
	}
	rp, err := s.Store.GetProvider(r.Context(), req.Provider)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_provider", "no such provider; add it with `crux providers add`")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	impl, err := s.builder().New(rp)
	if err != nil {
		writeError(w, http.StatusBadRequest, "unsupported_type", err.Error())
		return
	}
	mgr, ok := impl.(provider.Manager)
	if !ok {
		writeError(w, http.StatusBadRequest, "not_manageable", "this provider does not install models")
		return
	}
	sse, ok := newSSE(w)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "streaming not supported")
		return
	}
	fail := func(err error) {
		status, code := http.StatusBadGateway, "provider_error"
		if errors.Is(err, provider.ErrModelNotFound) {
			status, code = http.StatusNotFound, "model_not_found"
		}
		if !sse.started {
			writeError(w, status, code, err.Error())
			return
		}
		var eb ErrorBody
		eb.Error.Code, eb.Error.Message = code, err.Error()
		sse.send("error", eb)
	}

	if err := mgr.Pull(r.Context(), req.Name, func(p provider.Progress) { sse.send("progress", p) }); err != nil {
		fail(err)
		return
	}
	caps, err := mgr.Describe(r.Context(), req.Name)
	if err != nil {
		fail(err)
		return
	}
	m := registry.Model{
		ID: registry.ModelID(req.Provider, req.Name), Provider: req.Provider, Name: req.Name,
		ContextWindow: caps.ContextWindow, Vision: caps.Vision, Tools: caps.Tools, CreatedAt: time.Now().UTC(),
	}
	if err := s.Store.UpsertModel(r.Context(), m); err != nil {
		fail(err)
		return
	}
	sse.send("done", ModelView{Model: m, Health: "healthy"})
}

func (s *Server) modelViews(ctx context.Context) ([]ModelView, error) {
	ms, err := s.Store.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	healthByProvider := map[string]string{}
	out := make([]ModelView, 0, len(ms))
	for _, m := range ms {
		h, seen := healthByProvider[m.Provider]
		if !seen {
			h = "unreachable"
			if p, err := s.Store.GetProvider(ctx, m.Provider); err == nil {
				h, _ = s.providerHealth(ctx, p)
			}
			healthByProvider[m.Provider] = h
		}
		out = append(out, ModelView{Model: m, Health: h})
	}
	return out, nil
}

func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	out, err := s.modelViews(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, err := s.Store.GetModel(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_model", "no such model")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	view := ModelView{Model: m, Health: "unreachable"}
	if p, err := s.Store.GetProvider(r.Context(), m.Provider); err == nil {
		view.Health, _ = s.providerHealth(r.Context(), p)
	}
	detail := ModelDetail{ModelView: view, Agents: []BoundAgent{}}
	recs, err := s.Store.ListAgents(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	for _, rec := range recs {
		if rec.Binding.Model != id {
			continue
		}
		outcome := "becomes unavailable until you rebind it"
		if rec.Binding.OnRemoval == agent.RemovalPromoteFallback {
			outcome = "first valid fallback becomes its primary model"
		}
		detail.Agents = append(detail.Agents, BoundAgent{Name: rec.Agent.Name, OnRemoval: rec.Binding.OnRemoval, Outcome: outcome})
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) deleteModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, err := s.Store.GetModel(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_model", "no such model")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if r.URL.Query().Get("purge") == "true" {
		rp, err := s.Store.GetProvider(r.Context(), m.Provider)
		if err == nil {
			if impl, err := s.builder().New(rp); err == nil {
				if mgr, ok := impl.(provider.Manager); ok {
					if err := mgr.Remove(r.Context(), m.Name); err != nil && !errors.Is(err, provider.ErrModelNotFound) {
						writeError(w, http.StatusBadGateway, "provider_error", err.Error())
						return
					}
				}
			}
		}
	}
	if err := s.Store.DeleteModel(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	// Agents whose policy is promote_fallback switch to their fallback right away.
	promoted, err := s.Orch.Router.HandleRemoval(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if promoted == nil {
		promoted = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "removed", "promoted": promoted})
}

// testModel does a tiny round trip: it streams a short reply and reports success once a token arrives.
func (s *Server) testModel(w http.ResponseWriter, r *http.Request) {
	var req testRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	m, err := s.Store.GetModel(r.Context(), req.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_model", "no such model")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	rp, err := s.Store.GetProvider(r.Context(), m.Provider)
	if err != nil {
		writeError(w, http.StatusNotFound, "unknown_provider", "the model's provider is not registered")
		return
	}
	impl, err := s.builder().New(rp)
	if err != nil {
		writeError(w, http.StatusBadRequest, "unsupported_type", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	ch, err := impl.Stream(ctx, provider.Request{
		Model: m.Name, Messages: []provider.Message{{Role: provider.RoleUser, Content: "Reply with the single word OK."}},
	})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	for ev := range ch {
		if ev.Err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": ev.Err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "the model returned no output"})
}
