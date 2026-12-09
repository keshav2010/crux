package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"crux/internal/agent"
	"crux/internal/api"
	"crux/internal/bootstrap"
	"crux/internal/orchestrator"
	"crux/internal/store"
	"crux/internal/store/sqlite"
)

const token = "test-token"

func newServer(t *testing.T, initialised bool) *httptest.Server {
	ts, _ := newServerStore(t, initialised)
	return ts
}

func newServerStore(t *testing.T, initialised bool) (*httptest.Server, store.Store) {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "crux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if initialised {
		if _, _, err := bootstrap.Init(context.Background(), st, "main", ""); err != nil {
			t.Fatal(err)
		}
	}
	orch := orchestrator.New(st, nil)
	t.Cleanup(orch.Wait) // background work must finish before the store closes
	orch.Router.Cfg.Backoff = 0
	srv := &api.Server{Orch: orch, Store: st, Token: token, Version: "test"}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st
}

func post(t *testing.T, url, tok, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestAuth(t *testing.T) {
	ts := newServer(t, true)

	resp, _ := http.Get(ts.URL + "/v1/health") // health needs no token
	if resp.StatusCode != 200 {
		t.Errorf("health = %d, want 200", resp.StatusCode)
	}
	for _, tok := range []string{"", "wrong"} {
		if got := post(t, ts.URL+"/v1/ask", tok, `{"message":"hi"}`).StatusCode; got != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", tok, got)
		}
	}
}

func TestAskStreamsServerSentEvents(t *testing.T) {
	ts := newServer(t, true)
	resp := post(t, ts.URL+"/v1/ask", token, `{"message":"hello world"}`)
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	var kinds []string
	var reply strings.Builder
	var event string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			event = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") {
			kinds = append(kinds, event)
			var ev orchestrator.Event
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
				t.Fatal(err)
			}
			reply.WriteString(ev.Token)
		}
	}
	if kinds[0] != "meta" || kinds[len(kinds)-1] != "done" {
		t.Errorf("events = %v, want meta first and done last", kinds)
	}
	if reply.String() != "echo: hello world" {
		t.Errorf("reply = %q", reply.String())
	}
}

func TestAskJSONAndErrors(t *testing.T) {
	ts := newServer(t, true)

	var res orchestrator.Result
	resp := post(t, ts.URL+"/v1/ask", token, `{"message":"hi","stream":false}`)
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil || res.Content != "echo: hi" {
		t.Errorf("json result = %+v, %v", res, err)
	}

	cases := []struct {
		body       string
		wantStatus int
		wantCode   string
	}{
		{`{"message":"@agent:ghost hi","stream":false}`, 404, "unknown_agent"},
		{`{"message":"@agent:ghost hi"}`, 404, "unknown_agent"}, // streaming, but fails before any event
		{`{"message":"  "}`, 400, "empty_message"},
		{`not json`, 400, "bad_request"},
	}
	for _, c := range cases {
		resp := post(t, ts.URL+"/v1/ask", token, c.body)
		var eb api.ErrorBody
		_ = json.NewDecoder(resp.Body).Decode(&eb)
		if resp.StatusCode != c.wantStatus || eb.Error.Code != c.wantCode {
			t.Errorf("body %s: got %d %q, want %d %q", c.body, resp.StatusCode, eb.Error.Code, c.wantStatus, c.wantCode)
		}
	}
}

func TestNotInitialisedAndInit(t *testing.T) {
	ts := newServer(t, false)

	resp := post(t, ts.URL+"/v1/ask", token, `{"message":"hi","stream":false}`)
	var eb api.ErrorBody
	_ = json.NewDecoder(resp.Body).Decode(&eb)
	if resp.StatusCode != 409 || eb.Error.Code != "not_initialised" {
		t.Errorf("before init: %d %q", resp.StatusCode, eb.Error.Code)
	}

	if got := post(t, ts.URL+"/v1/init", token, `{"name":"main"}`).StatusCode; got != http.StatusCreated {
		t.Errorf("init = %d, want 201", got)
	}
	if got := post(t, ts.URL+"/v1/init", token, `{"name":"again"}`).StatusCode; got != http.StatusConflict {
		t.Errorf("second init = %d, want 409", got)
	}
	if got := post(t, ts.URL+"/v1/init", token, `{"name":"bad name"}`).StatusCode; got == http.StatusCreated {
		t.Errorf("invalid name must be rejected")
	}
}

func TestAgentsEndpoint(t *testing.T) {
	ts := newServer(t, true)
	req, _ := http.NewRequest("GET", ts.URL+"/v1/agents", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var agents []api.AgentView
	if err := json.NewDecoder(resp.Body).Decode(&agents); err != nil || len(agents) != 1 ||
		agents[0].State != "ready" || !agents[0].IsDefault {
		t.Fatalf("agents = %+v, %v", agents, err)
	}
}

func TestUnableToServe(t *testing.T) {
	ts, st := newServerStore(t, true)
	down := agent.Agent{ID: "agt_down", Name: "down"}
	err := st.CreateAgent(context.Background(), down, agent.Binding{
		AgentID: down.ID, Model: "stub/down", OnOutage: agent.OutageRetry, OnRemoval: agent.RemovalFail,
	})
	if err != nil {
		t.Fatal(err)
	}
	notice := "Agent down unable to serve request: underlying model stub/down is unreachable."

	// Without streaming: 503 with a stable code and the notice as the message.
	resp := post(t, ts.URL+"/v1/ask", token, `{"message":"@agent:down hi","stream":false}`)
	var eb api.ErrorBody
	_ = json.NewDecoder(resp.Body).Decode(&eb)
	if resp.StatusCode != http.StatusServiceUnavailable || eb.Error.Code != "unable_to_serve" || eb.Error.Message != notice {
		t.Errorf("json: %d %q %q", resp.StatusCode, eb.Error.Code, eb.Error.Message)
	}
	if eb.Result == nil || eb.Result.Status != "unable_to_serve" {
		t.Errorf("result should be included: %+v", eb.Result)
	}

	// Streaming: meta then a notice event, and no error event after it.
	resp = post(t, ts.URL+"/v1/ask", token, `{"message":"@agent:down hi"}`)
	var kinds []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "event: ") {
			kinds = append(kinds, strings.TrimPrefix(sc.Text(), "event: "))
		}
	}
	if len(kinds) != 2 || kinds[0] != "meta" || kinds[1] != "notice" {
		t.Errorf("events = %v, want [meta notice]", kinds)
	}
}

func TestMessageContextEndpoint(t *testing.T) {
	ts := newServer(t, true)
	resp := post(t, ts.URL+"/v1/ask", token, `{"message":"remember the number 42","stream":false}`)
	var ans struct {
		UserMessageID string `json:"user_message_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ans); err != nil || ans.UserMessageID == "" {
		t.Fatalf("ask: %v %+v", err, ans)
	}
	get := func(path string) (int, string) {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	if code, body := get("/v1/messages/" + ans.UserMessageID + "/context"); code != 200 || !strings.Contains(body, "remember the number 42") || !strings.Contains(body, `"parts"`) {
		t.Errorf("context = %d %s", code, body)
	}
	if code, _ := get("/v1/messages/msg_nope/context"); code != 404 {
		t.Errorf("unknown message = %d, want 404", code)
	}
	code, body := get("/v1/agents/main/messages")
	if code != 200 || !strings.Contains(body, `"parent_id":"`+ans.UserMessageID+`"`) {
		t.Errorf("replies should name the user message they answer: %d %s", code, body)
	}
}
