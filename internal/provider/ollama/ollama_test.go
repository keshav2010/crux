package ollama_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"crux/internal/provider"
	"crux/internal/provider/ollama"
)

// fake is a minimal stand-in for an Ollama server.
func fake(t *testing.T, mux map[string]http.HandlerFunc) *ollama.Provider {
	t.Helper()
	h := http.NewServeMux()
	for pattern, fn := range mux {
		h.HandleFunc(pattern, fn)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return ollama.New("ollama", srv.URL)
}

func lines(w http.ResponseWriter, ls ...string) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	for _, l := range ls {
		fmt.Fprintln(w, l)
		w.(http.Flusher).Flush()
	}
}

func drain(t *testing.T, ch <-chan provider.Event) (string, error) {
	t.Helper()
	var sb strings.Builder
	for ev := range ch {
		if ev.Err != nil {
			return sb.String(), ev.Err
		}
		sb.WriteString(ev.Token)
	}
	return sb.String(), nil
}

func TestStreamSendsSystemAndHistoryAndReturnsTokens(t *testing.T) {
	var got struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct{ Role, Content string }
	}
	p := fake(t, map[string]http.HandlerFunc{
		"POST /api/chat": func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&got)
			lines(w,
				`{"message":{"role":"assistant","content":"Hel"},"done":false}`,
				`{"message":{"role":"assistant","content":"lo"},"done":false}`,
				`{"message":{"role":"assistant","content":""},"done":true}`)
		},
	})
	ch, err := p.Stream(context.Background(), provider.Request{
		Model: "llama3.2:3b", System: "be brief",
		Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}, {Role: provider.RoleAssistant, Content: "yo"}, {Role: provider.RoleUser, Content: "again"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	text, err := drain(t, ch)
	if err != nil || text != "Hello" {
		t.Fatalf("got %q, %v", text, err)
	}
	if got.Model != "llama3.2:3b" || !got.Stream || len(got.Messages) != 4 ||
		got.Messages[0].Role != "system" || got.Messages[0].Content != "be brief" ||
		got.Messages[3].Role != "user" || got.Messages[3].Content != "again" {
		t.Errorf("request sent to Ollama = %+v", got)
	}
}

func TestStreamMissingModelAndUnreachable(t *testing.T) {
	p := fake(t, map[string]http.HandlerFunc{
		"POST /api/chat": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":"model 'nope' not found"}`)
		},
	})
	_, err := p.Stream(context.Background(), provider.Request{Model: "nope"})
	if !errors.Is(err, provider.ErrModelNotFound) {
		t.Errorf("want ErrModelNotFound, got %v", err)
	}

	down := ollama.New("ollama", "http://127.0.0.1:1") // nothing listens here
	if _, err := down.Stream(context.Background(), provider.Request{Model: "x"}); err == nil || errors.Is(err, provider.ErrModelNotFound) {
		t.Errorf("an unreachable server must give a non-notfound error, got %v", err)
	}
	if err := down.Check(context.Background()); err == nil {
		t.Error("Check should fail when Ollama is not running")
	}
}

func TestStreamMidStreamErrorAndCancel(t *testing.T) {
	p := fake(t, map[string]http.HandlerFunc{
		"POST /api/chat": func(w http.ResponseWriter, r *http.Request) {
			lines(w, `{"message":{"content":"par"},"done":false}`, `{"error":"model runner crashed"}`)
		},
	})
	ch, err := p.Stream(context.Background(), provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	text, err := drain(t, ch)
	if text != "par" || err == nil || !strings.Contains(err.Error(), "crashed") {
		t.Errorf("got %q, %v", text, err)
	}

	// Cancelling stops the stream and closes the channel.
	slow := fake(t, map[string]http.HandlerFunc{
		"POST /api/chat": func(w http.ResponseWriter, r *http.Request) {
			lines(w, `{"message":{"content":"a"},"done":false}`)
			<-r.Context().Done()
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	ch, err = slow.Stream(ctx, provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	<-ch
	cancel()
	select {
	case _, open := <-ch:
		if open {
			t.Error("expected the channel to close after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not stop after cancel")
	}
}

func TestPullReportsProgressAndErrors(t *testing.T) {
	p := fake(t, map[string]http.HandlerFunc{
		"POST /api/pull": func(w http.ResponseWriter, r *http.Request) {
			var req struct{ Model string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Model == "ghost" {
				lines(w, `{"error":"pull model manifest: file does not exist"}`)
				return
			}
			lines(w,
				`{"status":"pulling manifest"}`,
				`{"status":"pulling abc","total":100,"completed":40}`,
				`{"status":"pulling abc","total":100,"completed":100}`,
				`{"status":"success"}`)
		},
	})
	var got []provider.Progress
	if err := p.Pull(context.Background(), "llama3.2:3b", func(pr provider.Progress) { got = append(got, pr) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[1].Completed != 40 || got[1].Total != 100 || got[3].Status != "success" {
		t.Errorf("progress = %+v", got)
	}
	if err := p.Pull(context.Background(), "ghost", nil); !errors.Is(err, provider.ErrModelNotFound) {
		t.Errorf("want ErrModelNotFound, got %v", err)
	}
}

func TestDescribeReadsContextWindowAndCapabilities(t *testing.T) {
	p := fake(t, map[string]http.HandlerFunc{
		"POST /api/show": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"model_info":{"general.architecture":"llama","llama.context_length":131072},"capabilities":["completion","vision","tools"]}`)
		},
	})
	caps, err := p.Describe(context.Background(), "m")
	if err != nil || caps.ContextWindow != 131072 || !caps.Vision || !caps.Tools {
		t.Errorf("caps = %+v, %v", caps, err)
	}
}

func TestRemoveAndCheck(t *testing.T) {
	var deleted string
	p := fake(t, map[string]http.HandlerFunc{
		"DELETE /api/delete": func(w http.ResponseWriter, r *http.Request) {
			var req struct{ Model string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			deleted = req.Model
		},
		"GET /api/version": func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"version":"0.5.0"}`) },
	})
	if err := p.Remove(context.Background(), "llama3.2:3b"); err != nil || deleted != "llama3.2:3b" {
		t.Errorf("Remove: deleted %q, err %v", deleted, err)
	}
	if err := p.Check(context.Background()); err != nil {
		t.Errorf("Check: %v", err)
	}
}

func TestCountTokensIsAnEstimate(t *testing.T) {
	p := ollama.New("ollama", "")
	n, _ := p.CountTokens(context.Background(), "m", provider.Request{
		System: "12345678", Messages: []provider.Message{{Role: provider.RoleUser, Content: "12345678"}},
	})
	if n != 4 {
		t.Errorf("16 chars should estimate 4 tokens, got %d", n)
	}
}

func TestToolsAreOfferedAndToolCallsStreamedBack(t *testing.T) {
	var body map[string]json.RawMessage
	p := fake(t, map[string]http.HandlerFunc{"/api/chat": func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		lines(w,
			`{"message":{"role":"assistant","content":""},"done":false}`,
			`{"message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"delegate","arguments":{"agent":"coder","task":"xyz"}}}]},"done":false}`,
			`{"message":{"role":"assistant","content":""},"done":true}`)
	}})
	ch, err := p.Stream(context.Background(), provider.Request{Model: "m",
		Messages: []provider.Message{
			{Role: provider.RoleUser, Content: "ask coder"},
			{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "delegate", Arguments: json.RawMessage(`{"agent":"coder"}`)}}},
			{Role: provider.RoleTool, ToolCallID: "c1", ToolName: "delegate", Content: "result"},
		},
		Tools: []provider.ToolDef{{Name: "delegate", Description: "d", Parameters: map[string]any{"type": "object"}}}})
	if err != nil {
		t.Fatal(err)
	}
	var calls []provider.ToolCall
	for ev := range ch {
		if ev.Err != nil {
			t.Fatal(ev.Err)
		}
		if ev.ToolCall != nil {
			calls = append(calls, *ev.ToolCall)
		}
	}
	if len(calls) != 1 || calls[0].Name != "delegate" || calls[0].ID != "call_1" ||
		!strings.Contains(string(calls[0].Arguments), `"agent":"coder"`) {
		t.Errorf("calls = %+v", calls)
	}
	tools, msgs := string(body["tools"]), string(body["messages"])
	if !strings.Contains(tools, `"type":"function"`) || !strings.Contains(tools, `"name":"delegate"`) {
		t.Errorf("tools = %s", tools)
	}
	if !strings.Contains(msgs, `"tool_calls":[{"id":"c1","function":{"name":"delegate","arguments":{"agent":"coder"}}}]`) ||
		!strings.Contains(msgs, `"role":"tool"`) || !strings.Contains(msgs, `"tool_name":"delegate"`) {
		t.Errorf("messages = %s", msgs)
	}
}
