// Package client is the CLI's thin HTTP client for the daemon. It contains no business logic.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"crux/internal/api"
	"crux/internal/config"
	"crux/internal/orchestrator"
)

// Client talks to a running daemon.
type Client struct {
	base  string
	token string
	hc    *http.Client
}

// APIError is an error response from the daemon.
type APIError struct {
	Status  int
	Code    string
	Message string
	Result  *orchestrator.Result
}

func (e *APIError) Error() string { return e.Message }

// Connect returns a client for the daemon, starting it on demand when autostart is true.
func Connect(p config.Paths, autostart bool) (*Client, error) {
	token, err := config.EnsureToken(p)
	if err != nil {
		return nil, err
	}
	c := &Client{token: token, hc: &http.Client{}}
	c.setAddr(p)
	if c.healthy() {
		return c, nil
	}
	if !autostart {
		return nil, fmt.Errorf("the daemon is not running (start it with `crux daemon start`)")
	}
	if err := StartDaemon(p); err != nil {
		return nil, err
	}
	c.setAddr(p)
	return c, nil
}

func (c *Client) setAddr(p config.Paths) {
	addr := config.Addr()
	if d, err := config.ReadDaemonInfo(p); err == nil && d.Addr != "" {
		addr = d.Addr
	}
	c.base = "http://" + addr
}

func (c *Client) healthy() bool {
	hc := &http.Client{Timeout: 700 * time.Millisecond}
	resp, err := hc.Get(c.base + "/v1/health")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// StartDaemon launches `crux daemon run` detached and waits until it answers.
func StartDaemon(p config.Paths) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logf, err := os.OpenFile(p.LogFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(exe, "daemon", "run")
	cmd.Stdout, cmd.Stderr = logf, logf
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	_ = cmd.Process.Release()

	// Wait for the daemon to start answering requests.
	probe := &Client{hc: &http.Client{}}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		probe.setAddr(p)
		if probe.healthy() {
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("the daemon did not start in time; see %s", p.LogFile)
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.hc.Do(req)
}

func readError(resp *http.Response) error {
	defer resp.Body.Close()
	var eb api.ErrorBody
	b, _ := io.ReadAll(resp.Body)
	if json.Unmarshal(b, &eb) != nil || eb.Error.Message == "" {
		return &APIError{Status: resp.StatusCode, Code: "http", Message: fmt.Sprintf("daemon returned %s", resp.Status)}
	}
	return &APIError{Status: resp.StatusCode, Code: eb.Error.Code, Message: eb.Error.Message, Result: eb.Result}
}

func (c *Client) getJSON(ctx context.Context, method, path string, in, out any) error {
	resp, err := c.do(ctx, method, path, in)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Init performs first-time setup and returns the default agent.
func (c *Client) Init(ctx context.Context, name, persona string) (api.AgentView, error) {
	var v api.AgentView
	err := c.getJSON(ctx, "POST", "/v1/init", map[string]string{"name": name, "persona": persona}, &v)
	return v, err
}

// Agents lists agents.
func (c *Client) Agents(ctx context.Context) ([]api.AgentView, error) {
	var v []api.AgentView
	err := c.getJSON(ctx, "GET", "/v1/agents", nil, &v)
	return v, err
}

// Agent returns one agent by name or ID.
func (c *Client) Agent(ctx context.Context, ref string) (api.AgentView, error) {
	var v api.AgentView
	err := c.getJSON(ctx, "GET", "/v1/agents/"+ref, nil, &v)
	return v, err
}

// Shutdown asks the daemon to stop.
func (c *Client) Shutdown(ctx context.Context) error {
	return c.getJSON(ctx, "POST", "/v1/shutdown", nil, nil)
}

// AskOnce sends a message and returns the finished result without streaming.
func (c *Client) AskOnce(ctx context.Context, message string) (*orchestrator.Result, error) {
	var res orchestrator.Result
	err := c.getJSON(ctx, "POST", "/v1/ask", map[string]any{"message": message, "stream": false}, &res)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// AskStream sends a message and calls onEvent for each streamed event.
// It returns an *APIError for failures that happen before streaming starts.
func (c *Client) AskStream(ctx context.Context, message string, onEvent func(orchestrator.Event)) error {
	resp, err := c.do(ctx, "POST", "/v1/ask", map[string]any{"message": message, "stream": true})
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	defer resp.Body.Close()

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var event string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data := strings.TrimPrefix(line, "data: ")
			if event == "error" {
				var eb api.ErrorBody
				_ = json.Unmarshal([]byte(data), &eb)
				return &APIError{Code: eb.Error.Code, Message: eb.Error.Message}
			}
			var ev orchestrator.Event
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				return fmt.Errorf("bad event from daemon: %w", err)
			}
			onEvent(ev)
		}
	}
	return sc.Err()
}
