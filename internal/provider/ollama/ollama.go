// Package ollama is the adapter for a local Ollama server (https://ollama.com).
// All Ollama wire-format details live here and nowhere else.
package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"crux/internal/provider"
)

// DefaultEndpoint is where Ollama listens by default.
const DefaultEndpoint = "http://127.0.0.1:11434"

// defaultContextWindow is used when a model's real window is unknown.
const defaultContextWindow = 4096

// Provider implements provider.Provider, provider.Checker and provider.Manager.
type Provider struct {
	name string
	base string
	hc   *http.Client
}

var (
	_ provider.Provider = (*Provider)(nil)
	_ provider.Checker  = (*Provider)(nil)
	_ provider.Manager  = (*Provider)(nil)
	_ provider.Lister   = (*Provider)(nil)
)

// New returns an Ollama provider registered under name. An empty endpoint means the default.
func New(name, endpoint string) *Provider {
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	// No overall client timeout: streams and downloads are long. Callers bound them with ctx.
	return &Provider{name: name, base: strings.TrimRight(endpoint, "/"), hc: &http.Client{}}
}

func (p *Provider) Name() string { return p.name }

// Capabilities returns conservative defaults; the registry holds the real values (see Describe).
func (p *Provider) Capabilities(string) provider.Capabilities {
	return provider.Capabilities{ContextWindow: defaultContextWindow}
}

// CountTokens is an estimate (about 4 characters per token); Ollama has no tokenizer endpoint.
func (p *Provider) CountTokens(_ context.Context, _ string, req provider.Request) (int, error) {
	chars := utf8.RuneCountInString(req.System)
	for _, m := range req.Messages {
		chars += utf8.RuneCountInString(m.Content)
	}
	return (chars + 3) / 4, nil
}

// Check reports whether the Ollama server answers.
func (p *Provider) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/api/version", nil)
	if err != nil {
		return err
	}
	resp, err := p.hc.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach Ollama at %s: %w", p.base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Ollama at %s answered %s", p.base, resp.Status)
	}
	return nil
}

type chatMessage struct {
	Role      string         `json:"role"`
	Content   string         `json:"content"`
	ToolCalls []chatToolCall `json:"tool_calls,omitempty"`
	ToolName  string         `json:"tool_name,omitempty"`
}

type chatToolCall struct {
	ID       string `json:"id,omitempty"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type chatLine struct {
	Message chatMessage `json:"message"`
	Done    bool        `json:"done"`
	Error   string      `json:"error"`
}

// Stream sends a chat request and streams the reply tokens.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	msgs := make([]chatMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, chatMessage{Role: "system", Content: req.System})
	}
	for _, m := range req.Messages {
		cm := chatMessage{Role: string(m.Role), Content: m.Content}
		if m.Role == provider.RoleTool {
			cm.ToolName = m.ToolName
		}
		for _, tc := range m.ToolCalls {
			var c chatToolCall
			c.ID, c.Function.Name, c.Function.Arguments = tc.ID, tc.Name, tc.Arguments
			if len(c.Function.Arguments) == 0 {
				c.Function.Arguments = json.RawMessage("{}")
			}
			cm.ToolCalls = append(cm.ToolCalls, c)
		}
		msgs = append(msgs, cm)
	}
	body := map[string]any{"model": req.Model, "messages": msgs, "stream": true}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": t.Parameters,
			}})
		}
		body["tools"] = tools
	}
	resp, err := p.post(ctx, "/api/chat", body)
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
		dec := json.NewDecoder(resp.Body)
		calls := 0
		for {
			var line chatLine
			if err := dec.Decode(&line); err != nil {
				if errors.Is(err, io.EOF) || ctx.Err() != nil {
					return
				}
				send(provider.Event{Err: fmt.Errorf("read Ollama stream: %w", err)})
				return
			}
			if line.Error != "" {
				send(provider.Event{Err: errors.New("ollama: " + line.Error)})
				return
			}
			if line.Message.Content != "" && !send(provider.Event{Token: line.Message.Content}) {
				return
			}
			for _, tc := range line.Message.ToolCalls {
				calls++
				call := provider.ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments}
				if call.ID == "" { // Ollama may not number calls
					call.ID = fmt.Sprintf("call_%d", calls)
				}
				if len(call.Arguments) == 0 || string(call.Arguments) == "null" {
					call.Arguments = json.RawMessage("{}")
				}
				if !send(provider.Event{ToolCall: &call}) {
					return
				}
			}
			if line.Done {
				return
			}
		}
	}()
	return ch, nil
}

// Pull downloads a model.
func (p *Provider) Pull(ctx context.Context, model string, progress func(provider.Progress)) error {
	resp, err := p.post(ctx, "/api/pull", map[string]any{"model": model, "stream": true})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return p.statusError(resp, model)
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var line struct {
			Status    string `json:"status"`
			Total     int64  `json:"total"`
			Completed int64  `json:"completed"`
			Error     string `json:"error"`
		}
		if err := dec.Decode(&line); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read Ollama pull stream: %w", err)
		}
		if line.Error != "" {
			if strings.Contains(line.Error, "not found") || strings.Contains(line.Error, "file does not exist") {
				return fmt.Errorf("%w: %s", provider.ErrModelNotFound, line.Error)
			}
			return errors.New("ollama: " + line.Error)
		}
		if progress != nil {
			progress(provider.Progress{Status: line.Status, Completed: line.Completed, Total: line.Total})
		}
	}
}

// Describe reads an installed model's context window and capabilities.
func (p *Provider) Describe(ctx context.Context, model string) (provider.Capabilities, error) {
	caps := provider.Capabilities{ContextWindow: defaultContextWindow}
	resp, err := p.post(ctx, "/api/show", map[string]any{"model": model})
	if err != nil {
		return caps, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return caps, p.statusError(resp, model)
	}
	var show struct {
		ModelInfo    map[string]any `json:"model_info"`
		Capabilities []string       `json:"capabilities"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&show); err != nil {
		return caps, fmt.Errorf("decode Ollama show response: %w", err)
	}
	for k, v := range show.ModelInfo {
		if n, ok := v.(float64); ok && n > 0 && strings.HasSuffix(k, ".context_length") {
			caps.ContextWindow = int(n)
		}
	}
	for _, c := range show.Capabilities {
		switch c {
		case "vision":
			caps.Vision = true
		case "tools":
			caps.Tools = true
		}
	}
	return caps, nil
}

var _ provider.Embedder = (*Provider)(nil)

// Embed returns one vector per input text.
func (p *Provider) Embed(ctx context.Context, model string, input []string) ([][]float32, error) {
	resp, err := p.post(ctx, "/api/embed", map[string]any{"model": model, "input": input})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, p.statusError(resp, model)
	}
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode Ollama embed response: %w", err)
	}
	if len(out.Embeddings) != len(input) {
		return nil, fmt.Errorf("ollama returned %d embeddings for %d inputs", len(out.Embeddings), len(input))
	}
	return out.Embeddings, nil
}

// ListInstalled returns the models the Ollama server already has (GET /api/tags).
func (p *Provider) ListInstalled(ctx context.Context) ([]provider.InstalledModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach Ollama at %s: %w", p.base, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, p.statusError(resp, "")
	}
	defer resp.Body.Close()
	var body struct {
		Models []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("ollama: unreadable model list: %w", err)
	}
	out := make([]provider.InstalledModel, 0, len(body.Models))
	for _, m := range body.Models {
		out = append(out, provider.InstalledModel{Name: m.Name, SizeBytes: m.Size})
	}
	return out, nil
}

// Remove deletes a model from Ollama's storage.
func (p *Provider) Remove(ctx context.Context, model string) error {
	b, _ := json.Marshal(map[string]any{"model": model})
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, p.base+"/api/delete", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.hc.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach Ollama at %s: %w", p.base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return p.statusError(resp, model)
	}
	return nil
}

func (p *Provider) post(ctx context.Context, path string, body any) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot reach Ollama at %s: %v", provider.ErrTransient, p.base, err)
	}
	return resp, nil
}

// statusError turns a non-200 response into an error, closing the body.
// A 404 means the model is not installed.
func (p *Provider) statusError(resp *http.Response, model string) error {
	defer resp.Body.Close()
	var body struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&body)
	msg := body.Error
	if msg == "" {
		msg = resp.Status
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %s (%s)", provider.ErrModelNotFound, model, msg)
	}
	if resp.StatusCode >= 500 {
		return fmt.Errorf("%w: ollama: %s", provider.ErrTransient, msg)
	}
	return fmt.Errorf("ollama: %s", msg)
}
