package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"crux/internal/api"
	"crux/internal/orchestrator"
)

func get(t *testing.T, url string, mutate func(*http.Request)) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if mutate != nil {
		mutate(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestWebUIIsServedWithSafeHeaders(t *testing.T) {
	ts := newServer(t, true)

	resp, body := get(t, ts.URL+"/", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "<title>Crux</title>") || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("index: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP = %q", csp)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Error("the UI must not be cached")
	}
	// The page must not need inline scripts or styles, because the CSP forbids them.
	if strings.Contains(body, "<script>") || strings.Contains(body, " style=") {
		t.Error("index.html must not use inline script or style")
	}

	for path, wantType := range map[string]string{"/app.js": "text/javascript", "/lib.mjs": "text/javascript", "/style.css": "text/css"} {
		resp, _ := get(t, ts.URL+path, nil)
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), wantType) {
			t.Errorf("%s: %d %q", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	for _, path := range []string{"/lib.test.mjs", "/nope.js", "/../etc/passwd"} {
		if resp, _ := get(t, ts.URL+path, nil); resp.StatusCode != 404 {
			t.Errorf("%s = %d, want 404", path, resp.StatusCode)
		}
	}
	// The API is not shadowed by the UI's catch-all route.
	if resp, _ := get(t, ts.URL+"/v1/health", nil); resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("health through the mux: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

func TestOnlyLocalHostNamesAreAnswered(t *testing.T) {
	ts := newServer(t, true)
	for _, host := range []string{"evil.example", "evil.example:2789", "127.0.0.1.evil.example"} {
		resp, body := get(t, ts.URL+"/v1/health", func(r *http.Request) { r.Host = host })
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "forbidden_host") {
			t.Errorf("Host %q = %d: DNS rebinding must be refused", host, resp.StatusCode)
		}
	}
	for _, host := range []string{"localhost:2789", "127.0.0.1:2789", "[::1]:2789", "localhost"} {
		if resp, _ := get(t, ts.URL+"/v1/health", func(r *http.Request) { r.Host = host }); resp.StatusCode != 200 {
			t.Errorf("Host %q = %d, want 200", host, resp.StatusCode)
		}
	}
}

func TestAskWithAnExplicitAgentAndTheHistoryEndpoint(t *testing.T) {
	ts := newServer(t, true)
	call(t, "POST", ts.URL+"/v1/agents", `{"name":"coder","model":"stub/echo"}`)

	// The UI sends the viewed agent explicitly.
	resp, body := call(t, "POST", ts.URL+"/v1/ask", `{"message":"hello coder","agent":"coder","stream":false}`)
	var res orchestrator.Result
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &res) != nil || res.Agent != "coder" {
		t.Fatalf("explicit agent: %d %s", resp.StatusCode, body)
	}
	// With an explicit agent, a leading mention is only a reference: the message stays with coder.
	resp, body = call(t, "POST", ts.URL+"/v1/ask", `{"message":"@agent:main hello again","agent":"coder","stream":false}`)
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &res) != nil || res.Agent != "coder" {
		t.Fatalf("explicit agent must win over a leading mention: %d %s", resp.StatusCode, body)
	}
	// Without it, the leading mention routes like the CLI.
	resp, body = call(t, "POST", ts.URL+"/v1/ask", `{"message":"@agent:main routed by mention","stream":false}`)
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &res) != nil || res.Agent != "main" {
		t.Fatalf("leading mention routes: %d %s", resp.StatusCode, body)
	}
	if resp, _ := call(t, "POST", ts.URL+"/v1/ask", `{"message":"hi","agent":"ghost","stream":false}`); resp.StatusCode != 404 {
		t.Errorf("unknown explicit agent = %d, want 404", resp.StatusCode)
	}

	// History: oldest first, notices included, no internal thread data.
	resp, body = call(t, "GET", ts.URL+"/v1/agents/coder/messages", "")
	var msgs []api.MessageView
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &msgs) != nil || len(msgs) != 4 {
		t.Fatalf("history: %d %s", resp.StatusCode, body)
	}
	if msgs[0].Role != "user" || msgs[0].Content != "hello coder" || msgs[1].Role != "assistant" || msgs[1].Model != "stub/echo" {
		t.Errorf("history order/content: %+v", msgs[:2])
	}
	if strings.Contains(body, "thread") {
		t.Errorf("threads are internal and must not appear in the API: %s", body)
	}
	if resp, _ := call(t, "GET", ts.URL+"/v1/agents/ghost/messages", ""); resp.StatusCode != 404 {
		t.Errorf("history of an unknown agent = %d", resp.StatusCode)
	}
	if resp, _ := call(t, "GET", ts.URL+"/v1/agents/coder/messages?limit=2", ""); resp.StatusCode != 200 {
		t.Errorf("limit = %d", resp.StatusCode)
	}

	// Notices appear in the history, so the UI can show them.
	call(t, "POST", ts.URL+"/v1/agents", `{"name":"down","model":"stub/down"}`)
	call(t, "POST", ts.URL+"/v1/ask", `{"message":"anyone there?","agent":"down","stream":false}`)
	_, body = call(t, "GET", ts.URL+"/v1/agents/down/messages", "")
	if !strings.Contains(body, `"role":"notice"`) || !strings.Contains(body, fmt.Sprintf("Agent down unable to serve request")) {
		t.Errorf("the notice should be in the history: %s", body)
	}
}
