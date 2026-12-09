package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"crux/internal/api"
	"crux/internal/orchestrator"
)

// fakeClaude answers every request with "claude saw N messages" so tests can see how much
// history reached the model.
func fakeClaude(t *testing.T, key string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
			return
		}
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/models/"):
			fmt.Fprint(w, `{"id":"claude-x","max_input_tokens":200000}`)
		case r.Method == "GET":
			fmt.Fprint(w, `{"data":[]}`)
		case r.URL.Path == "/v1/messages":
			var req struct {
				Messages []struct{ Role, Content string }
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "text/event-stream")
			text := fmt.Sprintf("claude saw %d messages", len(req.Messages))
			fmt.Fprintf(w, "event: content_block_delta\ndata: {\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\nevent: message_stop\ndata: {}\n\n", text)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestM2SwitchToClaudeKeepsHistory(t *testing.T) {
	claude := fakeClaude(t, "sk-secret")
	ts := newServer(t, true)

	// Providers that need a key refuse to be added without one, and never echo it back.
	if resp, _ := call(t, "POST", ts.URL+"/v1/providers", fmt.Sprintf(`{"type":"anthropic","endpoint":%q}`, claude.URL)); resp.StatusCode != 400 {
		t.Errorf("anthropic without a key = %d, want 400", resp.StatusCode)
	}
	resp, body := call(t, "POST", ts.URL+"/v1/providers", fmt.Sprintf(`{"type":"anthropic","endpoint":%q,"api_key":"sk-secret"}`, claude.URL))
	if resp.StatusCode != 201 || strings.Contains(body, "sk-secret") || !strings.Contains(body, `"health":"healthy"`) {
		t.Fatalf("add anthropic: %d %s", resp.StatusCode, body)
	}
	if _, body := call(t, "GET", ts.URL+"/v1/providers", ""); strings.Contains(body, "sk-secret") {
		t.Error("the API key must never be returned")
	}
	if resp, body := call(t, "POST", ts.URL+"/v1/models", `{"provider":"anthropic","name":"claude-x"}`); resp.StatusCode != 200 || !strings.Contains(body, "event: done") {
		t.Fatalf("register claude model: %d %s", resp.StatusCode, body)
	}

	ask := func(msg string) orchestrator.Result {
		t.Helper()
		resp, body := call(t, "POST", ts.URL+"/v1/ask", fmt.Sprintf(`{"message":%q,"stream":false}`, msg))
		var res orchestrator.Result
		if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &res) != nil {
			t.Fatalf("ask %q: %d %s", msg, resp.StatusCode, body)
		}
		return res
	}

	first := ask("one")
	if first.Model != "stub/echo" {
		t.Fatalf("starts on the stub model, got %q", first.Model)
	}
	// Switch the same agent to Claude: it sees the whole earlier exchange (one, reply, two).
	if resp, body := call(t, "PATCH", ts.URL+"/v1/agents/main", `{"model":"anthropic/claude-x"}`); resp.StatusCode != 200 {
		t.Fatalf("bind claude: %d %s", resp.StatusCode, body)
	}
	second := ask("two")
	if second.Model != "anthropic/claude-x" || second.Content != "claude saw 3 messages" {
		t.Fatalf("after switching: %+v", second)
	}
}

func TestM2FallbackPolicyAndRemoteOptIn(t *testing.T) {
	claude := fakeClaude(t, "k")
	ts := newServer(t, true)
	call(t, "POST", ts.URL+"/v1/providers", fmt.Sprintf(`{"type":"anthropic","endpoint":%q,"api_key":"k"}`, claude.URL))
	call(t, "POST", ts.URL+"/v1/models", `{"provider":"anthropic","name":"claude-x"}`)

	// A remote fallback without opt-in is accepted but warned about, and not used.
	resp, body := call(t, "POST", ts.URL+"/v1/agents", `{"name":"coder","model":"stub/down","fallbacks":[{"model":"anthropic/claude-x"}],"on_outage":"retry_then_alternative"}`)
	if resp.StatusCode != 201 || !strings.Contains(body, "will not be used until you allow it") {
		t.Fatalf("create: %d %s", resp.StatusCode, body)
	}
	resp, body = call(t, "POST", ts.URL+"/v1/ask", `{"message":"@agent:coder hi","stream":false}`)
	if resp.StatusCode != 503 || !strings.Contains(body, "stub/down is unreachable") {
		t.Fatalf("without opt-in the agent must not send data to Claude: %d %s", resp.StatusCode, body)
	}

	// Opt in: the request is answered by the fallback and says so.
	resp, body = call(t, "PATCH", ts.URL+"/v1/agents/coder", `{"fallbacks":[{"model":"anthropic/claude-x","allow_remote":true}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("edit: %d %s", resp.StatusCode, body)
	}
	resp, body = call(t, "POST", ts.URL+"/v1/ask", `{"message":"@agent:coder hi","stream":false}`)
	var res orchestrator.Result
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &res) != nil || !res.Fallback || res.Model != "anthropic/claude-x" {
		t.Fatalf("with opt-in: %d %s", resp.StatusCode, body)
	}
	_, body = call(t, "GET", ts.URL+"/v1/agents/coder", "")
	var av api.AgentView
	_ = json.Unmarshal([]byte(body), &av)
	if av.State != "ready" { // retry_then_alternative never keeps the agent degraded
		t.Errorf("state = %q, want ready", av.State)
	}

	// Validation: unknown fallback, bad policy, duplicate, and a model-less agent.
	for _, bad := range []string{
		`{"name":"x","model":"stub/echo","fallbacks":[{"model":"nope/none"}]}`,
		`{"name":"x","model":"stub/echo","on_outage":"sometimes"}`,
		`{"name":"x","model":"stub/echo","fallbacks":[{"model":"stub/echo"}]}`,
		`{"name":"x"}`,
		`{"name":"bad name","model":"stub/echo"}`,
	} {
		if resp, body := call(t, "POST", ts.URL+"/v1/agents", bad); resp.StatusCode != 400 {
			t.Errorf("%s: got %d %s, want 400", bad, resp.StatusCode, body)
		}
	}
}

func TestM2RemovalPromotesFallback(t *testing.T) {
	ts := newServer(t, true)
	call(t, "POST", ts.URL+"/v1/agents", `{"name":"p","model":"stub/down","fallbacks":[{"model":"stub/echo"}],"on_removal":"promote_fallback"}`)
	call(t, "POST", ts.URL+"/v1/agents", `{"name":"f","model":"stub/down","fallbacks":[{"model":"stub/echo"}],"on_removal":"fail"}`)

	resp, body := call(t, "DELETE", ts.URL+"/v1/models/stub/down", "")
	if resp.StatusCode != 200 || !strings.Contains(body, `"promoted":["p"]`) {
		t.Fatalf("remove: %d %s", resp.StatusCode, body)
	}
	_, body = call(t, "GET", ts.URL+"/v1/agents/p", "")
	if !strings.Contains(body, `"model":"stub/echo"`) || !strings.Contains(body, `"state":"ready"`) {
		t.Errorf("p should now run on its promoted fallback: %s", body)
	}
	_, body = call(t, "GET", ts.URL+"/v1/agents/f", "")
	if !strings.Contains(body, `"state":"unavailable"`) {
		t.Errorf("f should be unavailable: %s", body)
	}
}

func TestM2DeleteAgent(t *testing.T) {
	ts := newServer(t, true)
	call(t, "POST", ts.URL+"/v1/agents", `{"name":"tmp","model":"stub/echo"}`)
	call(t, "POST", ts.URL+"/v1/ask", `{"message":"@agent:tmp hi","stream":false}`)
	if resp, _ := call(t, "DELETE", ts.URL+"/v1/agents/main", ""); resp.StatusCode != 409 {
		t.Errorf("deleting the default agent = %d, want 409", resp.StatusCode)
	}
	if resp, _ := call(t, "DELETE", ts.URL+"/v1/agents/tmp", ""); resp.StatusCode != 200 {
		t.Errorf("delete = %d", resp.StatusCode)
	}
	if resp, _ := call(t, "GET", ts.URL+"/v1/agents/tmp", ""); resp.StatusCode != 404 {
		t.Errorf("deleted agent still found: %d", resp.StatusCode)
	}
}
