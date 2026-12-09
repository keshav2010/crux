package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"crux/internal/embedding"
	"crux/internal/provider"
	"crux/internal/store"
)

// EmbeddingView describes the embedding setup.
type EmbeddingView struct {
	Configured bool   `json:"configured"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	Healthy    bool   `json:"healthy"`
	Error      string `json:"error,omitempty"`
	// Builtin is true for the lexical test embedder that `crux init` sets up before Ollama is
	// available. It is not semantic; `crux embeddings setup` replaces it.
	Builtin bool `json:"builtin"`
}

func (s *Server) registerThreadRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/embeddings", s.auth(s.embeddingStatus))
	mux.HandleFunc("POST /v1/embeddings", s.auth(s.embeddingSetup))
	mux.HandleFunc("GET /v1/debug/attach/{agent}", s.auth(s.debugAttach))
}

func (s *Server) embeddingView(ctx context.Context) EmbeddingView {
	svc := s.Orch.Embeddings
	cfg, err := svc.Config(ctx)
	if err != nil {
		return EmbeddingView{Error: err.Error()}
	}
	v := EmbeddingView{Configured: true, Provider: cfg.Provider, Model: cfg.Model, Builtin: cfg.Provider == "stub"}
	if err := svc.Verify(ctx, cfg); err != nil {
		v.Error = err.Error()
	} else {
		v.Healthy = true
	}
	return v
}

func (s *Server) embeddingStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.embeddingView(r.Context()))
}

type embeddingSetupRequest struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// embeddingSetup installs the embedding model through its provider (streaming progress),
// checks that it produces vectors, and makes it the embedding model.
func (s *Server) embeddingSetup(w http.ResponseWriter, r *http.Request) {
	var req embeddingSetupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Provider == "" || req.Model == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "provider and model are required")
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
	if _, ok := impl.(provider.Embedder); !ok {
		writeError(w, http.StatusBadRequest, "no_embeddings", "provider "+req.Provider+" cannot create embeddings")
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
	if mgr, ok := impl.(provider.Manager); ok {
		if err := mgr.Pull(r.Context(), req.Model, func(p provider.Progress) { sse.send("progress", p) }); err != nil {
			fail(err)
			return
		}
	}
	cfg := embedding.Config{Provider: req.Provider, Model: req.Model}
	if err := s.Orch.Embeddings.Verify(r.Context(), cfg); err != nil {
		fail(err)
		return
	}
	if err := s.Orch.Embeddings.Save(r.Context(), cfg); err != nil {
		fail(err)
		return
	}
	sse.send("done", s.embeddingView(r.Context()))
}

func (s *Server) debugAttach(w http.ResponseWriter, r *http.Request) {
	a, _, err := s.Store.GetAgent(r.Context(), r.PathValue("agent"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "unknown_agent", "no such agent")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	limit := 20
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 500 {
		limit = n
	}
	log, err := s.Store.ListAttach(r.Context(), a.ID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, log)
}
