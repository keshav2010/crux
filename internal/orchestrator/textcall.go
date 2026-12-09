package orchestrator

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"crux/internal/provider"
)

// Small local models often write the tool call as JSON in their reply instead of making a real
// tool call. When the tool is offered, the part of a reply from the first "{" on is held back
// while it streams; at the end it is either recognised as a delegate call (and run as one), or
// shown as ordinary text.

// holdback lets text stream until the first "{" and holds back everything after it.
type holdback struct {
	held bool
	buf  strings.Builder
}

// push takes the next token and returns the text that is safe to show now.
func (h *holdback) push(tok string) string {
	if h.held {
		h.buf.WriteString(tok)
		return ""
	}
	i := strings.IndexByte(tok, '{')
	if i < 0 {
		return tok
	}
	h.held = true
	h.buf.WriteString(tok[i:])
	return tok[:i]
}

// tail is the text that was held back.
func (h *holdback) tail() string { return h.buf.String() }

// callShape is the ways models write a tool call as JSON.
type callShape struct {
	Name       string          `json:"name"`
	Arguments  json.RawMessage `json:"arguments"`
	Parameters json.RawMessage `json:"parameters"`
	Function   *struct {
		Name       string          `json:"name"`
		Arguments  json.RawMessage `json:"arguments"`
		Parameters json.RawMessage `json:"parameters"`
	} `json:"function"`
}

// delegateArgs returns the arguments of a delegate call written in s, if s is one.
func delegateArgs(s string) (json.RawMessage, bool) {
	var c callShape
	if json.Unmarshal([]byte(s), &c) != nil {
		return nil, false
	}
	name, args := c.Name, firstRaw(c.Arguments, c.Parameters)
	if c.Function != nil {
		name, args = c.Function.Name, firstRaw(c.Function.Arguments, c.Function.Parameters)
	}
	if name != DelegateTool || len(args) == 0 {
		return nil, false
	}
	if args[0] == '"' { // arguments given as a string holding JSON
		var inner string
		if json.Unmarshal(args, &inner) != nil {
			return nil, false
		}
		args = json.RawMessage(inner)
	}
	var a struct{ Agent, Task string }
	var m map[string]any
	if json.Unmarshal(args, &m) != nil {
		return nil, false
	}
	a.Agent, _ = m["agent"].(string)
	a.Task, _ = m["task"].(string)
	if strings.TrimSpace(a.Agent) == "" || strings.TrimSpace(a.Task) == "" {
		return nil, false
	}
	return args, true
}

func firstRaw(a, b json.RawMessage) json.RawMessage {
	if len(a) > 0 && string(a) != "null" {
		return a
	}
	return b
}

// objectEnd returns the index just past the JSON object that starts at s[0] (which must be "{"),
// or -1 if it never closes. Braces inside strings do not count.
func objectEnd(s string) int {
	depth, inStr, esc := 0, false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case esc:
			esc = false
		case inStr:
			if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// textCalls finds delegate calls written as JSON in held-back text. A model often drops the last
// closing braces, so an object that does not close is tried with up to three added.
func textCalls(s string) []provider.ToolCall {
	var calls []provider.ToolCall
	for i := 0; i < len(s); {
		j := strings.IndexByte(s[i:], '{')
		if j < 0 {
			break
		}
		start := i + j
		obj, next := s[start:], 0
		if end := objectEnd(obj); end > 0 {
			obj, next = obj[:end], start+end
			if args, ok := delegateArgs(obj); ok {
				calls = append(calls, provider.ToolCall{Name: DelegateTool, Arguments: args})
				i = next
				continue
			}
			i = start + 1 // not a call; look inside it too
			continue
		}
		fixed := false
		for add := 1; add <= 3 && !fixed; add++ {
			if args, ok := delegateArgs(obj + strings.Repeat("}", add)); ok {
				calls = append(calls, provider.ToolCall{Name: DelegateTool, Arguments: args})
				fixed = true
			}
		}
		if fixed {
			break // an unclosed object runs to the end of the text
		}
		i = start + 1
	}
	for n := range calls {
		calls[n].ID = fmt.Sprintf("text_call_%d", n+1)
	}
	return calls
}

var jsonLead = regexp.MustCompile(`(?im)^[^\n{]*\b(json|function call|tool call)\b[^\n{]*$\n?`)

// scrub removes, from text a model wrote after a tool already ran, delegate calls written as
// JSON and the line that introduces them. Text without such a call is returned unchanged.
func scrub(s string) string {
	removed := false
	for i := 0; i < len(s); {
		j := strings.IndexByte(s[i:], '{')
		if j < 0 {
			break
		}
		start := i + j
		obj := s[start:]
		if end := objectEnd(obj); end > 0 {
			obj = obj[:end]
		}
		if _, ok := delegateArgs(obj); ok {
			s, removed = s[:start]+s[start+len(obj):], true
			i = start
			continue
		}
		if objectEnd(obj) < 0 { // an unclosed call runs to the end
			for add := 1; add <= 3; add++ {
				if _, ok := delegateArgs(obj + strings.Repeat("}", add)); ok {
					s, removed = s[:start], true
					break
				}
			}
			if removed {
				break
			}
		}
		i = start + 1
	}
	if !removed {
		return s
	}
	return strings.TrimRight(jsonLead.ReplaceAllString(s, ""), " \n\t")
}
