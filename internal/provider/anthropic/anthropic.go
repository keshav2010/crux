// Package anthropic is the adapter for the Claude API (Messages API over HTTPS).
// All Anthropic wire-format details and quirks live here and nowhere else.
package anthropic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"crux/internal/provider"
)

// DefaultEndpoint is the public Claude API.
const DefaultEndpoint = "https://api.anthropic.com"

const (
	apiVersion           = "2023-06-01"
	defaultMaxTokens     = 4096
	defaultContextWindow = 200000
)

// Provider implements provider.Provider, provider.Checker and provider.Manager.
// For a remote provider, "installing" a model only verifies that it exists.
type Provider struct {
	name   string
	base   string
	key    string
	hc     *http.Client
	MaxOut int // max_tokens per reply
}

var (
	_ provider.Provider = (*Provider)(nil)
	_ provider.Checker  = (*Provider)(nil)
	_ provider.Manager  = (*Provider)(nil)
)

// New returns a Claude provider using key. An empty endpoint means the public API.
func New(name, endpoint, key string) *Provider {
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	return &Provider{name: name, base: strings.TrimRight(endpoint, "/"), key: key, hc: &http.Client{}, MaxOut: defaultMaxTokens}
}

func (p *Provider) Name() string { return p.name }

func (p *Provider) Capabilities(string) provider.Capabilities {
	return provider.Capabilities{ContextWindow: defaultContextWindow, Vision: true, Tools: true}
}

type message struct {
	Role string `json:"role"`
	// Content is a string for plain text, or a list of blocks when the message carries tool use.
	Content any `json:"content"`
}

// block is one content block of a message.
type block map[string]any

// toWire converts provider-neutral messages to the shape the Messages API requires:
// it must start with a user message and roles must alternate, so leading assistant
// messages are dropped and consecutive messages of one role are joined. A tool result is a
// user message holding a tool_result block, and an assistant tool call is a tool_use block.
func toWire(in []provider.Message) []message {
	type pending struct {
		role   string
		blocks []block
	}
	var acc []pending
	for _, m := range in {
		role, blocks := "user", []block{{"type": "text", "text": m.Content}}
		switch m.Role {
		case provider.RoleAssistant:
			role = "assistant"
			if len(m.ToolCalls) > 0 {
				blocks = nil
				if m.Content != "" {
					blocks = append(blocks, block{"type": "text", "text": m.Content})
				}
				for _, tc := range m.ToolCalls {
					input := tc.Arguments
					if len(input) == 0 {
						input = json.RawMessage("{}")
					}
					blocks = append(blocks, block{"type": "tool_use", "id": tc.ID, "name": tc.Name, "input": input})
				}
			}
		case provider.RoleTool:
			blocks = []block{{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": m.Content}}
		}
		if len(acc) == 0 && role != "user" {
			continue
		}
		if n := len(acc); n > 0 && acc[n-1].role == role {
			last := &acc[n-1]
			if len(last.blocks) == 1 && last.blocks[0]["type"] == "text" && len(blocks) == 1 && blocks[0]["type"] == "text" {
				last.blocks[0]["text"] = last.blocks[0]["text"].(string) + "\n\n" + blocks[0]["text"].(string)
			} else {
				last.blocks = append(last.blocks, blocks...)
			}
			continue
		}
		acc = append(acc, pending{role, blocks})
	}
	out := make([]message, 0, len(acc))
	for _, p := range acc {
		if len(p.blocks) == 1 && p.blocks[0]["type"] == "text" {
			out = append(out, message{Role: p.role, Content: p.blocks[0]["text"]}) // plain text stays a string
			continue
		}
		out = append(out, message{Role: p.role, Content: p.blocks})
	}
	return out
}

func (p *Provider) body(req provider.Request, stream bool) map[string]any {
	b := map[string]any{"model": req.Model, "messages": toWire(req.Messages)}
	if req.System != "" {
		if req.CacheSystem {
			// Prompt caching: mark the stable system prompt so repeated turns reuse it.
			b["system"] = []map[string]any{{
				"type": "text", "text": req.System, "cache_control": map[string]string{"type": "ephemeral"},
			}}
		} else {
			b["system"] = req.System
		}
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": t.Parameters})
		}
		b["tools"] = tools
	}
	if stream {
		b["max_tokens"] = p.MaxOut
		b["stream"] = true
	}
	return b
}

// CountTokens asks the API; if that fails it falls back to an estimate.
func (p *Provider) CountTokens(ctx context.Context, model string, req provider.Request) (int, error) {
	req.Model = model
	resp, err := p.do(ctx, http.MethodPost, "/v1/messages/count_tokens", p.body(req, false))
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			var out struct {
				InputTokens int `json:"input_tokens"`
			}
			if json.NewDecoder(resp.Body).Decode(&out) == nil {
				return out.InputTokens, nil
			}
		}
	}
	chars := utf8.RuneCountInString(req.System)
	for _, m := range req.Messages {
		chars += utf8.RuneCountInString(m.Content)
	}
	return (chars + 3) / 4, nil
}

// Check verifies connectivity and the API key.
func (p *Provider) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := p.do(ctx, http.MethodGet, "/v1/models?limit=1", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return p.statusError(resp, "")
	}
	return nil
}

// CheckModel verifies that one model is available.
func (p *Provider) CheckModel(ctx context.Context, model string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := p.Describe(ctx, model)
	return err
}

var _ provider.ModelChecker = (*Provider)(nil)

// Stream sends a streaming Messages request.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	resp, err := p.do(ctx, http.MethodPost, "/v1/messages", p.body(req, true))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, p.statusError(resp, req.Model)
	}
	ch := make(chan provider.Event)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		send := func(ev provider.Event) bool {
			select {
			case ch <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		var event string
		type toolUse struct {
			id, name string
			args     strings.Builder
		}
		tools := map[int]*toolUse{} // tool_use blocks being streamed, by block index
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data := strings.TrimPrefix(line, "data: ")
				switch event {
				case "content_block_start":
					var s struct {
						Index int `json:"index"`
						Block struct {
							Type string `json:"type"`
							ID   string `json:"id"`
							Name string `json:"name"`
						} `json:"content_block"`
					}
					if json.Unmarshal([]byte(data), &s) == nil && s.Block.Type == "tool_use" {
						tools[s.Index] = &toolUse{id: s.Block.ID, name: s.Block.Name}
					}
				case "content_block_stop":
					var s struct {
						Index int `json:"index"`
					}
					if json.Unmarshal([]byte(data), &s) == nil {
						if tu := tools[s.Index]; tu != nil {
							delete(tools, s.Index)
							args := tu.args.String()
							if strings.TrimSpace(args) == "" {
								args = "{}"
							}
							call := provider.ToolCall{ID: tu.id, Name: tu.name, Arguments: json.RawMessage(args)}
							if !send(provider.Event{ToolCall: &call}) {
								return
							}
						}
					}
				case "content_block_delta":
					var d struct {
						Index int `json:"index"`
						Delta struct {
							Type        string `json:"type"`
							Text        string `json:"text"`
							PartialJSON string `json:"partial_json"`
						} `json:"delta"`
					}
					if json.Unmarshal([]byte(data), &d) != nil {
						continue
					}
					switch {
					case d.Delta.Type == "text_delta" && d.Delta.Text != "":
						if !send(provider.Event{Token: d.Delta.Text}) {
							return
						}
					case d.Delta.Type == "input_json_delta":
						if tu := tools[d.Index]; tu != nil {
							tu.args.WriteString(d.Delta.PartialJSON)
						}
					}
				case "error":
					var e struct {
						Error struct{ Type, Message string } `json:"error"`
					}
					_ = json.Unmarshal([]byte(data), &e)
					err := fmt.Errorf("anthropic: %s: %s", e.Error.Type, e.Error.Message)
					if e.Error.Type == "overloaded_error" || e.Error.Type == "api_error" || e.Error.Type == "rate_limit_error" {
						err = fmt.Errorf("%w: %v", provider.ErrTransient, err)
					}
					send(provider.Event{Err: err})
					return
				case "message_stop":
					return
				}
			}
		}
		if err := sc.Err(); err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) {
			send(provider.Event{Err: fmt.Errorf("%w: read Anthropic stream: %v", provider.ErrTransient, err)})
		}
	}()
	return ch, nil
}

// Pull verifies that the model exists. There is nothing to download for a remote model.
func (p *Provider) Pull(ctx context.Context, model string, progress func(provider.Progress)) error {
	if progress != nil {
		progress(provider.Progress{Status: "verifying " + model})
	}
	_, err := p.Describe(ctx, model)
	return err
}

// Describe reads the model's limits from the Models API.
func (p *Provider) Describe(ctx context.Context, model string) (provider.Capabilities, error) {
	caps := p.Capabilities(model)
	resp, err := p.do(ctx, http.MethodGet, "/v1/models/"+url.PathEscape(model), nil)
	if err != nil {
		return caps, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return caps, p.statusError(resp, model)
	}
	var info struct {
		MaxInputTokens int `json:"max_input_tokens"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&info)
	if info.MaxInputTokens > 0 {
		caps.ContextWindow = info.MaxInputTokens
	}
	return caps, nil
}

// Remove does nothing: a remote model is not stored locally.
func (p *Provider) Remove(context.Context, string) error { return nil }

func (p *Provider) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", p.key)
	req.Header.Set("anthropic-version", apiVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: cannot reach the Anthropic API: %v", provider.ErrTransient, err)
	}
	return resp, nil
}

// statusError turns a non-200 response into a classified error and closes the body.
func (p *Provider) statusError(resp *http.Response, model string) error {
	defer resp.Body.Close()
	var body struct {
		Error struct{ Type, Message string } `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&body)
	msg := body.Error.Message
	if msg == "" {
		msg = resp.Status
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%w: %s", provider.ErrAuth, msg)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s (%s)", provider.ErrModelNotFound, model, msg)
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return fmt.Errorf("%w: anthropic: %s", provider.ErrTransient, msg)
	}
	return fmt.Errorf("anthropic: %s", msg)
}
