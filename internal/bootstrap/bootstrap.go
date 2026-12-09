// Package bootstrap performs first-time setup (`crux init`).
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"time"

	"crux/internal/agent"
	"crux/internal/embedding"
	"crux/internal/ids"
	"crux/internal/provider/stub"
	"crux/internal/registry"
	"crux/internal/store"
)

// ErrAlreadyInitialised is returned when a default agent already exists.
var ErrAlreadyInitialised = errors.New("already initialised: a default agent exists")

// DefaultPersona is used when none is given.
const DefaultPersona = "You are a helpful assistant."

// Init registers the stub provider and its models, then creates the default agent bound
// to stub/echo. Until real providers arrive (M1, M2) this is what makes `crux ask` work.
func Init(ctx context.Context, st store.Store, name, persona string) (agent.Agent, agent.Binding, error) {
	if !agent.ValidName(name) {
		return agent.Agent{}, agent.Binding{}, fmt.Errorf("invalid agent name %q: use letters, digits, '-' and '_'", name)
	}
	if _, _, err := st.DefaultAgent(ctx); err == nil {
		return agent.Agent{}, agent.Binding{}, ErrAlreadyInitialised
	} else if !errors.Is(err, store.ErrNotFound) {
		return agent.Agent{}, agent.Binding{}, err
	}
	if persona == "" {
		persona = DefaultPersona
	}
	now := time.Now().UTC()
	if err := st.UpsertProvider(ctx, registry.Provider{Name: "stub", Type: "stub", CreatedAt: now}); err != nil {
		return agent.Agent{}, agent.Binding{}, err
	}
	for _, name := range []string{stub.ModelEcho, stub.ModelDown} {
		m := registry.Model{
			ID: registry.ModelID("stub", name), Provider: "stub", Name: name,
			ContextWindow: 8192, Tools: name == stub.ModelEcho, CreatedAt: now,
		}
		if err := st.UpsertModel(ctx, m); err != nil {
			return agent.Agent{}, agent.Binding{}, err
		}
	}
	// Until the user sets up an Ollama embedding model, threading uses the built-in lexical one.
	if _, err := (&embedding.Service{Store: st}).Config(ctx); errors.Is(err, embedding.ErrNotConfigured) {
		if err := (&embedding.Service{Store: st}).Save(ctx, embedding.Config{Provider: "stub", Model: stub.ModelHash}); err != nil {
			return agent.Agent{}, agent.Binding{}, err
		}
	}
	a := agent.Agent{ID: ids.New("agt"), Name: name, Persona: persona, IsDefault: true, CreatedAt: now}
	b := agent.Binding{
		AgentID:   a.ID,
		Model:     registry.ModelID("stub", stub.ModelEcho),
		OnOutage:  agent.OutageRetry,
		OnRemoval: agent.RemovalFail,
	}
	if err := st.CreateAgent(ctx, a, b); err != nil {
		if errors.Is(err, store.ErrExists) {
			return agent.Agent{}, agent.Binding{}, fmt.Errorf("agent %q already exists", name)
		}
		return agent.Agent{}, agent.Binding{}, err
	}
	return a, b, nil
}
