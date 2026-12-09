package router_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crux/internal/agent"
	"crux/internal/provider"
	"crux/internal/providers"
	"crux/internal/registry"
	"crux/internal/router"
	"crux/internal/secrets"
	"crux/internal/store"
	"crux/internal/store/sqlite"
)

type env struct {
	r  *router.Router
	st store.Store
}

func setup(t *testing.T) env {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.UpsertProvider(ctx, registry.Provider{Name: "stub", Type: "stub"}))
	for _, m := range []registry.Model{
		{ID: "stub/echo", Provider: "stub", Name: "echo", ContextWindow: 8192},
		{ID: "stub/down", Provider: "stub", Name: "down", ContextWindow: 8192},
		{ID: "stub/tiny", Provider: "stub", Name: "tiny", ContextWindow: 1},
	} {
		must(st.UpsertModel(ctx, m))
	}
	r := router.New(st, providers.NewBuilder(secrets.NewMemory()))
	r.Cfg = router.Config{Attempts: 3, Backoff: 0, ProbeEvery: time.Hour, HealthyStreak: 2}
	return env{r: r, st: st}
}

func (e env) agent(t *testing.T, name string, b agent.Binding) (agent.Agent, agent.Binding) {
	t.Helper()
	a := agent.Agent{ID: "agt_" + name, Name: name}
	b.AgentID = a.ID
	if b.OnOutage == "" {
		b.OnOutage = agent.OutageRetry
	}
	if b.OnRemoval == "" {
		b.OnRemoval = agent.RemovalFail
	}
	if err := e.st.CreateAgent(context.Background(), a, b); err != nil {
		t.Fatal(err)
	}
	return a, b
}

func mkReq(m registry.Model) provider.Request {
	return provider.Request{Model: m.Name, Messages: []provider.Message{{Role: provider.RoleUser, Content: "hello"}}}
}

func read(t *testing.T, o *router.Opened) string {
	t.Helper()
	var sb strings.Builder
	for ev := range o.Events {
		if ev.Err != nil {
			t.Fatalf("stream error: %v", ev.Err)
		}
		sb.WriteString(ev.Token)
	}
	return sb.String()
}

func reason(t *testing.T, err error) string {
	t.Helper()
	var u *router.Unable
	if !errors.As(err, &u) {
		t.Fatalf("want *router.Unable, got %v", err)
	}
	return u.Reason
}

func TestHealthyPrimaryIsUsed(t *testing.T) {
	e := setup(t)
	a, b := e.agent(t, "a", agent.Binding{Model: "stub/echo"})
	o, err := e.r.Open(context.Background(), a, b, mkReq)
	if err != nil || o.Fallback || o.Model != "stub/echo" || read(t, o) != "echo: hello" {
		t.Fatalf("got %+v, %v", o, err)
	}
}

func TestRetryOnlyFailsWithUnreachable(t *testing.T) {
	e := setup(t)
	a, b := e.agent(t, "a", agent.Binding{Model: "stub/down", Fallbacks: []agent.Fallback{{Model: "stub/echo"}}, OnOutage: agent.OutageRetry})
	_, err := e.r.Open(context.Background(), a, b, mkReq)
	if got := reason(t, err); got != "unreachable" {
		t.Errorf("reason = %q", got)
	}
}

func TestRetryThenAlternativeUsesFallbackForThisRequestOnly(t *testing.T) {
	e := setup(t)
	a, b := e.agent(t, "a", agent.Binding{Model: "stub/down", Fallbacks: []agent.Fallback{{Model: "stub/echo"}}, OnOutage: agent.OutageRetryThenAlternative})
	o, err := e.r.Open(context.Background(), a, b, mkReq)
	if err != nil || !o.Fallback || o.Model != "stub/echo" {
		t.Fatalf("got %+v, %v", o, err)
	}
	read(t, o)
	if _, degraded := e.r.Degraded(a.ID); degraded {
		t.Error("retry_then_alternative must not keep the agent on the fallback")
	}
}

func TestFailoverUntilRecoveredIsStickyThenReturns(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, b := e.agent(t, "a", agent.Binding{Model: "stub/down", Fallbacks: []agent.Fallback{{Model: "stub/echo"}}, OnOutage: agent.OutageFailoverUntilRecovered})

	o, err := e.r.Open(ctx, a, b, mkReq)
	if err != nil || !o.Fallback {
		t.Fatalf("first request: %+v, %v", o, err)
	}
	read(t, o)
	if m, ok := e.r.Degraded(a.ID); !ok || m != "stub/echo" {
		t.Fatalf("agent should be failed over to stub/echo, got %q %v", m, ok)
	}

	// While the primary is still down the probe keeps the agent on the fallback.
	e.r.ProbeAll(ctx)
	e.r.ProbeAll(ctx)
	if _, ok := e.r.Degraded(a.ID); !ok {
		t.Fatal("must stay failed over while the primary is down")
	}

	// The primary recovers: model "down" starts working by pointing the registry name at echo.
	// (Rebinding is not recovery; here we simulate by replacing the primary's registry entry.)
	if err := e.st.DeleteModel(ctx, "stub/down"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertModel(ctx, registry.Model{ID: "stub/down", Provider: "stub", Name: "echo", ContextWindow: 8192}); err != nil {
		t.Fatal(err)
	}
	e.r.ProbeAll(ctx) // one healthy check is not enough (hysteresis)
	if _, ok := e.r.Degraded(a.ID); !ok {
		t.Fatal("one healthy probe must not switch back")
	}
	e.r.ProbeAll(ctx)
	if _, ok := e.r.Degraded(a.ID); ok {
		t.Fatal("two healthy probes should switch back")
	}
	o, err = e.r.Open(ctx, a, b, mkReq)
	if err != nil || o.Fallback || o.Model != "stub/down" {
		t.Fatalf("after recovery the primary answers again: %+v, %v", o, err)
	}
	read(t, o)
}

func TestStickyFailoverSkipsRetriesOnLaterRequests(t *testing.T) {
	e := setup(t)
	a, b := e.agent(t, "a", agent.Binding{Model: "stub/down", Fallbacks: []agent.Fallback{{Model: "stub/echo"}}, OnOutage: agent.OutageFailoverUntilRecovered})
	ctx := context.Background()
	o, _ := e.r.Open(ctx, a, b, mkReq)
	read(t, o)
	e.r.Cfg.Backoff = time.Hour // any retry of the primary would now hang
	done := make(chan struct{})
	go func() {
		defer close(done)
		o, err := e.r.Open(ctx, a, b, mkReq)
		if err != nil || !o.Fallback {
			t.Errorf("second request: %+v, %v", o, err)
			return
		}
		read(t, o)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a failed-over agent must not retry the primary on every request")
	}
}

func TestIneligibleFallbacksAreSkipped(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	// A remote fallback without opt-in is never used.
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"delta\":{\"type\":\"text_delta\",\"text\":\"remote\"}}\n\nevent: message_stop\ndata: {}\n\n")
	}))
	defer fake.Close()
	sec := secrets.NewMemory()
	_ = sec.Set(secrets.ProviderKey("anthropic"), "k")
	e.r.Build = providers.NewBuilder(sec)
	_ = e.st.UpsertProvider(ctx, registry.Provider{Name: "anthropic", Type: "anthropic", Endpoint: fake.URL})
	_ = e.st.UpsertModel(ctx, registry.Model{ID: "anthropic/claude-x", Provider: "anthropic", Name: "claude-x", ContextWindow: 200000})

	a, b := e.agent(t, "a", agent.Binding{
		Model: "stub/down", OnOutage: agent.OutageRetryThenAlternative,
		Fallbacks: []agent.Fallback{{Model: "anthropic/claude-x", AllowRemote: false}, {Model: "stub/tiny"}, {Model: "stub/missing"}},
	})
	// remote without opt-in, a window of 1 token, and an unregistered model: nothing qualifies.
	if _, err := e.r.Open(ctx, a, b, mkReq); reason(t, err) != "unreachable" {
		t.Errorf("expected no eligible fallback, got %v", err)
	}

	// With opt-in the remote fallback answers.
	b.Fallbacks[0].AllowRemote = true
	o, err := e.r.Open(ctx, a, b, mkReq)
	if err != nil || o.Model != "anthropic/claude-x" || read(t, o) != "remote" {
		t.Fatalf("with allow_remote: %+v, %v", o, err)
	}
}

func TestRemovedModelFailsOrPromotes(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	fail, failB := e.agent(t, "fail", agent.Binding{Model: "stub/gone", Fallbacks: []agent.Fallback{{Model: "stub/echo"}}, OnRemoval: agent.RemovalFail})
	if _, err := e.r.Open(ctx, fail, failB, mkReq); reason(t, err) != "removed" {
		t.Errorf("on_removal fail: %v", err)
	}

	promo, promoB := e.agent(t, "promo", agent.Binding{
		Model: "stub/gone", OnRemoval: agent.RemovalPromoteFallback,
		Fallbacks: []agent.Fallback{{Model: "stub/missing"}, {Model: "stub/echo"}, {Model: "stub/down"}},
	})
	o, err := e.r.Open(ctx, promo, promoB, mkReq)
	if err != nil || o.Model != "stub/echo" || o.Fallback {
		t.Fatalf("promoted fallback answers as the primary: %+v, %v", o, err)
	}
	read(t, o)
	_, saved, _ := e.st.GetAgent(ctx, "promo")
	if saved.Model != "stub/echo" || len(saved.Fallbacks) != 2 || saved.Fallbacks[0].Model != "stub/missing" {
		t.Errorf("promotion must be permanent and consume only the chosen fallback: %+v", saved)
	}

	// No valid fallback: stays unavailable.
	none, noneB := e.agent(t, "none", agent.Binding{Model: "stub/gone", OnRemoval: agent.RemovalPromoteFallback})
	if _, err := e.r.Open(ctx, none, noneB, mkReq); reason(t, err) != "removed" {
		t.Errorf("no fallback to promote: %v", err)
	}
}

func TestHandleRemovalPromotesEagerly(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.agent(t, "p", agent.Binding{Model: "stub/down", OnRemoval: agent.RemovalPromoteFallback, Fallbacks: []agent.Fallback{{Model: "stub/echo"}}})
	e.agent(t, "f", agent.Binding{Model: "stub/down", OnRemoval: agent.RemovalFail, Fallbacks: []agent.Fallback{{Model: "stub/echo"}}})
	_ = e.st.DeleteModel(ctx, "stub/down")
	changed, err := e.r.HandleRemoval(ctx, "stub/down")
	if err != nil || len(changed) != 1 || changed[0] != "p" {
		t.Fatalf("changed = %v, %v", changed, err)
	}
	_, pb, _ := e.st.GetAgent(ctx, "p")
	_, fb, _ := e.st.GetAgent(ctx, "f")
	if pb.Model != "stub/echo" || fb.Model != "stub/down" {
		t.Errorf("p -> %s (want stub/echo), f -> %s (want stub/down)", pb.Model, fb.Model)
	}
}

func TestMissingAPIKeyIsAuthFailed(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	_ = e.st.UpsertProvider(ctx, registry.Provider{Name: "anthropic", Type: "anthropic", Endpoint: "http://127.0.0.1:1"})
	_ = e.st.UpsertModel(ctx, registry.Model{ID: "anthropic/c", Provider: "anthropic", Name: "c"})
	a, b := e.agent(t, "a", agent.Binding{Model: "anthropic/c", Fallbacks: []agent.Fallback{{Model: "stub/echo"}}, OnOutage: agent.OutageRetryThenAlternative})
	// An auth failure is not an outage: no retries and no fallback.
	_, err := e.r.Open(ctx, a, b, mkReq)
	if got := reason(t, err); got != "auth_failed" {
		t.Errorf("reason = %q, want auth_failed", got)
	}
}

func TestFailureBeforeFirstTokenCountsAsOutage(t *testing.T) {
	e := setup(t)
	// An Anthropic server that accepts the request and then sends an overloaded error event.
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: error\ndata: {\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
	}))
	defer fake.Close()
	ctx := context.Background()
	sec := secrets.NewMemory()
	_ = sec.Set(secrets.ProviderKey("anthropic"), "k")
	e.r.Build = providers.NewBuilder(sec)
	_ = e.st.UpsertProvider(ctx, registry.Provider{Name: "anthropic", Type: "anthropic", Endpoint: fake.URL})
	_ = e.st.UpsertModel(ctx, registry.Model{ID: "anthropic/c", Provider: "anthropic", Name: "c", ContextWindow: 100000})
	a, b := e.agent(t, "a", agent.Binding{Model: "anthropic/c", Fallbacks: []agent.Fallback{{Model: "stub/echo"}}, OnOutage: agent.OutageRetryThenAlternative})
	o, err := e.r.Open(ctx, a, b, mkReq)
	if err != nil || o.Model != "stub/echo" {
		t.Fatalf("an error before any output must fall back cleanly: %+v, %v", o, err)
	}
	read(t, o)
}

func TestContextCancelStopsWaiting(t *testing.T) {
	e := setup(t)
	e.r.Cfg.Backoff = time.Hour
	a, b := e.agent(t, "a", agent.Binding{Model: "stub/down"})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := e.r.Open(ctx, a, b, mkReq)
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("cancel must end the wait promptly: %v after %v", err, time.Since(start))
	}
}
