package remote

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

type agent struct {
	client *Client
	id     string
	inbox  messaging.QueueID
	valid  bool
	busy   bool
	notify chan struct{}
	ready  chan struct{}
}

var _ messaging.Agent = (*agent)(nil)

func (a *agent) ID() string                     { return a.id }
func (a *agent) Inbox() messaging.QueueID       { return a.inbox }
func (a *agent) Notifications() <-chan struct{} { return a.notify }
func (a *agent) wakeLocked() {
	if !a.valid {
		return
	}
	select {
	case a.notify <- struct{}{}:
	default:
	}
	select {
	case a.ready <- struct{}{}:
	default:
	}
}
func (a *agent) invalidateLocked() {
	if a.valid {
		a.valid = false
		close(a.notify)
		select {
		case a.ready <- struct{}{}:
		default:
		}
	}
}
func (a *agent) check() error {
	c := a.client
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.cause(); err != nil {
		return err
	}
	if !a.valid {
		return messaging.ErrUnregistered
	}
	return nil
}
func (a *agent) request(kind string) messagingwire.Request {
	q := a.client.request(kind)
	q.AgentID = []byte(a.id)
	q.Inbox = a.inbox
	return q
}

// Register creates an identity shared across all clients of the service namespace.
func (c *Client) Register(ctx context.Context, id string) (messaging.Agent, error) {
	if id == "" || len(id) > messaging.MaxAgentIDBytes {
		return nil, messaging.ErrInvalidArgument
	}
	q := c.request("register")
	id = strings.Clone(id)
	q.AgentID = []byte(id)
	var a *agent
	_, err := c.invoke(ctx, q, func(r messagingwire.Response, abandoned bool) {
		if r.Inbox == "" {
			c.fail(fmt.Errorf("garden registration returned empty inbox"))
			return
		}
		if abandoned {
			if c.seq == messagingwire.MaxSequence {
				c.fail(fmt.Errorf("garden sequence exhausted during registration cleanup"))
				return
			}
			cleanup := c.request("unregister")
			cleanup.AgentID = []byte(id)
			cleanup.Inbox = r.Inbox
			c.seq++
			cleanup.Sequence = c.seq
			_, _ = c.exchange(c.ctx, cleanup)
			return
		}
		a = &agent{client: c, id: id, inbox: r.Inbox, valid: true, notify: make(chan struct{}, 1), ready: make(chan struct{}, 1)}
		c.mu.Lock()
		if c.ctx.Err() != nil {
			c.mu.Unlock()
			a = nil
			return
		}
		c.agents[r.Inbox] = a
		a.wakeLocked()
		c.mu.Unlock()
	})
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, c.cause()
	}
	return a, nil
}

// Unregister invalidates a registration after server confirmation. The service
// rejects removal of inboxes with active consumers, including empty waiters.
func (c *Client) Unregister(ctx context.Context, id string) error {
	q := c.request("unregister")
	q.AgentID = []byte(id)
	c.mu.Lock()
	for inbox, a := range c.agents {
		if a.id == id && a.valid {
			q.Inbox = inbox
			break
		}
	}
	c.mu.Unlock()
	if q.Inbox == "" {
		return messaging.ErrUnregistered
	}
	_, err := c.invoke(ctx, q, func(_ messagingwire.Response, _ bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for inbox, a := range c.agents {
			if a.id == id {
				a.invalidateLocked()
				delete(c.agents, inbox)
			}
		}
	})
	return err
}

func (a *agent) Publish(ctx context.Context, to messaging.QueueID, out messaging.Outgoing) (messaging.Receipt, error) {
	if len(to) > 128 {
		return messaging.Receipt{}, messaging.ErrUnknownQueue
	}
	if len(out.Body) > a.client.messageLimit {
		return messaging.Receipt{}, messaging.ErrTooLarge
	}
	if err := a.check(); err != nil {
		return messaging.Receipt{}, err
	}
	q := a.request("publish")
	q.Queue = to
	q.Outgoing = messagingwire.Outgoing{Body: []byte(out.Body), Urgency: out.Urgency}
	r, err := a.client.invoke(ctx, q, nil)
	return r.Receipt, err
}
func validateRead(ctx context.Context, opts messaging.ReadOptions) error {
	if ctx == nil || opts.MaxMessages <= 0 || opts.MaxBytes <= 0 {
		return messaging.ErrInvalidArgument
	}
	return ctx.Err()
}
func (a *agent) Peek(ctx context.Context, opts messaging.ReadOptions) ([]messaging.Message, error) {
	if err := validateRead(ctx, opts); err != nil {
		return nil, err
	}
	if err := a.check(); err != nil {
		return nil, err
	}
	q := a.request("peek")
	q.Read = opts
	r, err := a.client.invoke(ctx, q, nil)
	return messagingwire.Messages(r.Messages), err
}

func (a *agent) Consume(ctx context.Context, opts messaging.ReadOptions, handler messaging.Handler) (int, error) {
	if err := validateRead(ctx, opts); err != nil {
		return 0, err
	}
	if handler == nil {
		return 0, messaging.ErrInvalidArgument
	}
	c := a.client
	c.mu.Lock()
	if err := c.cause(); err != nil {
		c.mu.Unlock()
		return 0, err
	}
	if !a.valid {
		c.mu.Unlock()
		return 0, messaging.ErrUnregistered
	}
	if a.busy {
		c.mu.Unlock()
		return 0, messaging.ErrBusy
	}
	a.busy = true
	c.wg.Add(1)
	c.mu.Unlock()
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() { stop(); cancel() }()
	token := rand.Text()
	committed := false
	failure := ""
	defer func() {
		defer func() {
			c.mu.Lock()
			a.busy = false
			c.mu.Unlock()
			c.wg.Done()
		}()
		if committed || c.ctx.Err() != nil {
			return
		}
		cleanupCtx, finish := context.WithTimeout(c.ctx, c.cfg.RecoveryTimeout)
		defer finish()
		q := a.request("abort_consume")
		q.Token = token
		q.Failure = failure
		if _, err := c.invoke(cleanupCtx, q, nil); err != nil && c.ctx.Err() == nil {
			c.fail(fmt.Errorf("consume reservation cleanup: %w", err))
		}
	}()
	q := a.request("begin_consume")
	q.Token = token
	q.Read = opts
	r, err := c.invoke(callCtx, q, nil)
	for err == nil {
		if len(r.Messages) > 0 {
			if err = callCtx.Err(); err != nil {
				return 0, err
			}
			if err = handler(callCtx, messagingwire.Messages(r.Messages)); err != nil {
				failure = err.Error()
				if len(failure) > 4096 {
					failure = strings.Clone(failure[:4096])
				}
				return 0, fmt.Errorf("consume handler: %w", err)
			}
			// A successful external save needs bounded finalization even when its caller
			// was canceled. Retrying this commit never runs the handler a second time.
			finalize, finish := context.WithTimeout(c.ctx, c.cfg.RecoveryTimeout)
			commit := a.request("commit_consume")
			commit.Token = token
			saved, saveErr := c.invoke(finalize, commit, nil)
			finish()
			if saveErr != nil {
				committed = true
				return 0, saveErr
			}
			committed = true
			return saved.Count, nil
		}
		if !opts.Wait {
			committed = true
			return 0, nil
		}
		select {
		case <-callCtx.Done():
			return 0, callCtx.Err()
		case <-a.ready:
		}
		if err = a.check(); err != nil {
			return 0, err
		}
		q = a.request("read_consume")
		q.Token = token
		q.Read = opts
		r, err = c.invoke(callCtx, q, nil)
	}
	return 0, err
}
