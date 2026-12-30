package toolworker

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/toolworker/internal/wire"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Client owns a connection and a worker session. Tools may be invoked concurrently.
// Close must be called when its last agent finishes; sharing tools shares the same
// worker workspace and session. A Client must not be copied.
type Client struct {
	maxPayloadBytes int
	scopedTools     []string
	nestedTools     []string
	tracing         *tracing.Provider
	conn            *grpc.ClientConn
	rpc             wire.ToolWorkerClient
	session         string
	tools           []tool.Tool
	ctx             context.Context
	cancel          context.CancelFunc
	closeOnce       sync.Once
	done            chan struct{}
	closeErr        error
}

// Dial authenticates the worker, checks the supplied tools' contracts, and opens
// its single session. It never executes supplied local implementations. ctx bounds
// startup only; Client.Close owns the subsequent session lifetime. A failed open
// with a lost response may leave a session allocated; restarting the worker reclaims it.
func Dial(ctx context.Context, config ClientConfig) (*Client, error) {
	limit, limitErr := payloadLimit(config.MaxPayloadBytes)
	if limitErr != nil {
		return nil, limitErr
	}
	ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs(maxPayloadHeader, strconv.Itoa(limit)))
	if config.Endpoint == "" {
		return nil, fmt.Errorf("worker endpoint required")
	}
	if config.TLS == nil || config.TLS.InsecureSkipVerify || config.TLS.RootCAs == nil || (len(config.TLS.Certificates) == 0 && config.TLS.GetClientCertificate == nil) {
		return nil, fmt.Errorf("verifying mutual TLS and a client certificate required")
	}
	originals, err := tool.NewRegistry(config.Tools)
	if err != nil {
		return nil, err
	}
	if len(originals.Names()) == 0 {
		return nil, fmt.Errorf("at least one worker tool required")
	}
	contracts := make([]*wire.Contract, 0, len(config.Tools))
	for _, name := range originals.Names() {
		t, _ := originals.Lookup(name)
		base := tool.BusinessTool(t)
		hash, e := fingerprint(base)
		if e != nil {
			return nil, e
		}
		contracts = append(contracts, &wire.Contract{Name: name, Fingerprint: hash})
	}
	tc := config.TLS.Clone()
	if tc.MinVersion < tls.VersionTLS13 {
		tc.MinVersion = tls.VersionTLS13
	}
	options := []grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(tc)), grpc.WithDisableRetry(), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(frameLimit(limit)), grpc.MaxCallSendMsgSize(frameLimit(limit)))}
	if config.DialContext != nil {
		options = append(options, grpc.WithContextDialer(config.DialContext))
	}
	conn, err := grpc.NewClient(config.Endpoint, options...)
	if err != nil {
		return nil, err
	}
	ready, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{}, grpc.WaitForReady(true))
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("worker readiness: %w", err)
	}
	if ready.Status != healthpb.HealthCheckResponse_SERVING {
		_ = conn.Close()
		return nil, fmt.Errorf("worker is not serving")
	}
	rpc := wire.NewToolWorkerClient(conn)
	var headers metadata.MD
	opened, err := rpc.OpenSession(ctx, &wire.OpenSessionRequest{Protocol: protocolVersion, Tools: contracts}, grpc.Header(&headers))
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("open worker session (a lost response may require worker restart): %w", err)
	}
	if opened.SessionId == "" {
		_ = conn.Close()
		return nil, fmt.Errorf("worker returned empty session ID")
	}
	values := headers.Get(maxPayloadHeader)
	if len(values) != 1 {
		_ = conn.Close()
		return nil, fmt.Errorf("worker did not negotiate payload limit")
	}
	negotiated, e := strconv.Atoi(values[0])
	if e != nil || negotiated < 1 || negotiated > limit {
		_ = conn.Close()
		return nil, fmt.Errorf("invalid negotiated worker limit")
	}
	limit = negotiated
	lifetime, cancel := context.WithCancel(context.Background())
	c := &Client{scopedTools: slices.Clone(config.ScopedTools), nestedTools: slices.Clone(config.NestedTools), maxPayloadBytes: limit, tracing: config.Tracing, conn: conn, rpc: rpc, session: opened.SessionId, ctx: lifetime, cancel: cancel, done: make(chan struct{})}
	for _, name := range originals.Names() {
		original, _ := originals.Lookup(name)
		proxy := remoteTool{client: c, name: name, definition: tool.BusinessTool(original).Definition()}
		bound, e := tool.Rebind(original, proxy)
		if e != nil {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = c.Close(cleanup)
			stop()
			return nil, e
		}
		c.tools = append(c.tools, bound)
	}
	return c, nil
}

// Tools returns an owned slice of immutable remote bindings. Descriptions and host
// scheduling are preserved; only implementation arguments are sent to the worker.
func (c *Client) Tools() []tool.Tool { return slices.Clone(c.tools) }

// Execution inspects retained state. Lost sessions and unknown execution IDs do
// not establish that an operation never happened. Results are not replayed.
func (c *Client) Execution(ctx context.Context, id string) (ExecutionStatus, error) {
	ctx = metadata.NewOutgoingContext(ctx, nil)
	response, err := c.rpc.GetExecution(ctx, &wire.GetExecutionRequest{SessionId: c.session, ExecutionId: id})
	if err != nil {
		return ExecutionStatus{}, err
	}
	return ExecutionStatus{State: response.State}, nil
}

// Close begins cancellation and cleanup exactly once. ctx bounds only the wait;
// cleanup remains owned with a ten-second RPC deadline after a wait timeout.
// The worker retains ownership of canceled handlers until they have returned.
func (c *Client) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		c.cancel()
		go func() {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer stop()
			_, err := c.rpc.CloseSession(metadata.NewOutgoingContext(cleanup, nil), &wire.CloseSessionRequest{SessionId: c.session})
			connectionErr := c.conn.Close()
			if err != nil {
				c.closeErr = err
			} else {
				c.closeErr = connectionErr
			}
			close(c.done)
		}()
	})
	select {
	case <-c.done:
		return c.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

type remoteTool struct {
	client     *Client
	name       string
	definition tool.Definition
}

func (t remoteTool) Definition() tool.Definition { return t.definition }
func (t remoteTool) Execute(c tool.Context, args json.RawMessage) (tool.Result, error) {
	if len(args) > t.client.maxPayloadBytes {
		return tool.Result{}, fmt.Errorf("worker arguments exceed payload limit")
	}
	if err := t.client.ctx.Err(); err != nil {
		return tool.Result{}, fmt.Errorf("worker client closed: %w", err)
	}
	ctx, cancel := context.WithCancel(c.Context)
	defer cancel()
	stop := context.AfterFunc(t.client.ctx, cancel)
	defer stop()
	id := rand.Text()
	ctx, span := t.client.tracing.StartSpan(ctx, tracing.Operation{Name: "worker.Execute", Kind: tracing.KindWorkerRPC, Attributes: map[string]string{"execution_id": id, "tool": t.name}})
	outcome := tracing.OutcomeError
	resultAttributes := map[string]string{}
	defer func() {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			outcome = tracing.OutcomeTimeout
		} else if errors.Is(ctx.Err(), context.Canceled) {
			outcome = tracing.OutcomeCanceled
		}
		span.End(tracing.Result{Outcome: outcome, Attributes: resultAttributes})
	}()
	outgoing := metadata.NewOutgoingContext(ctx, nil)
	if slices.Contains(t.client.scopedTools, t.name) {
		scope, err := encodeFileScope(c)
		if err != nil {
			return tool.Result{}, err
		}
		outgoing = metadata.AppendToOutgoingContext(outgoing, fileScopeHeader, scope)
	}
	for _, name := range t.client.nestedTools {
		if c.AllowTool != nil && c.AllowTool(name) {
			outgoing = metadata.AppendToOutgoingContext(outgoing, nestedToolHeader, name)
		}
	}
	if parent := tracing.Traceparent(ctx); parent != "" {
		outgoing = metadata.AppendToOutgoingContext(outgoing, "traceparent", parent)
	}
	response, err := t.client.rpc.Execute(outgoing, &wire.ExecuteRequest{SessionId: t.client.session, ExecutionId: id, Tool: t.name, Arguments: args})
	if err != nil {
		code := status.Code(err)
		if code == codes.DeadlineExceeded {
			outcome = tracing.OutcomeTimeout
		} else if code == codes.Canceled {
			outcome = tracing.OutcomeCanceled
		}
		unknown := code != codes.InvalidArgument && code != codes.PermissionDenied && code != codes.NotFound && code != codes.FailedPrecondition
		resultAttributes["outcome_unknown"] = fmt.Sprint(unknown)
		return tool.Result{}, &InvocationError{ExecutionID: id, OutcomeUnknown: unknown, Err: err}
	}
	if len(response.Data) > t.client.maxPayloadBytes+64 {
		return tool.Result{}, &InvocationError{ExecutionID: id, OutcomeUnknown: true, Err: fmt.Errorf("worker result exceeds payload limit")}
	}
	var result tool.Result
	if err := json.Unmarshal(response.Data, &result); err != nil {
		return tool.Result{}, fmt.Errorf("invalid worker result: %w", err)
	}
	contentBytes := 0
	if result.Content != nil {
		b, e := json.Marshal(result.Content)
		if e != nil {
			return tool.Result{}, fmt.Errorf("invalid worker content: %w", e)
		}
		contentBytes = len(b)
	}
	if len(result.Data)+contentBytes > t.client.maxPayloadBytes {
		return tool.Result{}, fmt.Errorf("worker result exceeds payload limit")
	}
	if response.ToolError != nil {
		return result, &ToolError{Message: response.GetToolError()}
	}
	outcome = tracing.OutcomeSuccess
	return result, nil
}
