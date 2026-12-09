package orchestrator

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHoldback(t *testing.T) {
	var h holdback
	got := h.push("Hello ") + h.push("there {\"a\"") + h.push(": 1}") + h.push(" tail")
	if got != "Hello there " {
		t.Fatalf("shown = %q", got)
	}
	if h.tail() != `{"a": 1} tail` {
		t.Fatalf("tail = %q", h.tail())
	}
}

func TestTextCalls(t *testing.T) {
	cases := map[string]string{
		"plain":         `{"name":"delegate","arguments":{"agent":"sse","task":"do it"}}`,
		"parameters":    `{"name": "delegate", "parameters": {"agent": "sse", "task": "do it"}}`,
		"function wrap": `{"type":"function","function":{"name":"delegate","parameters":{"agent":"sse","task":"do it"}}}`,
		"missing brace": `{"type":"function","function":{"name":"delegate","parameters":{"agent":"sse","task":"do it"}}`,
		"string args":   `{"name":"delegate","arguments":"{\"agent\":\"sse\",\"task\":\"do it\"}"}`,
		"after prose":   "Here is the call:\n" + `{"name":"delegate","arguments":{"agent":"sse","task":"do it"}}` + "\nthanks",
	}
	for name, in := range cases {
		calls := textCalls(in)
		if len(calls) != 1 {
			t.Errorf("%s: got %d calls", name, len(calls))
			continue
		}
		var a struct{ Agent, Task string }
		if err := json.Unmarshal(calls[0].Arguments, &a); err != nil || a.Agent != "sse" || a.Task != "do it" {
			t.Errorf("%s: arguments %s (%v)", name, calls[0].Arguments, err)
		}
		if calls[0].Name != DelegateTool || calls[0].ID == "" {
			t.Errorf("%s: call = %+v", name, calls[0])
		}
	}
}

func TestTextCallsIgnoresOtherJSON(t *testing.T) {
	for _, in := range []string{
		`{"name":"response","output":"hi"}`,
		`{"name":"delegate","arguments":{"agent":"sse"}}`, // no task
		`{"name":"delegate","arguments":{"agent":"","task":"x"}}`,
		"```json\n{\"id\": 1}\n```",
		`{ broken`,
	} {
		if calls := textCalls(in); len(calls) != 0 {
			t.Errorf("%q gave %d calls", in, len(calls))
		}
	}
}

func TestScrub(t *testing.T) {
	in := "Here is the JSON representation of the function call:\n" +
		`{"name":"delegate","arguments":{"agent":"sse","task":"x"}}`
	if got := scrub(in); got != "" {
		t.Errorf("scrub = %q", got)
	}
	in = "Done. " + `{"type":"function","function":{"name":"delegate","parameters":{"agent":"a","task":"b"}}`
	if got := scrub(in); got != "Done." {
		t.Errorf("unclosed: scrub = %q", got)
	}
	keep := "Use JSON like this:\n{\"a\": 1}"
	if got := scrub(keep); got != keep {
		t.Errorf("ordinary text changed: %q", got)
	}
	if strings.Contains(scrub("x "+`{"name":"delegate","arguments":{"agent":"s","task":"t"}} y`), "delegate") {
		t.Error("call left in text")
	}
}
