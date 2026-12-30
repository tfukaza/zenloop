// Package brokerclient implements optional inbox and channel messaging through ZenLoop Code Message Broker.
// It uses only the standard library and starts no work until New is called.
// Inspired by Kaleado's https://github.com/Kaleado/nqueue and
// https://github.com/Kaleado/nchat; independently implemented in Go.
package brokerclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/code/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/httpbody"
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
// Callbacks and shared queue limits belong to the ZenLoop Code Message Broker service configuration.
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

func resolveConnection(cfg Config) (Config, error) {
	invalid := func() (Config, error) {
		return Config{}, fmt.Errorf("%w: select an absolute Unix socket or HTTPS origin with a verified client TLS configuration", messaging.ErrInvalidArgument)
	}
	if cfg.SocketPath != "" {
		if !filepath.IsAbs(cfg.SocketPath) || cfg.Endpoint != "" || cfg.TLSConfig != nil {
			return invalid()
		}
		return cfg, nil
	}
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || endpoint.Opaque != "" || endpoint.String() != cfg.Endpoint {
		return invalid()
	}
	config := cfg.TLSConfig
	if config == nil || config.InsecureSkipVerify || len(config.Certificates) == 0 || config.GetClientCertificate != nil || config.VerifyConnection != nil || config.VerifyPeerCertificate != nil || config.ServerName != "" && config.ServerName != endpoint.Hostname() || config.MaxVersion != 0 && config.MaxVersion < tls.VersionTLS13 {
		return invalid()
	}
	snapshot := config.Clone()
	snapshot.NextProtos = slices.Clone(config.NextProtos)
	snapshot.CipherSuites = slices.Clone(config.CipherSuites)
	snapshot.CurvePreferences = slices.Clone(config.CurvePreferences)
	snapshot.EncryptedClientHelloConfigList = slices.Clone(config.EncryptedClientHelloConfigList)
	snapshot.MinVersion = max(config.MinVersion, tls.VersionTLS13)
	if config.RootCAs != nil {
		snapshot.RootCAs = config.RootCAs.Clone()
	}
	if config.ClientCAs != nil {
		snapshot.ClientCAs = config.ClientCAs.Clone()
	}
	snapshot.Certificates = make([]tls.Certificate, len(config.Certificates))
	for i, certificate := range config.Certificates {
		if len(certificate.Certificate) == 0 || certificate.PrivateKey == nil {
			return invalid()
		}
		copy := certificate
		copy.Certificate = make([][]byte, len(certificate.Certificate))
		for j, der := range certificate.Certificate {
			copy.Certificate[j] = slices.Clone(der)
		}
		copy.OCSPStaple = slices.Clone(certificate.OCSPStaple)
		copy.SignedCertificateTimestamps = make([][]byte, len(certificate.SignedCertificateTimestamps))
		for j, sct := range certificate.SignedCertificateTimestamps {
			copy.SignedCertificateTimestamps[j] = slices.Clone(sct)
		}
		copy.SupportedSignatureAlgorithms = slices.Clone(certificate.SupportedSignatureAlgorithms)
		copy.Leaf, err = x509.ParseCertificate(copy.Certificate[0])
		if err != nil {
			return invalid()
		}
		snapshot.Certificates[i] = copy
	}
	cfg.TLSConfig = snapshot
	return cfg, nil
}

func (c *Client) origin() string {
	if c.cfg.Endpoint != "" {
		return c.cfg.Endpoint
	}
	return "http://broker"
}

func (c *Client) post(ctx context.Context, path string, q brokerwire.Request) (brokerwire.Response, error) {
	var r brokerwire.Response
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
		return r, fmt.Errorf("broker HTTP status %d", resp.StatusCode)
	}
	data, err = httpbody.Read(resp.Body, c.frame, resp.ContentLength)
	if err != nil {
		return r, err
	}
	if int64(len(data)) > c.frame {
		return r, errors.New("broker response exceeds advertised limit")
	}
	err = json.Unmarshal(data, &r)
	if err == nil && r.Protocol != brokerwire.ProtocolVersion {
		err = fmt.Errorf("%w: incompatible ZenLoop Code Message Broker protocol", messaging.ErrUnsupported)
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
	req, err := http.NewRequestWithContext(c.ctx, http.MethodGet, c.origin()+brokerwire.EventsPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Zenloop-Client", c.client)
	req.Header.Set("X-Zenloop-Namespace", c.cfg.Namespace)
	req.Header.Set("Authorization", "Bearer "+c.secret)
	req.Header.Set("X-Zenloop-Protocol", strconv.Itoa(brokerwire.ProtocolVersion))
	resp, err := c.events.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("broker events HTTP %d", resp.StatusCode)
	}
	c.mu.Lock()
	c.body = resp.Body
	c.mu.Unlock()
	// Individual event lines are bounded independently of the lifetime of the stream.
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 256), 4096)
	first := true
	for scanner.Scan() {
		var n brokerwire.Notification
		if err := json.Unmarshal(scanner.Bytes(), &n); err != nil {
			return err
		}
		if n.Code == brokerwire.Expired {
			return ErrSessionExpired
		}
		if n.Code != "" {
			err := (brokerwire.Response{Code: n.Code}).Error()
			if errors.Is(err, messaging.ErrUnsupported) {
				c.fail(err)
			}
			return err
		}
		if first {
			if !n.Ready {
				return errors.New("broker notification stream missing Ready")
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
		r, err := c.post(ctx, brokerwire.HeartbeatPath, c.request("heartbeat"))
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
	response brokerwire.Response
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
func (c *Client) invoke(ctx context.Context, q brokerwire.Request, onResult func(brokerwire.Response, bool)) (brokerwire.Response, error) {
	if ctx == nil {
		return brokerwire.Response{}, messaging.ErrInvalidArgument
	}
	select {
	case <-ctx.Done():
		return brokerwire.Response{}, ctx.Err()
	case <-c.ctx.Done():
		return brokerwire.Response{}, c.cause()
	case <-c.gate:
	}
	c.mu.Lock()
	if err := c.cause(); err != nil {
		c.mu.Unlock()
		c.gate <- struct{}{}
		return brokerwire.Response{}, err
	}
	if c.seq == brokerwire.MaxSequence {
		c.mu.Unlock()
		c.gate <- struct{}{}
		c.fail(errors.New("broker sequence exhausted"))
		return brokerwire.Response{}, c.cause()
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
		if err != nil && (r.Code == "" || r.Code == brokerwire.Unavailable || r.Code == brokerwire.Expired || r.Code == brokerwire.Stale) {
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
		return brokerwire.Response{}, &OutcomeUnknownError{Operation: q.Kind, Sequence: q.Sequence, Err: ctx.Err()}
	case <-c.ctx.Done():
		return brokerwire.Response{}, &OutcomeUnknownError{Operation: q.Kind, Sequence: q.Sequence, Err: c.cause()}
	}
}

// exchange can reconcile a canceled submitted operation without executing one
// that never committed. The server records its canceled result at the same sequence.
func (c *Client) exchange(caller context.Context, q brokerwire.Request) (brokerwire.Response, error) {
	ctx, stop := context.WithTimeout(c.ctx, c.cfg.RecoveryTimeout)
	defer stop()
	for {
		if err := c.waitOnline(ctx); err != nil {
			c.fail(err)
			return brokerwire.Response{}, c.cause()
		}
		attempt, finish := context.WithTimeout(ctx, 5*time.Second)
		var stopCaller func() bool
		if caller.Err() != nil {
			q.ResolveOnly = true
		} else if !q.ResolveOnly {
			stopCaller = context.AfterFunc(caller, finish)
		}
		r, err := c.post(attempt, brokerwire.OperationPath, q)
		if stopCaller != nil {
			stopCaller()
		}
		finish()
		if err == nil && r.Code != brokerwire.Unavailable {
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
