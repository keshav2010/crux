package client

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"crux/internal/agent"
	"crux/internal/api"
	"crux/internal/conversation"
	"crux/internal/fact"
	"crux/internal/provider"
)

// System returns machine info and model suggestions.
func (c *Client) System(ctx context.Context) (api.SystemView, error) {
	var v api.SystemView
	err := c.getJSON(ctx, "GET", "/v1/system", nil, &v)
	return v, err
}

// AddProvider registers a provider.
func (c *Client) AddProvider(ctx context.Context, name, typ, endpoint, apiKey string) (api.ProviderView, error) {
	var v api.ProviderView
	err := c.getJSON(ctx, "POST", "/v1/providers", map[string]string{"name": name, "type": typ, "endpoint": endpoint, "api_key": apiKey}, &v)
	return v, err
}

func (c *Client) Providers(ctx context.Context) ([]api.ProviderView, error) {
	var v []api.ProviderView
	err := c.getJSON(ctx, "GET", "/v1/providers", nil, &v)
	return v, err
}

func (c *Client) Provider(ctx context.Context, name string) (api.ProviderView, error) {
	var v api.ProviderView
	err := c.getJSON(ctx, "GET", "/v1/providers/"+url.PathEscape(name), nil, &v)
	return v, err
}

func (c *Client) RemoveProvider(ctx context.Context, name string) error {
	return c.getJSON(ctx, "DELETE", "/v1/providers/"+url.PathEscape(name), nil, nil)
}

func (c *Client) TestProvider(ctx context.Context, name string) (api.ProviderView, error) {
	var v api.ProviderView
	err := c.getJSON(ctx, "POST", "/v1/provider-tests", map[string]string{"id": name}, &v)
	return v, err
}

func (c *Client) Models(ctx context.Context) ([]api.ModelView, error) {
	var v []api.ModelView
	err := c.getJSON(ctx, "GET", "/v1/models", nil, &v)
	return v, err
}

// Model returns a model with the agents bound to it.
func (c *Client) Model(ctx context.Context, id string) (api.ModelDetail, error) {
	var v api.ModelDetail
	err := c.getJSON(ctx, "GET", "/v1/models/"+id, nil, &v)
	return v, err
}

func (c *Client) RemoveModel(ctx context.Context, id string, purge bool) error {
	path := "/v1/models/" + id
	if purge {
		path += "?purge=true"
	}
	return c.getJSON(ctx, "DELETE", path, nil, nil)
}

// TestModel does a small round trip and reports whether the model answered.
func (c *Client) TestModel(ctx context.Context, id string) (ok bool, detail string, err error) {
	var v struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := c.getJSON(ctx, "POST", "/v1/model-tests", map[string]string{"id": id}, &v); err != nil {
		return false, "", err
	}
	return v.OK, v.Error, nil
}

// AddModel installs a model through its provider and registers it, reporting download progress.
func (c *Client) AddModel(ctx context.Context, providerName, name string, onProgress func(provider.Progress)) (api.ModelView, error) {
	var done api.ModelView
	resp, err := c.do(ctx, "POST", "/v1/models", map[string]string{"provider": providerName, "name": name})
	if err != nil {
		return done, err
	}
	if resp.StatusCode >= 300 {
		return done, readError(resp)
	}
	defer resp.Body.Close()

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var event string
	finished := false
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data := strings.TrimPrefix(line, "data: ")
			switch event {
			case "progress":
				var p provider.Progress
				if json.Unmarshal([]byte(data), &p) == nil && onProgress != nil {
					onProgress(p)
				}
			case "done":
				if err := json.Unmarshal([]byte(data), &done); err != nil {
					return done, err
				}
				finished = true
			case "error":
				var eb api.ErrorBody
				_ = json.Unmarshal([]byte(data), &eb)
				return done, &APIError{Code: eb.Error.Code, Message: eb.Error.Message}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return done, err
	}
	if !finished {
		return done, fmt.Errorf("the daemon ended the download without finishing")
	}
	return done, nil
}

// AgentChanges are the fields of an agent that can be edited. Nil fields are left alone.
type AgentChanges struct {
	Model     *string           `json:"model"`
	Persona   *string           `json:"persona"`
	Fallbacks *[]agent.Fallback `json:"fallbacks"`
	OnOutage  *string           `json:"on_outage"`
	OnRemoval *string           `json:"on_removal"`
	// Delegation replaces the delegation settings; Allow takes agent names or IDs.
	Delegation *agent.Delegation `json:"delegation,omitempty"`
}

// EditAgent changes an agent's model, persona, fallbacks or policies.
func (c *Client) EditAgent(ctx context.Context, ref string, ch AgentChanges) (api.AgentView, error) {
	var v api.AgentView
	err := c.getJSON(ctx, "PATCH", "/v1/agents/"+url.PathEscape(ref), ch, &v)
	return v, err
}

// NewAgent describes an agent to create.
type NewAgent struct {
	Name      string           `json:"name"`
	Persona   string           `json:"persona"`
	Model     string           `json:"model"`
	Fallbacks []agent.Fallback `json:"fallbacks"`
	OnOutage  string           `json:"on_outage"`
	OnRemoval string           `json:"on_removal"`
	// Delegation is off when nil. Allow takes agent names or IDs.
	Delegation *agent.Delegation `json:"delegation,omitempty"`
}

func (c *Client) CreateAgent(ctx context.Context, a NewAgent) (api.AgentView, error) {
	var v api.AgentView
	err := c.getJSON(ctx, "POST", "/v1/agents", a, &v)
	return v, err
}

func (c *Client) DeleteAgent(ctx context.Context, ref string) error {
	return c.getJSON(ctx, "DELETE", "/v1/agents/"+url.PathEscape(ref), nil, nil)
}

// Embeddings reports the embedding setup.
func (c *Client) Embeddings(ctx context.Context) (api.EmbeddingView, error) {
	var v api.EmbeddingView
	err := c.getJSON(ctx, "GET", "/v1/embeddings", nil, &v)
	return v, err
}

// SetupEmbeddings installs and activates an embedding model, reporting download progress.
func (c *Client) SetupEmbeddings(ctx context.Context, providerName, model string, onProgress func(provider.Progress)) (api.EmbeddingView, error) {
	var done api.EmbeddingView
	resp, err := c.do(ctx, "POST", "/v1/embeddings", map[string]string{"provider": providerName, "model": model})
	if err != nil {
		return done, err
	}
	if resp.StatusCode >= 300 {
		return done, readError(resp)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var event string
	finished := false
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data := strings.TrimPrefix(line, "data: ")
			switch event {
			case "progress":
				var p provider.Progress
				if json.Unmarshal([]byte(data), &p) == nil && onProgress != nil {
					onProgress(p)
				}
			case "done":
				if err := json.Unmarshal([]byte(data), &done); err != nil {
					return done, err
				}
				finished = true
			case "error":
				var eb api.ErrorBody
				_ = json.Unmarshal([]byte(data), &eb)
				return done, &APIError{Code: eb.Error.Code, Message: eb.Error.Message}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return done, err
	}
	if !finished {
		return done, fmt.Errorf("the daemon ended the setup without finishing")
	}
	return done, nil
}

// AttachLog returns the thread engine's recent decisions for an agent (developer debug view).
func (c *Client) AttachLog(ctx context.Context, agentRef string, limit int) ([]conversation.AttachDecision, error) {
	var v []conversation.AttachDecision
	err := c.getJSON(ctx, "GET", fmt.Sprintf("/v1/debug/attach/%s?limit=%d", url.PathEscape(agentRef), limit), nil, &v)
	return v, err
}

// Facts lists an agent's learned and added facts; an empty agent means the default agent.
func (c *Client) Facts(ctx context.Context, agentRef string) ([]fact.Fact, error) {
	var v []fact.Fact
	err := c.getJSON(ctx, "GET", "/v1/knowledge?agent="+url.QueryEscape(agentRef), nil, &v)
	return v, err
}

func (c *Client) Fact(ctx context.Context, id string) (fact.Fact, error) {
	var v fact.Fact
	err := c.getJSON(ctx, "GET", "/v1/knowledge/"+url.PathEscape(id), nil, &v)
	return v, err
}

func (c *Client) AddFact(ctx context.Context, agentRef, content string) (fact.Fact, error) {
	var v fact.Fact
	err := c.getJSON(ctx, "POST", "/v1/knowledge", map[string]string{"agent": agentRef, "content": content}, &v)
	return v, err
}

func (c *Client) EditFact(ctx context.Context, id, content string) (fact.Fact, error) {
	var v fact.Fact
	err := c.getJSON(ctx, "PATCH", "/v1/knowledge/"+url.PathEscape(id), map[string]string{"content": content}, &v)
	return v, err
}

func (c *Client) DeleteFact(ctx context.Context, id string) error {
	return c.getJSON(ctx, "DELETE", "/v1/knowledge/"+url.PathEscape(id), nil, nil)
}

// RunQuery selects Runs to list. Empty fields match everything.
type RunQuery struct {
	Agent    string
	Statuses []string
	Limit    int
}

// Runs lists Runs, newest first.
func (c *Client) Runs(ctx context.Context, q RunQuery) ([]api.RunView, error) {
	v := url.Values{}
	if q.Agent != "" {
		v.Set("agent", q.Agent)
	}
	if len(q.Statuses) > 0 {
		v.Set("status", strings.Join(q.Statuses, ","))
	}
	if q.Limit > 0 {
		v.Set("limit", fmt.Sprint(q.Limit))
	}
	var out []api.RunView
	err := c.getJSON(ctx, "GET", "/v1/runs?"+v.Encode(), nil, &out)
	return out, err
}

// RunDetail is one Run with the IDs of the Runs it started.
type RunDetail struct {
	api.RunView
	Children []string `json:"children"`
}

func (c *Client) Run(ctx context.Context, id string) (RunDetail, error) {
	var out RunDetail
	err := c.getJSON(ctx, "GET", "/v1/runs/"+url.PathEscape(id), nil, &out)
	return out, err
}

// CancelRun stops a Run that has not finished, and the Runs it started.
func (c *Client) CancelRun(ctx context.Context, id string) error {
	return c.getJSON(ctx, "POST", "/v1/runs/"+url.PathEscape(id)+"/cancel", nil, nil)
}

// ApproveRun lets a delegated Run that waits for the user go ahead. With remember, the agent that
// asked may ask this agent again without approval.
func (c *Client) ApproveRun(ctx context.Context, id string, remember bool) error {
	return c.getJSON(ctx, "POST", "/v1/runs/"+url.PathEscape(id)+"/approve", map[string]bool{"remember": remember}, nil)
}

// RejectRun cancels a delegated Run that waits for the user.
func (c *Client) RejectRun(ctx context.Context, id string) error {
	return c.getJSON(ctx, "POST", "/v1/runs/"+url.PathEscape(id)+"/reject", nil, nil)
}
