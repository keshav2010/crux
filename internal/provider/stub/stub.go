// Package stub is a fake provider used until real providers arrive (M1, M2) and in tests.
// Model "echo" streams back the last user message; model "down" always fails. When it is offered
// tools, "echo" also delegates on request: the message "delegate to <agent>: <task>" makes it call
// the delegate tool, and it then answers with the result. This lets delegation be tried without a
// real model.
package stub

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"crux/internal/provider"
)

const (
	ModelEcho = "echo"
	ModelDown = "down"
)

// ErrDown is returned by the "down" model to simulate an unreachable provider.
// It is transient, like a real outage.
var ErrDown = fmt.Errorf("%w: stub model is down", provider.ErrTransient)

// CheckModel reports whether a stub model is up; only "down" is not.
func (s *Stub) CheckModel(_ context.Context, model string) error {
	if model == ModelDown {
		return ErrDown
	}
	return nil
}

var _ provider.ModelChecker = (*Stub)(nil)

// Stub implements provider.Provider.
type Stub struct {
	name  string
	Delay time.Duration // pause between streamed tokens
}

// New returns a stub provider registered under name.
func New(name string) *Stub { return &Stub{name: name, Delay: 15 * time.Millisecond} }

func (s *Stub) Name() string { return s.name }

// ModelHash is the stub's embedding model: a lexical bag-of-words hash. It needs no model
// download and gives similar vectors to texts that share words, which is enough to test
// threading and to run Crux before Ollama is set up. It is not semantic.
const ModelHash = "hash"

const hashDims = 128

var _ provider.Embedder = (*Stub)(nil)

// Embed hashes each lower-cased word into one of hashDims buckets.
func (s *Stub) Embed(_ context.Context, _ string, input []string) ([][]float32, error) {
	out := make([][]float32, len(input))
	for i, text := range input {
		v := make([]float32, hashDims)
		for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
		}) {
			if len(w) < 3 { // skip very short words (a, to, is...)
				continue
			}
			h := uint32(2166136261)
			for _, c := range []byte(w) {
				h = (h ^ uint32(c)) * 16777619
			}
			v[h%hashDims]++
		}
		out[i] = v
	}
	return out, nil
}

func (s *Stub) Capabilities(string) provider.Capabilities {
	return provider.Capabilities{ContextWindow: 8192, Tools: true}
}

var delegateRe = regexp.MustCompile(`(?is)^\s*delegate to ([A-Za-z0-9][A-Za-z0-9_-]*):\s*(.+?)\s*$`)

func (s *Stub) CountTokens(_ context.Context, _ string, req provider.Request) (int, error) {
	n := len(strings.Fields(req.System))
	for _, m := range req.Messages {
		n += len(strings.Fields(m.Content))
	}
	return n, nil
}

func (s *Stub) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	if req.Model == ModelDown {
		return nil, ErrDown
	}
	last := ""
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == provider.RoleUser {
			last = req.Messages[i].Content
			break
		}
	}
	text := "echo: " + last
	if len(req.Tools) > 0 && len(req.Messages) > 0 {
		final := req.Messages[len(req.Messages)-1]
		if final.Role == provider.RoleTool { // a delegation finished: report what came back
			text = "delegation finished. " + final.Content
		} else if m := delegateRe.FindStringSubmatch(final.Content); final.Role == provider.RoleUser && m != nil {
			args, _ := json.Marshal(map[string]string{"agent": m[1], "task": m[2]})
			ch := make(chan provider.Event, 2)
			ch <- provider.Event{Token: "Delegating to " + m[1] + ". "}
			ch <- provider.Event{ToolCall: &provider.ToolCall{ID: "call_stub", Name: "delegate", Arguments: args}}
			close(ch)
			return ch, nil
		}
	}
	words := strings.SplitAfter(text, " ")
	ch := make(chan provider.Event)
	go func() {
		defer close(ch)
		for _, w := range words {
			if w == "" {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case ch <- provider.Event{Token: w}:
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.Delay):
			}
		}
	}()
	return ch, nil
}
