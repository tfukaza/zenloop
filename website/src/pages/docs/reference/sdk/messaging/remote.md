---
layout: ../../../../../layouts/Docs.astro
title: "sdk/messaging/remote API"
---

# sdk/messaging/remote API


Import `github.com/tfukaza/zenloop/sdk/messaging/remote`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/messaging/remote)

```go
package remote // import "github.com/tfukaza/zenloop/sdk/messaging/remote"

Package remote implements optional inbox and channel messaging through
Zenloop Garden. It uses only the standard library and starts no work until
New is called. Inspired by Kaleado's https://github.com/Kaleado/nqueue and
https://github.com/Kaleado/nchat; independently implemented in Go.

VARIABLES

var ErrSessionExpired = errors.New("garden client lease expired")
    ErrSessionExpired means the service discarded this client's expired lease.
    Terminal client errors also match messaging.ErrClosed.


TYPES

type Client struct {
	// Has unexported fields.
}
    Client implements messaging.Broker. Its registration credentials are
    ephemeral: service restarts recover, but restoration of a crashed client is
    unsupported. Callbacks and shared queue limits belong to the Zenloop Garden
    service configuration.

func New(backendCtx context.Context, cfg Config) (*Client, error)
    New connects explicitly and waits until notifications are subscribed. It
    never launches a service, follows redirects, or retries an uncertain Open.

func (c *Client) Close(waitCtx context.Context) error
    Close cancels and joins this client's work and releases its registrations.
    It never closes the shared service. waitCtx bounds waiting only; Close can
    be joined again. A lost teardown connection is reclaimed by server lease
    expiry.

func (c *Client) DeleteQueue(ctx context.Context, id messaging.QueueID, opts messaging.DeleteOptions) error
    DeleteQueue administers a channel using trusted host access.
    Agent.DeleteQueue instead uses the service's configured agent authorization
    policy.

func (c *Client) Queues(ctx context.Context) ([]messaging.QueueInfo, error)
    Queues lists named channels using trusted host access, without agent policy.

func (c *Client) Register(ctx context.Context, id string) (messaging.Agent, error)
    Register creates an identity shared across all clients of the service
    namespace.

func (c *Client) ReserveIDs(ctx context.Context, count int) ([]string, error)
    ReserveIDs reserves raw identities durably through the shared Garden
    authority.

func (c *Client) Unregister(ctx context.Context, id string) error
    Unregister invalidates a registration after server confirmation. The service
    rejects removal of inboxes with active consumers, including empty waiters.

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
    Config selects a private Unix socket or an authenticated HTTPS service.
    Zero RecoveryTimeout selects 30 seconds. Share one Client per process. Each
    owns at most two HTTP control connections and one notification connection,
    independent of the number of agents.

type OutcomeUnknownError struct {
	Operation string
	Sequence  uint64
	Err       error
}
    OutcomeUnknownError means a submitted operation's result was not established
    before its caller stopped waiting. Reconciliation continues within the
    client's recovery budget. Do not publish a replacement on the assumption
    nothing happened.

func (e *OutcomeUnknownError) Error() string

func (e *OutcomeUnknownError) Unwrap() error
```
