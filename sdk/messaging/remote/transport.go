package remote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/internal/httpbody"
	"github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func (c *Client) post(ctx context.Context, path string, q messagingwire.Request) (messagingwire.Response, error) {
	var r messagingwire.Response
	data, err := json.Marshal(q)
	if err != nil {
		return r, err
	}
	if int64(len(data)) > c.frame {
		return r, messaging.ErrTooLarge
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin()+path, bytes.NewReader(data))
	if err != nil {
		return r, err
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return r, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return r, fmt.Errorf("garden HTTP status %d", resp.StatusCode)
	}
	data, err = httpbody.Read(resp.Body, c.frame, resp.ContentLength)
	if err != nil {
		return r, err
	}
	if int64(len(data)) > c.frame {
		return r, errors.New("garden response exceeds advertised limit")
	}
	err = json.Unmarshal(data, &r)
	if err == nil && r.Protocol != messagingwire.ProtocolVersion {
		err = fmt.Errorf("%w: incompatible Zenloop Garden protocol", messaging.ErrUnsupported)
	}
	return r, err
}

func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// notifications owns reconnect. Heartbeats and control failures only invalidate
// the current stream; after Ready every local registration is checked again.
func (c *Client) notifications() {
	defer c.wg.Done()
	delay := 100 * time.Millisecond
	for c.ctx.Err() == nil {
		err := c.readNotifications()
		if c.ctx.Err() != nil {
			return
		}
		if errors.Is(err, ErrSessionExpired) {
			c.fail(err)
			return
		}
		c.disconnected()
		if !pause(c.ctx, delay/2+time.Duration(rand.Int64N(int64(delay/2)+1))) {
			return
		}
		delay = min(delay*2, 2*time.Second)
	}
}

func (c *Client) readNotifications() error {
	req, err := http.NewRequestWithContext(c.ctx, http.MethodGet, c.origin()+messagingwire.EventsPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Zenloop-Client", c.client)
	req.Header.Set("X-Zenloop-Namespace", c.cfg.Namespace)
	req.Header.Set("Authorization", "Bearer "+c.secret)
	req.Header.Set("X-Zenloop-Protocol", strconv.Itoa(messagingwire.ProtocolVersion))
	resp, err := c.events.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("garden events HTTP %d", resp.StatusCode)
	}
	c.mu.Lock()
	c.body = resp.Body
	c.mu.Unlock()
	// Individual event lines are bounded independently of the lifetime of the stream.
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 256), 4096)
	first := true
	for scanner.Scan() {
		var n messagingwire.Notification
		if err := json.Unmarshal(scanner.Bytes(), &n); err != nil {
			return err
		}
		if n.Code == messagingwire.Expired {
			return ErrSessionExpired
		}
		if n.Code != "" {
			err := (messagingwire.Response{Code: n.Code}).Error()
			if errors.Is(err, messaging.ErrUnsupported) {
				c.fail(err)
			}
			return err
		}
		if first {
			if !n.Ready {
				return errors.New("garden notification stream missing Ready")
			}
			first = false
			c.mu.Lock()
			if !c.connected {
				c.connected = true
				close(c.online)
			}
			if c.outage != nil {
				c.outage.Stop()
				c.outage = nil
			}
			c.wakeLocked()
			c.lifecycleChangedLocked()
			c.mu.Unlock()
			continue
		}
		c.mu.Lock()
		if n.Lifecycle {
			c.lifecycleChangedLocked()
		} else if n.Inbox == "" {
			c.wakeLocked()
		} else if a := c.agents[n.Inbox]; a != nil {
			a.wakeLocked()
		}
		c.mu.Unlock()
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}

func (c *Client) heartbeats() {
	defer c.wg.Done()
	ticker := time.NewTicker(c.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
		}
		if err := c.waitOnline(c.ctx); err != nil {
			return
		}
		ctx, stop := context.WithTimeout(c.ctx, min(c.heartbeat, 5*time.Second))
		r, err := c.post(ctx, messagingwire.HeartbeatPath, c.request("heartbeat"))
		stop()
		if err != nil {
			c.disconnected()
			continue
		}
		if c.authenticated(r) != nil {
			c.disconnected()
		}
	}
}

type result struct {
	response messagingwire.Response
	err      error
}
type operation struct {
	mu        sync.Mutex
	done      bool
	abandoned bool
	result    result
	ready     chan struct{}
}

// invoke keeps its serialized slot through reconciliation and late-result cleanup.
// onResult runs before releasing the slot, and must use exchange rather than invoke.
func (c *Client) invoke(ctx context.Context, q messagingwire.Request, onResult func(messagingwire.Response, bool)) (messagingwire.Response, error) {
	if ctx == nil {
		return messagingwire.Response{}, messaging.ErrInvalidArgument
	}
	select {
	case <-ctx.Done():
		return messagingwire.Response{}, ctx.Err()
	case <-c.ctx.Done():
		return messagingwire.Response{}, c.cause()
	case <-c.gate:
	}
	c.mu.Lock()
	if err := c.cause(); err != nil {
		c.mu.Unlock()
		c.gate <- struct{}{}
		return messagingwire.Response{}, err
	}
	if c.seq == messagingwire.MaxSequence {
		c.mu.Unlock()
		c.gate <- struct{}{}
		c.fail(errors.New("garden sequence exhausted"))
		return messagingwire.Response{}, c.cause()
	}
	c.seq++
	q.Sequence = c.seq
	c.wg.Add(1)
	c.mu.Unlock()
	op := &operation{ready: make(chan struct{})}
	go func() {
		defer c.wg.Done()
		defer func() { c.gate <- struct{}{} }()
		r, err := c.exchange(ctx, q)
		if err != nil && (r.Code == "" || r.Code == messagingwire.Unavailable || r.Code == messagingwire.Expired || r.Code == messagingwire.Stale) {
			err = &OutcomeUnknownError{Operation: q.Kind, Sequence: q.Sequence, Err: err}
		}
		op.mu.Lock()
		abandoned := op.abandoned
		if onResult != nil && err == nil {
			onResult(r, abandoned)
		}
		op.result = result{r, err}
		op.done = true
		close(op.ready)
		op.mu.Unlock()
	}()
	select {
	case <-op.ready:
		op.mu.Lock()
		r := op.result
		op.mu.Unlock()
		return r.response, r.err
	case <-ctx.Done():
		op.mu.Lock()
		if op.done {
			r := op.result
			op.mu.Unlock()
			return r.response, r.err
		}
		op.abandoned = true
		op.mu.Unlock()
		return messagingwire.Response{}, &OutcomeUnknownError{Operation: q.Kind, Sequence: q.Sequence, Err: ctx.Err()}
	case <-c.ctx.Done():
		return messagingwire.Response{}, &OutcomeUnknownError{Operation: q.Kind, Sequence: q.Sequence, Err: c.cause()}
	}
}

// exchange can reconcile a canceled submitted operation without executing one
// that never committed. The server records its canceled result at the same sequence.
func (c *Client) exchange(caller context.Context, q messagingwire.Request) (messagingwire.Response, error) {
	ctx, stop := context.WithTimeout(c.ctx, c.cfg.RecoveryTimeout)
	defer stop()
	for {
		if err := c.waitOnline(ctx); err != nil {
			c.fail(err)
			return messagingwire.Response{}, c.cause()
		}
		attempt, finish := context.WithTimeout(ctx, 5*time.Second)
		var stopCaller func() bool
		if caller.Err() != nil {
			q.ResolveOnly = true
		} else if !q.ResolveOnly {
			stopCaller = context.AfterFunc(caller, finish)
		}
		r, err := c.post(attempt, messagingwire.OperationPath, q)
		if stopCaller != nil {
			stopCaller()
		}
		finish()
		if err == nil && r.Code != messagingwire.Unavailable {
			return r, c.authenticated(r)
		}
		if errors.Is(err, messaging.ErrTooLarge) || errors.Is(err, messaging.ErrUnsupported) {
			c.fail(err)
			return r, c.cause()
		}
		if ctx.Err() != nil {
			c.fail(ctx.Err())
			return r, c.cause()
		}
		c.disconnected()
	}
}
