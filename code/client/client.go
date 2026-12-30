// Package client provides a typed client for a supervised ZenLoop Code worker.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/code/api"
)

// Client connects to a loopback worker. It is safe for concurrent use.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// New validates the worker handshake and binds its bearer token.
func New(ready api.Ready, token string) (*Client, error) {
	u, err := url.Parse(ready.URL)
	if err != nil || ready.Version != api.Version || u.Scheme != "http" || u.User != nil ||
		u.Path != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || u.Port() == "" ||
		!net.ParseIP(u.Hostname()).IsLoopback() {
		return nil, fmt.Errorf("invalid worker readiness")
	}
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return nil, fmt.Errorf("invalid worker token")
	}
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 45 * time.Second}
	h := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &Client{base: u.String() + api.Prefix, token: token, http: h}, nil
}

// Close releases idle connections. The caller owns request cancellation.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// Error describes an unsuccessful worker response.
type Error struct {
	Status int
	Detail api.Error
}

func (e *Error) Error() string {
	return fmt.Sprintf("worker HTTP %d: %s", e.Status, e.Detail.Error)
}

func (c *Client) request(ctx context.Context, method, path string, input any) (*http.Response, error) {
	return c.requestWithKey(ctx, method, path, input, "")
}

func (c *Client) requestWithKey(ctx context.Context, method, path string, input any, key string) (*http.Response, error) {
	var body io.Reader
	if input != nil {
		payload, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	result := &Error{Status: resp.StatusCode}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result.Detail); err != nil {
		result.Detail.Error = http.StatusText(resp.StatusCode)
	}
	return nil, result
}

func receive[T any](ctx context.Context, c *Client, method, path string, input any) (T, error) {
	var output T
	resp, err := c.request(ctx, method, path, input)
	if err != nil {
		return output, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&output)
	return output, err
}

func sessionPath(id string) string { return "/sessions/" + url.PathEscape(id) }
func agentPath(session, agent string) string {
	return sessionPath(session) + "/agents/" + url.PathEscape(agent)
}

// Sessions lists saved and loaded conversations.
func (c *Client) Sessions(ctx context.Context) ([]api.Session, error) {
	return receive[[]api.Session](ctx, c, http.MethodGet, "/sessions", nil)
}

// Create starts an idle conversation.
func (c *Client) Create(ctx context.Context) (api.Session, error) {
	return receive[api.Session](ctx, c, http.MethodPost, "/sessions", struct{}{})
}

// Session reads a committed conversation summary.
func (c *Client) Session(ctx context.Context, id string) (api.Session, error) {
	return receive[api.Session](ctx, c, http.MethodGet, sessionPath(id), nil)
}

// Restore loads a saved conversation for explicit continuation.
func (c *Client) Restore(ctx context.Context, id string) (api.Session, error) {
	return receive[api.Session](ctx, c, http.MethodPost, sessionPath(id)+"/restore", struct{}{})
}

// CloseSession stops the loaded session and releases its resources.
func (c *Client) CloseSession(ctx context.Context, id string) error {
	_, err := receive[json.RawMessage](ctx, c, http.MethodPost, sessionPath(id)+"/close", struct{}{})
	return err
}

// Definitions lists the project's validated definition catalog.
func (c *Client) Definitions(ctx context.Context) ([]api.Definition, error) {
	return receive[[]api.Definition](ctx, c, http.MethodGet, "/definitions", nil)
}

// Agents lists addressable agents in the project.
func (c *Client) Agents(ctx context.Context) ([]api.ProjectAgent, error) {
	return receive[[]api.ProjectAgent](ctx, c, http.MethodGet, "/agents", nil)
}

// Agent reads committed history and queued input.
func (c *Client) Agent(ctx context.Context, session, agent string) (api.AgentDetail, error) {
	return receive[api.AgentDetail](ctx, c, http.MethodGet, agentPath(session, agent), nil)
}

// Fork prepares an idle child with the selected agent's conversation.
func (c *Client) Fork(ctx context.Context, session, agent string) (api.Agent, error) {
	return receive[api.Agent](ctx, c, http.MethodPost, agentPath(session, agent)+"/fork", struct{}{})
}

// Send admits input for delivery and returns its operation receipt.
func (c *Client) Send(ctx context.Context, session, agent string, input api.MessageInput) (api.Receipt, error) {
	return receive[api.Receipt](ctx, c, http.MethodPost, agentPath(session, agent)+"/messages", input)
}

// Start starts an explicit assignment.
func (c *Client) Start(ctx context.Context, session, agent string, input api.MessageInput) (api.Started, error) {
	return receive[api.Started](ctx, c, http.MethodPost, agentPath(session, agent)+"/start", input)
}

// Receipt reads an admitted operation's committed status.
func (c *Client) Receipt(ctx context.Context, session, operation string) (api.Receipt, error) {
	return receive[api.Receipt](ctx, c, http.MethodGet, sessionPath(session)+"/operations/"+url.PathEscape(operation), nil)
}

// Work reads a retained background outcome.
func (c *Client) Work(ctx context.Context, session, id string) (api.Work, error) {
	return receive[api.Work](ctx, c, http.MethodGet, sessionPath(session)+"/work/"+url.PathEscape(id), nil)
}

// CancelTask requests cancellation of a task.
func (c *Client) CancelTask(ctx context.Context, session, id string) error {
	_, err := receive[json.RawMessage](ctx, c, http.MethodPost, sessionPath(session)+"/tasks/"+url.PathEscape(id)+"/cancel", struct{}{})
	return err
}

// CancelWork requests cancellation of background work.
func (c *Client) CancelWork(ctx context.Context, session, id string) error {
	_, err := receive[json.RawMessage](ctx, c, http.MethodPost, sessionPath(session)+"/work/"+url.PathEscape(id)+"/cancel", struct{}{})
	return err
}

// Observe reads one event stream. ready is called after subscription; reread
// authoritative state then and on each change. A lost stream returns an error.
// Reconnecting by calling Observe again never resubmits work.
func (c *Client) Observe(ctx context.Context, ready func() error, changed func(api.Changed) error) error {
	resp, err := c.request(ctx, http.MethodGet, "/events", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	var event string
	var data []string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			switch event {
			case "ready":
				if ready != nil {
					err = ready()
				}
			case "changed":
				var change api.Changed
				err = json.Unmarshal([]byte(strings.Join(data, "\n")), &change)
				if err == nil && changed != nil {
					err = changed(change)
				}
			}
			if err != nil {
				return err
			}
			event, data = "", data[:0]
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// StartRun submits a definition with a caller-owned idempotency key.
func (c *Client) StartRun(ctx context.Context, key string, input api.RunRequest) (api.Run, error) {
	resp, err := c.requestWithKey(ctx, http.MethodPost, "/runs", input, key)
	if err != nil {
		return api.Run{}, err
	}
	defer resp.Body.Close()
	var out api.Run
	err = json.NewDecoder(resp.Body).Decode(&out)
	return out, err
}

// Runs lists retained runs in the worker's project.
func (c *Client) Runs(ctx context.Context) ([]api.Run, error) {
	return receive[[]api.Run](ctx, c, http.MethodGet, "/runs", nil)
}

// Run reads a committed run projection.
func (c *Client) Run(ctx context.Context, id string) (api.Run, error) {
	return receive[api.Run](ctx, c, http.MethodGet, "/runs/"+url.PathEscape(id), nil)
}

// CancelRun requests cancellation without waiting for the run to settle.
func (c *Client) CancelRun(ctx context.Context, id string) (api.Run, error) {
	return receive[api.Run](ctx, c, http.MethodPost, "/runs/"+url.PathEscape(id)+"/cancel", nil)
}

var errRunSettled = errors.New("run settled")

// WaitRun waits for a terminal projection. A disconnected stream is reopened
// and the current state is reread without resubmitting or canceling the run.
func (c *Client) WaitRun(ctx context.Context, id string) (api.Run, error) {
	var run api.Run
	read := func() error {
		current, err := c.Run(ctx, id)
		if err != nil {
			return err
		}
		run = current
		if run.Status.Terminal() {
			return errRunSettled
		}
		return nil
	}

	for {
		err := c.Observe(ctx, read, func(change api.Changed) error {
			if change.SessionID == run.SessionID {
				return read()
			}
			return nil
		})
		if err == errRunSettled {
			return run, nil
		}
		if ctx.Err() != nil {
			return run, ctx.Err()
		}
		var rejected *Error
		if errors.As(err, &rejected) && rejected.Status < 500 {
			return run, err
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return run, ctx.Err()
		case <-timer.C:
		}
	}
}

// ProjectSettings inspects declared models, project limits, and credential status.
func (c *Client) ProjectSettings(ctx context.Context) (api.ProjectSettings, error) {
	return receive[api.ProjectSettings](ctx, c, http.MethodGet, "/settings", nil)
}

// AgentSettings reads the committed settings of an agent without waking it.
func (c *Client) AgentSettings(ctx context.Context, session, agent string) (api.AgentSettings, error) {
	return receive[api.AgentSettings](ctx, c, http.MethodGet, agentPath(session, agent)+"/settings", nil)
}

// ReloadSettings submits a YAML reload and waits until it commits or is rejected.
func (c *Client) ReloadSettings(ctx context.Context, session, agent string) (api.AgentSettings, error) {
	return receive[api.AgentSettings](ctx, c, http.MethodPost, agentPath(session, agent)+"/reload", struct{}{})
}
