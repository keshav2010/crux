package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"crux/internal/api"
	"crux/internal/orchestrator"
)

// fakeOllama serves just enough of the Ollama API for the M1 flow.
func fakeOllama(t *testing.T) *httptest.Server {
	t.Helper()
	installed := map[string]bool{}
	mux := http.NewServeMux()
	ndjson := func(w http.ResponseWriter, lines ...string) {
		for _, l := range lines {
			fmt.Fprintln(w, l)
			w.(http.Flusher).Flush()
		}
	}
	model := func(r *http.Request) string {
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		return req.Model
	}
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"version":"0.5.0"}`) })
	mux.HandleFunc("POST /api/pull", func(w http.ResponseWriter, r *http.Request) {
		m := model(r)
		if m == "ghost" {
			ndjson(w, `{"error":"pull model manifest: file does not exist"}`)
			return
		}
		installed[m] = true
		ndjson(w, `{"status":"pulling manifest"}`, `{"status":"pulling abc","total":10,"completed":5}`, `{"status":"success"}`)
	})
	mux.HandleFunc("POST /api/show", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model_info":{"llama.context_length":8192},"capabilities":["completion"]}`)
	})
	mux.HandleFunc("POST /api/chat", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !installed[req.Model] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":"model not found"}`)
			return
		}
		ndjson(w, `{"message":{"content":"Hello "},"done":false}`, `{"message":{"content":"from ollama"},"done":false}`, `{"done":true}`)
	})
	mux.HandleFunc("GET /api/tags", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"models":[{"name":"preinstalled:1b","size":1234}]}`)
	})
	mux.HandleFunc("DELETE /api/delete", func(w http.ResponseWriter, r *http.Request) { delete(installed, model(r)) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func call(t *testing.T, method, url, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var sb strings.Builder
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		sb.WriteString(sc.Text() + "\n")
	}
	return resp, sb.String()
}

func TestM1FlowAddProviderInstallModelBindAskRemove(t *testing.T) {
	ollama := fakeOllama(t)
	ts := newServer(t, true)

	// Add the provider; it reports its health.
	resp, body := call(t, "POST", ts.URL+"/v1/providers", fmt.Sprintf(`{"type":"ollama","endpoint":%q}`, ollama.URL))
	var pv api.ProviderView
	if resp.StatusCode != 201 || json.Unmarshal([]byte(body), &pv) != nil || pv.Name != "ollama" || pv.Health != "healthy" {
		t.Fatalf("add provider: %d %s", resp.StatusCode, body)
	}
	// Browse: the built-in catalog, and what the server already has.
	if resp, body := call(t, "GET", ts.URL+"/v1/catalog", ""); resp.StatusCode != 200 || !strings.Contains(body, "nomic-embed-text") || !strings.Contains(body, `"fit"`) {
		t.Errorf("catalog: %d %s", resp.StatusCode, body)
	}
	if resp, body := call(t, "GET", ts.URL+"/v1/providers/ollama/installed", ""); resp.StatusCode != 200 || !strings.Contains(body, "preinstalled:1b") {
		t.Errorf("installed: %d %s", resp.StatusCode, body)
	}
	if resp, _ := call(t, "GET", ts.URL+"/v1/providers/nope/installed", ""); resp.StatusCode != 404 {
		t.Errorf("installed on an unknown provider = %d, want 404", resp.StatusCode)
	}
	if resp, _ := call(t, "POST", ts.URL+"/v1/providers", `{"type":"ollama"}`); resp.StatusCode != 409 {
		t.Errorf("duplicate provider = %d, want 409", resp.StatusCode)
	}
	if resp, _ := call(t, "POST", ts.URL+"/v1/providers", `{"type":"stub","name":"x"}`); resp.StatusCode != 400 {
		t.Errorf("users cannot add the stub type; got %d", resp.StatusCode)
	}

	// Install a model: progress events, then done.
	resp, body = call(t, "POST", ts.URL+"/v1/models", `{"provider":"ollama","name":"llama3.2:3b"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, "event: progress") || !strings.Contains(body, "event: done") ||
		!strings.Contains(body, `"context_window":8192`) {
		t.Fatalf("add model: %d\n%s", resp.StatusCode, body)
	}
	if resp, body := call(t, "POST", ts.URL+"/v1/models", `{"provider":"ollama","name":"ghost"}`); resp.StatusCode != 404 && !strings.Contains(body, "model_not_found") {
		// the error arrives as an SSE event once streaming started, or a 404 before
		if !strings.Contains(body, "event: error") {
			t.Errorf("unknown model should fail: %d %s", resp.StatusCode, body)
		}
	}

	// Bind the default agent to it.
	resp, body = call(t, "PATCH", ts.URL+"/v1/agents/main", `{"model":"ollama/llama3.2:3b"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"model":"ollama/llama3.2:3b"`) {
		t.Fatalf("bind: %d %s", resp.StatusCode, body)
	}
	if resp, _ := call(t, "PATCH", ts.URL+"/v1/agents/main", `{"model":"nope/none"}`); resp.StatusCode != 400 {
		t.Errorf("binding an unregistered model = %d, want 400", resp.StatusCode)
	}

	// Ask: the reply streams from the (fake) Ollama.
	resp, body = call(t, "POST", ts.URL+"/v1/ask", `{"message":"hi","stream":false}`)
	var res orchestrator.Result
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &res) != nil || res.Content != "Hello from ollama" || res.Model != "ollama/llama3.2:3b" {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}

	// Removal preview names the affected agent.
	resp, body = call(t, "GET", ts.URL+"/v1/models/ollama/llama3.2:3b", "")
	var detail api.ModelDetail
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &detail) != nil || len(detail.Agents) != 1 || detail.Agents[0].Name != "main" {
		t.Fatalf("model detail: %d %s", resp.StatusCode, body)
	}

	// Remove it (and purge it from Ollama): the agent is now unavailable.
	if resp, body := call(t, "DELETE", ts.URL+"/v1/models/ollama/llama3.2:3b?purge=true", ""); resp.StatusCode != 200 {
		t.Fatalf("remove: %d %s", resp.StatusCode, body)
	}
	resp, body = call(t, "GET", ts.URL+"/v1/agents/main", "")
	var av api.AgentView
	_ = json.Unmarshal([]byte(body), &av)
	if av.State != "unavailable" {
		t.Errorf("agent state after removal = %q, want unavailable", av.State)
	}
	resp, body = call(t, "POST", ts.URL+"/v1/ask", `{"message":"hi","stream":false}`)
	if resp.StatusCode != 503 || !strings.Contains(body, "ollama/llama3.2:3b is removed") {
		t.Errorf("ask after removal: %d %s", resp.StatusCode, body)
	}

	// The provider can be removed once its models are gone.
	if resp, _ := call(t, "DELETE", ts.URL+"/v1/providers/ollama", ""); resp.StatusCode != 200 {
		t.Errorf("remove provider = %d", resp.StatusCode)
	}
}

func TestOllamaDownReportsUnreachable(t *testing.T) {
	ts, st := newServerStore(t, true)
	_ = st
	resp, body := call(t, "POST", ts.URL+"/v1/providers", `{"type":"ollama","endpoint":"http://127.0.0.1:1"}`)
	var pv api.ProviderView
	if resp.StatusCode != 201 || json.Unmarshal([]byte(body), &pv) != nil || pv.Health != "unreachable" || pv.Error == "" {
		t.Fatalf("a provider that is down is still added but reported unreachable: %d %s", resp.StatusCode, body)
	}
	_ = context.Background()
}

func TestSystemSuggestions(t *testing.T) {
	ts := newServer(t, true)
	resp, body := call(t, "GET", ts.URL+"/v1/system", "")
	var sv api.SystemView
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &sv) != nil || len(sv.Suggestions) == 0 {
		t.Fatalf("system: %d %s", resp.StatusCode, body)
	}
}
