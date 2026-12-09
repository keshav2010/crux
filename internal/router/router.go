// Package router applies an agent's binding policy to a model call: retries for temporary
// outages, fallback to alternative models, sticky failover until the primary recovers, and
// promotion of a fallback when the primary model is removed. See docs/ENTITIES.md.
package router

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"crux/internal/agent"
	"crux/internal/provider"
	"crux/internal/providers"
	"crux/internal/registry"
	"crux/internal/store"
)

// Config tunes retry and recovery behaviour.
type Config struct {
	Attempts      int           // tries per model for a temporary failure
	Backoff       time.Duration // first wait between tries; doubles each time
	ProbeEvery    time.Duration // how often a failed-over primary is checked
	HealthyStreak int           // consecutive healthy checks before switching back
}

// DefaultConfig matches docs/ENTITIES.md: 3 attempts with exponential backoff.
func DefaultConfig() Config {
	return Config{Attempts: 3, Backoff: 300 * time.Millisecond, ProbeEvery: 30 * time.Second, HealthyStreak: 2}
}

// Unable means the agent cannot serve the request. Reason completes the sentence
// "underlying model <model> is <reason>".
type Unable struct{ Reason string }

func (u *Unable) Error() string { return "unable to serve: " + u.Reason }

// Opened is a started reply stream.
type Opened struct {
	Events   <-chan provider.Event
	Model    string // registry ID of the model that is answering
	Fallback bool   // true when that is not the agent's primary model
}

// Router applies binding policies.
type Router struct {
	Store store.Store
	Build *providers.Builder
	Cfg   Config

	mu       sync.Mutex
	failover map[string]*failState // by agent ID
}

type failState struct {
	model  string // the fallback currently in use
	streak int    // consecutive healthy probes of the primary
}

// New returns a router with the default configuration.
func New(st store.Store, b *providers.Builder) *Router {
	if b == nil {
		b = providers.NewBuilder(nil)
	}
	return &Router{Store: st, Build: b, Cfg: DefaultConfig(), failover: map[string]*failState{}}
}

// Degraded reports the fallback an agent is currently failed over to, if any.
func (r *Router) Degraded(agentID string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if fs := r.failover[agentID]; fs != nil {
		return fs.model, true
	}
	return "", false
}

// Open starts a reply for the agent according to its binding. mkReq builds the provider
// request for a given model (the model name differs per candidate).
func (r *Router) Open(ctx context.Context, ag agent.Agent, bd agent.Binding, mkReq func(registry.Model) provider.Request) (*Opened, error) {
	bd, err := r.resolvePrimary(ctx, bd)
	if err != nil {
		return nil, err
	}

	// Sticky failover: keep using the fallback until the primary is healthy again.
	if bd.OnOutage == agent.OutageFailoverUntilRecovered {
		if active, ok := r.Degraded(ag.ID); ok {
			if o, err := r.alternatives(ctx, bd, mkReq, active); err == nil {
				r.setFailover(ag.ID, o.Model)
				return o, nil
			}
			r.clearFailover(ag.ID) // nothing usable: fall through and try the primary again
		}
	}

	o, err := r.attempt(ctx, bd.Model, mkReq)
	if err == nil {
		return o, nil
	}
	if !provider.IsTransient(err) || ctx.Err() != nil {
		return nil, unable(err)
	}

	// The primary has a temporary outage. The policy decides what happens next.
	switch bd.OnOutage {
	case agent.OutageRetryThenAlternative, agent.OutageFailoverUntilRecovered:
		alt, altErr := r.alternatives(ctx, bd, mkReq, "")
		if altErr != nil {
			return nil, unable(err)
		}
		if bd.OnOutage == agent.OutageFailoverUntilRecovered {
			r.setFailover(ag.ID, alt.Model)
			slog.Warn("agent failed over", "agent", ag.Name, "primary", bd.Model, "fallback", alt.Model)
		}
		return alt, nil
	}
	return nil, unable(err)
}

// unable maps a provider error to the notice reason.
func unable(err error) error {
	var u *Unable
	switch {
	case errors.As(err, &u):
		return u
	case errors.Is(err, provider.ErrModelNotFound):
		return &Unable{Reason: "not installed"}
	case errors.Is(err, provider.ErrAuth):
		return &Unable{Reason: "auth_failed"}
	default:
		return &Unable{Reason: "unreachable"}
	}
}

// resolvePrimary makes sure the primary model is still registered. If it was removed and the
// policy is promote_fallback, the first valid fallback becomes the primary.
func (r *Router) resolvePrimary(ctx context.Context, bd agent.Binding) (agent.Binding, error) {
	_, err := r.Store.GetModel(ctx, bd.Model)
	if err == nil {
		return bd, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return bd, err
	}
	if bd.OnRemoval == agent.RemovalPromoteFallback {
		if nb, ok := r.promote(ctx, bd); ok {
			return nb, nil
		}
	}
	return bd, &Unable{Reason: "removed"}
}

// promote makes the first registered fallback the primary and persists the change.
func (r *Router) promote(ctx context.Context, bd agent.Binding) (agent.Binding, bool) {
	for i, fb := range bd.Fallbacks {
		if _, err := r.Store.GetModel(ctx, fb.Model); err != nil {
			continue
		}
		nb := bd
		nb.Model = fb.Model
		nb.Fallbacks = append(append([]agent.Fallback{}, bd.Fallbacks[:i]...), bd.Fallbacks[i+1:]...)
		if err := r.Store.SetBinding(ctx, nb); err != nil {
			slog.Error("promote fallback failed", "agent_id", bd.AgentID, "err", err)
			return bd, false
		}
		slog.Warn("primary model removed; fallback promoted", "agent_id", bd.AgentID, "removed", bd.Model, "new_primary", nb.Model)
		return nb, true
	}
	return bd, false
}

// HandleRemoval promotes fallbacks for every agent whose primary model was just removed
// and whose policy is promote_fallback. It returns the names of the agents it changed.
func (r *Router) HandleRemoval(ctx context.Context, modelID string) ([]string, error) {
	recs, err := r.Store.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, rec := range recs {
		if rec.Binding.Model == modelID && rec.Binding.OnRemoval == agent.RemovalPromoteFallback {
			if _, ok := r.promote(ctx, rec.Binding); ok {
				changed = append(changed, rec.Agent.Name)
			}
		}
	}
	return changed, nil
}

// attempt opens a stream on one model, retrying temporary failures. It waits for the first
// event so that a failure before any output can still trigger a retry or a fallback.
func (r *Router) attempt(ctx context.Context, modelID string, mkReq func(registry.Model) provider.Request) (*Opened, error) {
	m, err := r.Store.GetModel(ctx, modelID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, &Unable{Reason: "removed"}
	}
	if err != nil {
		return nil, err
	}
	rp, err := r.Store.GetProvider(ctx, m.Provider)
	if errors.Is(err, store.ErrNotFound) {
		return nil, &Unable{Reason: "removed"}
	}
	if err != nil {
		return nil, err
	}
	p, err := r.Build.New(rp)
	if err != nil {
		return nil, err
	}
	req := mkReq(m)

	attempts := max(r.Cfg.Attempts, 1)
	var last error
	for i := 0; i < attempts; i++ {
		if i > 0 && r.Cfg.Backoff > 0 {
			select {
			case <-time.After(r.Cfg.Backoff << (i - 1)):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		ch, err := p.Stream(ctx, req)
		if err == nil {
			ch, err = prime(ctx, ch)
		}
		if err == nil {
			return &Opened{Events: ch, Model: modelID}, nil
		}
		last = err
		if !provider.IsTransient(err) || ctx.Err() != nil {
			return nil, err
		}
	}
	return nil, last
}

// prime waits for the first event. An error there is returned; otherwise the first event is
// put back in front of the rest of the stream.
func prime(ctx context.Context, ch <-chan provider.Event) (<-chan provider.Event, error) {
	var first provider.Event
	var ok bool
	select {
	case first, ok = <-ch:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if !ok {
		out := make(chan provider.Event)
		close(out)
		return out, nil
	}
	if first.Err != nil {
		return nil, first.Err
	}
	out := make(chan provider.Event)
	go func() {
		defer close(out)
		send := func(ev provider.Event) bool {
			select {
			case out <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if !send(first) {
			return
		}
		for ev := range ch {
			if !send(ev) {
				return
			}
		}
	}()
	return out, nil
}

// alternatives tries the eligible fallbacks in order, starting with preferred if given.
func (r *Router) alternatives(ctx context.Context, bd agent.Binding, mkReq func(registry.Model) provider.Request, preferred string) (*Opened, error) {
	order := make([]agent.Fallback, 0, len(bd.Fallbacks))
	for _, fb := range bd.Fallbacks {
		if fb.Model == preferred {
			order = append([]agent.Fallback{fb}, order...)
		} else {
			order = append(order, fb)
		}
	}
	var last error = errors.New("no eligible fallback")
	for _, fb := range order {
		if !r.eligible(ctx, fb, mkReq) {
			continue
		}
		o, err := r.attempt(ctx, fb.Model, mkReq)
		if err == nil {
			o.Fallback = true
			return o, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

// eligible reports whether a fallback may answer this request: the model must exist, a remote
// model needs explicit opt-in, and the request must fit its context window.
func (r *Router) eligible(ctx context.Context, fb agent.Fallback, mkReq func(registry.Model) provider.Request) bool {
	m, err := r.Store.GetModel(ctx, fb.Model)
	if err != nil {
		return false
	}
	rp, err := r.Store.GetProvider(ctx, m.Provider)
	if err != nil {
		return false
	}
	if providers.Remote(rp.Type) && !fb.AllowRemote {
		return false
	}
	if m.ContextWindow > 0 && estimateTokens(mkReq(m)) > m.ContextWindow {
		return false
	}
	return true
}

// estimateTokens is a rough size check (about 4 characters per token).
func estimateTokens(req provider.Request) int {
	chars := utf8.RuneCountInString(req.System)
	for _, m := range req.Messages {
		chars += utf8.RuneCountInString(m.Content)
	}
	return (chars + 3) / 4
}

func (r *Router) setFailover(agentID, model string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if fs := r.failover[agentID]; fs != nil {
		fs.model = model
		return
	}
	r.failover[agentID] = &failState{model: model}
}

func (r *Router) clearFailover(agentID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.failover, agentID)
}

// ProbeAll checks the primary model of every failed-over agent and switches the agent back
// after HealthyStreak consecutive healthy checks.
func (r *Router) ProbeAll(ctx context.Context) {
	r.mu.Lock()
	ids := make([]string, 0, len(r.failover))
	for id := range r.failover {
		ids = append(ids, id)
	}
	r.mu.Unlock()

	for _, id := range ids {
		ag, bd, err := r.Store.GetAgent(ctx, id)
		if err != nil || bd.OnOutage != agent.OutageFailoverUntilRecovered {
			r.clearFailover(id)
			continue
		}
		healthy := r.primaryHealthy(ctx, bd.Model)
		r.mu.Lock()
		if fs := r.failover[id]; fs != nil {
			if healthy {
				fs.streak++
			} else {
				fs.streak = 0
			}
			if fs.streak >= max(r.Cfg.HealthyStreak, 1) {
				delete(r.failover, id)
				slog.Info("agent recovered", "agent", ag.Name, "primary", bd.Model)
			}
		}
		r.mu.Unlock()
	}
}

func (r *Router) primaryHealthy(ctx context.Context, modelID string) bool {
	m, err := r.Store.GetModel(ctx, modelID)
	if err != nil {
		return false
	}
	rp, err := r.Store.GetProvider(ctx, m.Provider)
	if err != nil {
		return false
	}
	p, err := r.Build.New(rp)
	if err != nil {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	switch c := p.(type) {
	case provider.ModelChecker:
		return c.CheckModel(pctx, m.Name) == nil
	case provider.Checker:
		return c.Check(pctx) == nil
	}
	return true
}

// Run probes failed-over agents every ProbeEvery until ctx ends.
func (r *Router) Run(ctx context.Context) {
	t := time.NewTicker(r.Cfg.ProbeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.ProbeAll(ctx)
		}
	}
}
