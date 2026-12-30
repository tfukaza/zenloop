// Package toolworker executes ordinary tools in an authenticated remote worker.
// A client owns one logical session. Tools and dependencies are constructed in
// each process; only contracts, arguments, and results cross the connection.
package toolworker

import (
	"context"
	"crypto/tls"
	"net"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// ClientConfig selects the endpoint, authenticated identity, and tools to expose.
// TLS must verify the server and present a client certificate. Callbacks, private
// keys, and tool captures remain application-owned and must not be mutated in use.
type ClientConfig struct {
	// MaxPayloadBytes bounds arguments and serialized result content; zero selects 1 MiB.
	MaxPayloadBytes int
	Tracing         *tracing.Provider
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

// ServerConfig supplies worker-local dependencies and authorized client URI SANs.
// Workspace is a worker path, never a path supplied by a remote caller. Tools must
// honor cancellation; their callback captures and TLS keys remain caller-owned.
type ServerConfig struct {
	Tracing        *tracing.Provider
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
