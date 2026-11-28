package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/tfukaza/zenloop/code/api"
)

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
