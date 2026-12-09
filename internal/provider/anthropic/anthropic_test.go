package anthropic_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"crux/internal/provider"
	"crux/internal/provider/anthropic"
)

func newProvider(t *testing.T, h http.HandlerFunc) *anthropic.Provider {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return anthropic.New("anthropic", srv.URL, "sk-test")
}

func sse(w http.ResponseWriter, events ...[2]string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e[0], e[1])
		w.(http.Flusher).Flush()
	}
}

func drain(ch <-chan provider.Event) (string, error) {
	var sb strings.Builder
	for ev := range ch {
		if ev.Err != nil {
			return sb.String(), ev.Err
		}
		sb.WriteString(ev.Token)
	}
	return sb.String(), nil
}

func TestStreamSendsHeadersAndNormalisedMessages(t *testing.T) {
	var gotKey, gotVersion string
	var body struct {
		Model     string `json:"model"`
		System    string `json:"system"`
		MaxTokens int    `json:"max_tokens"`
		Stream    bool   `json:"stream"`
		Messages  []struct{ Role, Content string }
	}
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotVersion = r.Header.Get("x-api-key"), r.Header.Get("anthropic-version")
		_ = json.NewDecoder(r.Body).Decode(&body)
		sse(w,
			[2]string{"message_start", `{"type":"message_start"}`},
			[2]string{"ping", `{}`},
			[2]string{"content_block_delta", `{"delta":{"type":"text_delta","text":"Hel"}}`},
			[2]string{"content_block_delta", `{"delta":{"type":"text_delta","text":"lo"}}`},
			[2]string{"content_block_delta", `{"delta":{"type":"input_json_delta","partial_json":"x"}}`},
			[2]string{"message_stop", `{}`})
	})
	// History as the orchestrator builds it: starts with an assistant turn and has two user
	// messages in a row (a notice between them was excluded). The API rejects both.
	ch, err := p.Stream(context.Background(), provider.Request{
		Model: "claude-x", System: "be brief",
		Messages: []provider.Message{
			{Role: provider.RoleAssistant, Content: "stale"},
			{Role: provider.RoleUser, Content: "one"},
			{Role: provider.RoleUser, Content: "two"},
			{Role: provider.RoleAssistant, Content: "reply"},
			{Role: provider.RoleUser, Content: "three"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	text, err := drain(ch)
	if err != nil || text != "Hello" {
		t.Fatalf("got %q, %v", text, err)
	}
	if gotKey != "sk-test" || gotVersion == "" {
		t.Errorf("headers: key %q version %q", gotKey, gotVersion)
	}
	if body.Model != "claude-x" || body.System != "be brief" || !body.Stream || body.MaxTokens <= 0 {
		t.Errorf("body = %+v", body)
	}
	if len(body.Messages) != 3 || body.Messages[0].Role != "user" ||
		body.Messages[0].Content != "one\n\ntwo" || body.Messages[1].Role != "assistant" || body.Messages[2].Content != "three" {
		t.Errorf("messages not normalised: %+v", body.Messages)
	}
}

func TestCacheSystemMarksThePromptForCaching(t *testing.T) {
	var raw map[string]json.RawMessage
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&raw)
		sse(w, [2]string{"message_stop", `{}`})
	})
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "m", System: "stable prefix", CacheSystem: true,
		Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}}})
	drain(ch)
	if !strings.Contains(string(raw["system"]), `"cache_control":{"type":"ephemeral"}`) || !strings.Contains(string(raw["system"]), "stable prefix") {
		t.Errorf("system = %s, want a cache_control block", raw["system"])
	}

	p = newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&raw)
		sse(w, [2]string{"message_stop", `{}`})
	})
	ch, _ = p.Stream(context.Background(), provider.Request{Model: "m", System: "plain",
		Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}}})
	drain(ch)
	if string(raw["system"]) != `"plain"` {
		t.Errorf("without the hint system must stay a plain string, got %s", raw["system"])
	}
}

func TestStatusErrorsAreClassified(t *testing.T) {
	tests := []struct {
		status    int
		check     func(error) bool
		wantLabel string
	}{
		{401, func(e error) bool { return errors.Is(e, provider.ErrAuth) }, "auth"},
		{404, func(e error) bool { return errors.Is(e, provider.ErrModelNotFound) }, "not found"},
		{429, provider.IsTransient, "transient"},
		{529, provider.IsTransient, "transient"},
		{500, provider.IsTransient, "transient"},
		{400, func(e error) bool { return !provider.IsTransient(e) && !errors.Is(e, provider.ErrAuth) }, "permanent"},
	}
	for _, tt := range tests {
		p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tt.status)
			fmt.Fprint(w, `{"type":"error","error":{"type":"x","message":"nope"}}`)
		})
		_, err := p.Stream(context.Background(), provider.Request{Model: "m"})
		if err == nil || !tt.check(err) {
			t.Errorf("status %d: want %s error, got %v", tt.status, tt.wantLabel, err)
		}
	}
	down := anthropic.New("anthropic", "http://127.0.0.1:1", "k")
	if _, err := down.Stream(context.Background(), provider.Request{Model: "m"}); !provider.IsTransient(err) {
		t.Errorf("an unreachable API is transient, got %v", err)
	}
}

func TestMidStreamOverloadedIsTransient(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w,
			[2]string{"content_block_delta", `{"delta":{"type":"text_delta","text":"par"}}`},
			[2]string{"error", `{"error":{"type":"overloaded_error","message":"Overloaded"}}`})
	})
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "m"})
	text, err := drain(ch)
	if text != "par" || !provider.IsTransient(err) {
		t.Errorf("got %q, %v", text, err)
	}
}

func TestCheckDescribeAndCountTokens(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/models" && r.Header.Get("x-api-key") == "sk-test":
			fmt.Fprint(w, `{"data":[]}`)
		case r.URL.Path == "/v1/models/claude-x":
			fmt.Fprint(w, `{"id":"claude-x","max_input_tokens":123456}`)
		case r.URL.Path == "/v1/models/missing":
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":{"type":"not_found_error","message":"model: missing"}}`)
		case r.URL.Path == "/v1/messages/count_tokens":
			fmt.Fprint(w, `{"input_tokens":42}`)
		default:
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
		}
	})
	if err := p.Check(context.Background()); err != nil {
		t.Errorf("Check: %v", err)
	}
	caps, err := p.Describe(context.Background(), "claude-x")
	if err != nil || caps.ContextWindow != 123456 {
		t.Errorf("Describe = %+v, %v", caps, err)
	}
	if _, err := p.Describe(context.Background(), "missing"); !errors.Is(err, provider.ErrModelNotFound) {
		t.Errorf("want ErrModelNotFound, got %v", err)
	}
	n, err := p.CountTokens(context.Background(), "claude-x", provider.Request{Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}}})
	if err != nil || n != 42 {
		t.Errorf("CountTokens = %d, %v", n, err)
	}
	bad := anthropic.New("anthropic", "http://unused", "wrong")
	_ = bad
}

func TestBadKeyIsAuthError(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
	})
	if err := p.Check(context.Background()); !errors.Is(err, provider.ErrAuth) {
		t.Errorf("want ErrAuth, got %v", err)
	}
}

func TestToolsAreOfferedAndAToolCallIsStreamedBack(t *testing.T) {
	var raw map[string]json.RawMessage
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&raw)
		sse(w,
			[2]string{"content_block_start", `{"index":0,"content_block":{"type":"text","text":""}}`},
			[2]string{"content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"On it."}}`},
			[2]string{"content_block_stop", `{"index":0}`},
			[2]string{"content_block_start", `{"index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"delegate","input":{}}}`},
			[2]string{"content_block_delta", `{"index":1,"delta":{"type":"input_json_delta","partial_json":"{\"agent\":\"co"}}`},
			[2]string{"content_block_delta", `{"index":1,"delta":{"type":"input_json_delta","partial_json":"der\",\"task\":\"xyz\"}"}}`},
			[2]string{"content_block_stop", `{"index":1}`},
			[2]string{"message_stop", `{}`})
	})
	ch, err := p.Stream(context.Background(), provider.Request{Model: "m",
		Messages: []provider.Message{{Role: provider.RoleUser, Content: "ask coder"}},
		Tools: []provider.ToolDef{{Name: "delegate", Description: "hand work to an agent",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{"agent": map[string]any{"type": "string"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	var text string
	var calls []provider.ToolCall
	for ev := range ch {
		if ev.Err != nil {
			t.Fatal(ev.Err)
		}
		text += ev.Token
		if ev.ToolCall != nil {
			calls = append(calls, *ev.ToolCall)
		}
	}
	if text != "On it." || len(calls) != 1 || calls[0].ID != "toolu_1" || calls[0].Name != "delegate" ||
		string(calls[0].Arguments) != `{"agent":"coder","task":"xyz"}` {
		t.Errorf("text %q, calls %+v", text, calls)
	}
	if !strings.Contains(string(raw["tools"]), `"input_schema"`) || !strings.Contains(string(raw["tools"]), `"name":"delegate"`) {
		t.Errorf("tools = %s", raw["tools"])
	}
}

func TestToolCallsAndResultsGoBackAsBlocks(t *testing.T) {
	var body struct {
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		sse(w, [2]string{"message_stop", `{}`})
	})
	ch, _ := p.Stream(context.Background(), provider.Request{Model: "m", Messages: []provider.Message{
		{Role: provider.RoleUser, Content: "ask coder and reviewer"},
		{Role: provider.RoleAssistant, Content: "Asking.", ToolCalls: []provider.ToolCall{
			{ID: "t1", Name: "delegate", Arguments: json.RawMessage(`{"agent":"coder"}`)},
			{ID: "t2", Name: "delegate", Arguments: json.RawMessage(`{"agent":"reviewer"}`)}}},
		{Role: provider.RoleTool, ToolCallID: "t1", ToolName: "delegate", Content: "done A"},
		{Role: provider.RoleTool, ToolCallID: "t2", ToolName: "delegate", Content: "done B"},
	}})
	drain(ch)
	if len(body.Messages) != 3 {
		t.Fatalf("want user, assistant, one user message with both results: %+v", body.Messages)
	}
	asst, results := string(body.Messages[1].Content), string(body.Messages[2].Content)
	if body.Messages[2].Role != "user" || !strings.Contains(asst, `"type":"tool_use"`) || !strings.Contains(asst, `"id":"t2"`) || !strings.Contains(asst, "Asking.") {
		t.Errorf("assistant = %s (%s)", asst, body.Messages[1].Role)
	}
	if strings.Count(results, `"type":"tool_result"`) != 2 || !strings.Contains(results, `"tool_use_id":"t1"`) || !strings.Contains(results, "done B") {
		t.Errorf("results = %s", results)
	}
}
