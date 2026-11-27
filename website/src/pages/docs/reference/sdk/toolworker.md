---
layout: ../../../../layouts/Docs.astro
title: "sdk/toolworker API"
---

# sdk/toolworker API


Import `github.com/tfukaza/zenloop/sdk/toolworker`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/toolworker)

```go
package toolworker // import "github.com/tfukaza/zenloop/sdk/toolworker"

Package toolworker executes ordinary tools in an authenticated remote worker.
A client owns one logical session. Tools and dependencies are constructed in
each process; only contracts, arguments, and results cross the connection.

TYPES

type Client struct {
	// Has unexported fields.
}
    Client owns a connection and a worker session. Tools may be invoked
    concurrently. Close must be called when its last agent finishes; sharing
    tools shares the same worker workspace and session. A Client must not be
    copied.

func Dial(ctx context.Context, config ClientConfig) (*Client, error)
    Dial authenticates the worker, checks the supplied tools' contracts, and
    opens its single session. It never executes supplied local implementations.
    ctx bounds startup only; Client.Close owns the subsequent session lifetime.
    A failed open with a lost response may leave a session allocated; restarting
    the worker reclaims it.

func (c *Client) Close(ctx context.Context) error
    Close begins cancellation and cleanup exactly once. ctx bounds only the
    wait; cleanup remains owned with a ten-second RPC deadline after a wait
    timeout. The worker retains ownership of canceled handlers until they have
    returned.

func (c *Client) Execution(ctx context.Context, id string) (ExecutionStatus, error)
    Execution inspects retained state. Lost sessions and unknown execution IDs
    do not establish that an operation never happened. Results are not replayed.

func (c *Client) Tools() []tool.Tool
    Tools returns an owned slice of immutable remote bindings. Descriptions and
    host scheduling are preserved; only implementation arguments are sent to the
    worker.

type ClientConfig struct {
	// MaxPayloadBytes bounds arguments and serialized result content; zero selects 1 MiB.
	MaxPayloadBytes int
	Tracing         *tracing.Provider
	Logger          *slog.Logger
	Endpoint        string
	TLS             *tls.Config
	Tools           []tool.Tool
}
    ClientConfig selects the endpoint, authenticated identity, and tools to
    expose. TLS must verify the server and present a client certificate.
    Callbacks, private keys, and tool captures remain application-owned and must
    not be mutated in use.

type ExecutionStatus struct{ State string }
    ExecutionStatus is retained until the session closes. Unknown IDs and lost
    sessions return errors, which do not prove an execution never occurred.
    A failed execution may already have produced side effects before returning
    an error.

type InvocationError struct {
	ExecutionID    string
	OutcomeUnknown bool
	Err            error
}
    InvocationError identifies an execution whose RPC failed. OutcomeUnknown
    means the tool may have executed; callers must inspect state rather than
    replay it.

func (e *InvocationError) Error() string

func (e *InvocationError) Unwrap() error

type Limits struct {
	MaxPayloadBytes         int
	MaxConcurrentExecutions int
	MaxExecutions           int
	ExecutionTimeout        time.Duration
}
    Limits bounds worker resource use. Zero fields select four concurrent calls,
    4096 accepted executions per session, and two minutes per execution.

type Server struct {
	// Has unexported fields.
}
    Server serves one active worker session at a time. It must not be copied.
    Workspace files survive session closure. Sessions are not tenant boundaries.

func NewServer(c ServerConfig) (*Server, error)
    NewServer validates and snapshots definitions without opening a listener.

func (s *Server) Serve(ctx context.Context, l net.Listener) error
    Serve owns the listener until shutdown. Canceling ctx cancels active
    tools and joins handlers, which must cooperate with cancellation, before
    returning.

type ServerConfig struct {
	Tracing        *tracing.Provider
	Logger         *slog.Logger
	TLS            *tls.Config
	AllowedClients []string
	Workspace      string
	Tools          []tool.Tool
	Limits         Limits
}
    ServerConfig supplies worker-local dependencies and authorized client URI
    SANs. Workspace is a worker path, never a path supplied by a remote caller.
    Tools must honor cancellation; their callback captures and TLS keys remain
    caller-owned.

type ToolError struct{ Message string }
    ToolError is an error returned by a worker tool, possibly with partial data.

func (e *ToolError) Error() string
```
