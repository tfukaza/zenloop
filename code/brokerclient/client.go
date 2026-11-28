// Package brokerclient implements optional inbox and channel messaging through Zenloop Code Message Broker.
// It uses only the standard library and starts no work until New is called.
// Inspired by Kaleado's https://github.com/Kaleado/nqueue and
// https://github.com/Kaleado/nchat; independently implemented in Go.
package brokerclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

// ErrSessionExpired means the service discarded this client's expired lease.
// Terminal client errors also match messaging.ErrClosed.
var ErrSessionExpired = errors.New("broker client lease expired")

// OutcomeUnknownError means a submitted operation's result was not established
// before its caller stopped waiting. Reconciliation continues within the client's
// recovery budget. Do not publish a replacement on the assumption nothing happened.
type OutcomeUnknownError struct {
	Operation string
	Sequence  uint64
	Err       error
}

func (e *OutcomeUnknownError) Error() string {
	return fmt.Sprintf("broker %s (sequence %d): outcome unknown: %v", e.Operation, e.Sequence, e.Err)
}
func (e *OutcomeUnknownError) Unwrap() error { return e.Err }

// Config selects a private Unix socket or an authenticated HTTPS service. Zero RecoveryTimeout selects 30 seconds.
// Share one Client per process. Each owns at most two HTTP control connections
// and one notification connection, independent of the number of agents.
type Config struct {
	SocketPath string
	// Endpoint is an HTTPS origin, mutually exclusive with SocketPath.
	Endpoint string
	// TLSConfig supplies the client certificate and server trust for Endpoint.
	// Certificate bytes and trust pools are copied. Private keys and captured
	// callback, cache, random-source and writer objects remain caller-owned;
	// they must support concurrent use and retain their configured behavior.
	TLSConfig       *tls.Config
	Namespace       string
	RecoveryTimeout time.Duration
}

// Client implements messaging.Broker. Its registration credentials are ephemeral:
// service restarts recover, but restoration of a crashed client is unsupported.
// Callbacks and shared queue limits belong to the Zenloop Code Message Broker service configuration.
type Client struct {
	ctx            context.Context
	cancel         context.CancelCauseFunc
	cfg            Config
	http           *http.Client
	events         *http.Client
	transport      *http.Transport
	eventTransport *http.Transport
	client, secret string
	frame          int64
	messageLimit   int
	heartbeat      time.Duration
	gate           chan struct{}
	seq            uint64
	mu             sync.Mutex
	agents         map[messaging.QueueID]*agent
	online         chan struct{}
	lifecycle      chan struct{}
	connected      bool
	body           io.ReadCloser
	outage         *time.Timer
	wg             sync.WaitGroup
	done           chan struct{}
}

var _ messaging.Broker = (*Client)(nil)

// New connects explicitly and waits until notifications are subscribed. It never
// launches a service, follows redirects, or retries an uncertain Open.
func New(backendCtx context.Context, cfg Config) (*Client, error) {
	if backendCtx == nil || cfg.Namespace == "" || len(cfg.Namespace) > 128 || cfg.RecoveryTimeout < 0 {
		return nil, fmt.Errorf("%w: context, namespace and nonnegative recovery timeout required", messaging.ErrInvalidArgument)
	}
	var err error
	cfg, err = resolveConnection(cfg)
	if err != nil {
		return nil, err
	}
	if err := backendCtx.Err(); err != nil {
		return nil, err
	}
	if cfg.RecoveryTimeout == 0 {
		cfg.RecoveryTimeout = 30 * time.Second
	}
	ctx, cancel := context.WithCancelCause(backendCtx)
	c := &Client{ctx: ctx, cancel: cancel, cfg: cfg, frame: 64 << 10, gate: make(chan struct{}, 1), agents: make(map[messaging.QueueID]*agent), online: make(chan struct{}), lifecycle: make(chan struct{}), done: make(chan struct{})}
	c.gate <- struct{}{}
	makeTransport := func(max int) *http.Transport {
		transport := &http.Transport{MaxConnsPerHost: max, MaxIdleConns: max, MaxIdleConnsPerHost: max, DisableCompression: true, ReadBufferSize: 4096, WriteBufferSize: 4096, ResponseHeaderTimeout: 5 * time.Second, TLSHandshakeTimeout: 5 * time.Second, TLSClientConfig: cfg.TLSConfig}
		if cfg.SocketPath != "" {
			transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", cfg.SocketPath)
			}
		} else {
			transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
		}
		return transport
	}
	c.transport = makeTransport(2)
	c.eventTransport = makeTransport(1)
	noRedirect := func(*http.Request, []*http.Request) error { return errors.New("broker redirects are unsupported") }
	c.http = &http.Client{Transport: c.transport, CheckRedirect: noRedirect}
	c.events = &http.Client{Transport: c.eventTransport, CheckRedirect: noRedirect}
	openCtx, stop := context.WithTimeout(ctx, min(5*time.Second, cfg.RecoveryTimeout))
	r, err := c.post(openCtx, brokerwire.OpenPath, brokerwire.Request{Protocol: brokerwire.ProtocolVersion, Namespace: cfg.Namespace})
	stop()
	if err == nil {
		err = r.Error()
	}
	if err == nil && (r.Client == "" || len(r.Client) > 128 || r.Secret == "" || len(r.Secret) > 128 || r.HeartbeatInterval <= 0 || r.LeaseDuration <= r.HeartbeatInterval || r.MaxFrameBytes < 1024 || r.MaxFrameBytes > 64<<20 || r.MaxMessageBytes <= 0 || int64(r.MaxMessageBytes) > r.MaxFrameBytes) {
		err = errors.New("invalid broker handshake")
	}
	if err != nil {
		cancel(err)
		c.transport.CloseIdleConnections()
		c.eventTransport.CloseIdleConnections()
		return nil, err
	}
	c.client, c.secret, c.frame, c.heartbeat = r.Client, r.Secret, r.MaxFrameBytes, time.Duration(r.HeartbeatInterval)
	c.messageLimit = r.MaxMessageBytes
	c.wg.Add(2)
	c.mu.Lock()
	c.outage = time.AfterFunc(cfg.RecoveryTimeout, func() { c.fail(errors.New("broker initial notification subscription timed out")) })
	c.mu.Unlock()
	context.AfterFunc(ctx, c.shutdown)
	go c.notifications()
	go c.heartbeats()
	if err = c.waitOnline(ctx); err != nil {
		<-c.done
		return nil, err
	}
	return c, nil
}

func (c *Client) fail(err error) { c.cancel(errors.Join(messaging.ErrClosed, err)) }
func (c *Client) cause() error {
	if err := context.Cause(c.ctx); err != nil {
		return errors.Join(messaging.ErrClosed, err)
	}
	return nil
}

// shutdown runs once after lifetime cancellation. Teardown has its own bounded
// context because a canceled operation context cannot release remote resources.
func (c *Client) shutdown() {
	c.mu.Lock()
	if c.outage != nil {
		c.outage.Stop()
		c.outage = nil
	}
	body := c.body
	for _, a := range c.agents {
		a.invalidateLocked()
	}
	c.mu.Unlock()
	if body != nil {
		_ = body.Close()
	}
	c.wg.Wait()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), min(5*time.Second, c.cfg.RecoveryTimeout))
	_, _ = c.post(ctx, brokerwire.OperationPath, c.request("close"))
	cancel()
	c.transport.CloseIdleConnections()
	c.eventTransport.CloseIdleConnections()
	close(c.done)
}

// Close cancels and joins this client's work and releases its registrations. It
// never closes the shared service. waitCtx bounds waiting only; Close can be joined
// again. A lost teardown connection is reclaimed by server lease expiry.
func (c *Client) Close(waitCtx context.Context) error {
	if waitCtx == nil {
		return messaging.ErrInvalidArgument
	}
	c.fail(messaging.ErrClosed)
	select {
	case <-c.done:
		return nil
	case <-waitCtx.Done():
		return waitCtx.Err()
	}
}

func (c *Client) request(kind string) brokerwire.Request {
	return brokerwire.Request{Protocol: brokerwire.ProtocolVersion, Namespace: c.cfg.Namespace, Client: c.client, Secret: c.secret, Kind: kind}
}

func (c *Client) waitOnline(ctx context.Context) error {
	c.mu.Lock()
	ready := c.online
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ctx.Done():
		return c.cause()
	case <-ready:
		return c.cause()
	}
}

func (c *Client) wakeLocked() {
	for _, a := range c.agents {
		a.wakeLocked()
	}
}

func (c *Client) disconnected() {
	c.mu.Lock()
	if c.ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	if c.connected {
		c.connected = false
		c.online = make(chan struct{})
	}
	if c.outage == nil {
		c.outage = time.AfterFunc(c.cfg.RecoveryTimeout, func() { c.fail(errors.New("broker recovery timed out")) })
	}
	body := c.body
	c.body = nil
	c.mu.Unlock()
	if body != nil {
		_ = body.Close()
	}
}

func (c *Client) authenticated(r brokerwire.Response) error {
	if r.Code == brokerwire.Expired {
		c.fail(ErrSessionExpired)
		return c.cause()
	}
	if r.Code == brokerwire.Stale {
		c.fail(errors.New("broker rejected operation sequence"))
		return c.cause()
	}
	return r.Error()
}

// ReserveIDs reserves raw identities durably through the shared Broker authority.
func (c *Client) ReserveIDs(ctx context.Context, count int) ([]string, error) {
	if ctx == nil || count < 1 || count > wordid.BatchSize {
		return nil, messaging.ErrInvalidArgument
	}
	q := c.request("reserve_ids")
	q.ReserveCount = count
	result, err := c.invoke(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	if len(result.IDs) != count {
		return nil, fmt.Errorf("broker: invalid ID reservation size")
	}
	seen := make(map[string]bool, count)
	for _, id := range result.IDs {
		if !wordid.Valid(id) || seen[id] {
			return nil, fmt.Errorf("broker: invalid reserved identity")
		}
		seen[id] = true
	}
	return result.IDs, nil
}
