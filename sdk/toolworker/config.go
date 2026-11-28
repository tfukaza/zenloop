// Package toolworker executes ordinary tools in an authenticated remote worker.
// A client owns one logical session. Tools and dependencies are constructed in
// each process; only contracts, arguments, and results cross the connection.
package toolworker

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"log/slog"
	"net"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool"
)

const protocolVersion = 3
const maxPayloadBytes = 1 << 20
const transportBytes = 4 << 20

// ClientConfig selects the endpoint, authenticated identity, and tools to expose.
// TLS must verify the server and present a client certificate. Callbacks, private
// keys, and tool captures remain application-owned and must not be mutated in use.
type ClientConfig struct {
	// MaxPayloadBytes bounds arguments and serialized result content; zero selects 1 MiB.
	MaxPayloadBytes int
	Tracing         *tracing.Provider
	Logger          *slog.Logger
	Endpoint        string
	// DialContext optionally supplies the stream beneath mutual TLS.
	DialContext func(context.Context, string) (net.Conn, error)
	TLS         *tls.Config
	Tools       []tool.Tool
	// NestedTools limits the names an invocation may pass to a worker-local bridge.
	NestedTools []string
	// ScopedTools require a host-supplied filesystem view on every invocation.
	ScopedTools []string
}

// Limits bounds worker resource use. Zero fields select four concurrent calls,
// 4096 accepted executions per session, and two minutes per execution.
type Limits struct {
	MaxPayloadBytes         int
	MaxConcurrentExecutions int
	MaxExecutions           int
	ExecutionTimeout        time.Duration
}

func (l Limits) resolve() (Limits, error) {
	var err error
	l.MaxPayloadBytes, err = payloadLimit(l.MaxPayloadBytes)
	if err != nil {
		return l, err
	}
	if l.MaxConcurrentExecutions == 0 {
		l.MaxConcurrentExecutions = 4
	}
	if l.MaxExecutions == 0 {
		l.MaxExecutions = 4096
	}
	if l.ExecutionTimeout == 0 {
		l.ExecutionTimeout = 2 * time.Minute
	}
	if l.MaxConcurrentExecutions < 1 || l.MaxExecutions < 1 || l.ExecutionTimeout < 0 {
		return l, fmt.Errorf("worker limits must be positive")
	}
	return l, nil
}

// ServerConfig supplies worker-local dependencies and authorized client URI SANs.
// Workspace is a worker path, never a path supplied by a remote caller. Tools must
// honor cancellation; their callback captures and TLS keys remain caller-owned.
type ServerConfig struct {
	Tracing        *tracing.Provider
	Logger         *slog.Logger
	TLS            *tls.Config
	AllowedClients []string
	Workspace      string
	Tools          []tool.Tool
	Limits         Limits
	// NestedTools identifies bridge tools whose grants can be sent by the client.
	NestedTools []string
	// ScopedTools require a host-supplied filesystem view on every invocation.
	ScopedTools []string
	// PrepareFileScope binds the worker-local resource catalog after scope validation.
	PrepareFileScope func(tool.Context, FileScope) (tool.Context, error)
}

// ToolError is an error returned by a worker tool, possibly with partial data.
type ToolError struct{ Message string }

func (e *ToolError) Error() string { return e.Message }

// InvocationError identifies an execution whose RPC failed. OutcomeUnknown means
// the tool may have executed; callers must inspect state rather than replay it.
type InvocationError struct {
	ExecutionID    string
	OutcomeUnknown bool
	Err            error
}

func (e *InvocationError) Error() string {
	return fmt.Sprintf("worker execution %s: %v", e.ExecutionID, e.Err)
}
func (e *InvocationError) Unwrap() error { return e.Err }

// ExecutionStatus is retained until the session closes. Unknown IDs and lost
// sessions return errors, which do not prove an execution never occurred. A failed
// execution may already have produced side effects before returning an error.
type ExecutionStatus struct{ State string }

func executionBase(t tool.Tool) tool.Tool {
	if b, ok := t.(interface{ ExecutionBase() tool.Tool }); ok {
		return b.ExecutionBase()
	}
	return t
}
func fingerprint(t tool.Tool) ([]byte, error) {
	d := t.Definition()
	foreground := false
	if p, ok := t.(interface{ RequiresForeground() bool }); ok {
		foreground = p.RequiresForeground()
	}
	data, err := json.Marshal(struct {
		Name       string
		Parameters map[string]any
		Output     map[string]any
		Foreground bool
	}{d.Name, d.Parameters, d.OutputSchema, foreground})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}

func payloadLimit(n int) (int, error) {
	if n == 0 {
		n = maxPayloadBytes
	}
	if n < 1 || n > (1<<31)-1-(64<<10) {
		return 0, fmt.Errorf("invalid worker payload limit")
	}
	return n, nil
}
func frameLimit(n int) int { return max(transportBytes, n+(64<<10)) }
