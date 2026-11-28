package brokerclient

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"unicode/utf8"

	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func (a *agent) Subscribe(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error) {
	if name == "" || len(name) > messaging.MaxChannelNameBytes || !utf8.ValidString(name) || opts.Urgency > messaging.Normal {
		return "", messaging.ErrInvalidArgument
	}
	if err := a.check(); err != nil {
		return "", err
	}
	if opts.Echo != nil {
		echo := *opts.Echo
		opts.Echo = &echo
	}
	q := a.request("subscribe")
	q.Name = strings.Clone(name)
	q.Options = &opts
	r, err := a.client.invoke(ctx, q, nil)
	return r.Queue, err
}
func (a *agent) Queues(ctx context.Context) ([]messaging.QueueInfo, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	r, err := a.client.invoke(ctx, a.request("queues"), nil)
	return wire.Queues(r.Queues), err
}

// Queues lists named channels using trusted host access, without agent policy.
func (c *Client) Queues(ctx context.Context) ([]messaging.QueueInfo, error) {
	r, err := c.invoke(ctx, c.request("host_queues"), nil)
	return wire.Queues(r.Queues), err
}
func (a *agent) Unsubscribe(ctx context.Context, id messaging.QueueID) error {
	if err := a.check(); err != nil {
		return err
	}
	q := a.request("begin_unsubscribe")
	q.Queue = id
	return a.client.removeChannel(ctx, q)
}
func (a *agent) DeleteQueue(ctx context.Context, id messaging.QueueID, opts messaging.DeleteOptions) error {
	if err := a.check(); err != nil {
		return err
	}
	q := a.request("begin_delete")
	q.Queue = id
	q.Delete = &opts
	return a.client.removeChannel(ctx, q)
}

// DeleteQueue administers a channel using trusted host access. Agent.DeleteQueue
// instead uses the service's configured agent authorization policy.
func (c *Client) DeleteQueue(ctx context.Context, id messaging.QueueID, opts messaging.DeleteOptions) error {
	q := c.request("begin_host_delete")
	q.Queue = id
	q.Delete = &opts
	return c.removeChannel(ctx, q)
}

func (c *Client) lifecycleNotice() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lifecycle == nil {
		c.lifecycle = make(chan struct{})
	}
	return c.lifecycle
}
func (c *Client) lifecycleChangedLocked() {
	if c.lifecycle != nil {
		close(c.lifecycle)
	}
	c.lifecycle = make(chan struct{})
}

// removeChannel never holds the control slot while waiting for saves. Its
// durable token lets finalization or cancellation reconcile after a restart.
func (c *Client) removeChannel(ctx context.Context, q wire.Request) error {
	if ctx == nil {
		return messaging.ErrInvalidArgument
	}
	if len(q.Queue) > 128 {
		return messaging.ErrUnknownQueue
	}
	c.mu.Lock()
	if err := c.cause(); err != nil {
		c.mu.Unlock()
		return err
	}
	c.wg.Add(1)
	c.mu.Unlock()
	q.Token = rand.Text()
	cleanupNeeded := false
	defer func() {
		cleanup := func() {
			defer c.wg.Done()
			if !cleanupNeeded || c.ctx.Err() != nil {
				return
			}
			cleanupCtx, stop := context.WithTimeout(c.ctx, c.cfg.RecoveryTimeout)
			defer stop()
			cancel := q
			cancel.Kind = "cancel_channel"
			_, _ = c.invoke(cleanupCtx, cancel, nil)
		}
		if cleanupNeeded && ctx.Err() != nil && c.ctx.Err() == nil {
			go cleanup()
			return
		}
		cleanup()
	}()
	changed := c.lifecycleNotice()
	r, err := c.invoke(ctx, q, nil)
	if err != nil {
		var unknown *OutcomeUnknownError
		cleanupNeeded = errors.As(err, &unknown)
		return err
	}
	cleanupNeeded = r.Pending
	for r.Pending {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.ctx.Done():
			return c.cause()
		case <-changed:
		}
		changed = c.lifecycleNotice()
		finish := q
		finish.Kind = "finish_channel"
		r, err = c.invoke(ctx, finish, nil)
		if err != nil {
			return err
		}
		cleanupNeeded = r.Pending
	}
	return nil
}
