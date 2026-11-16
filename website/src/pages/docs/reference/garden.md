---
layout: ../../../layouts/Docs.astro
title: "garden API"
---

# garden API


Import `github.com/tfukaza/zenloop/garden`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/garden)

```go
package garden // import "github.com/tfukaza/zenloop/garden"

Package garden implements the optional Unix-socket or authenticated TLS
messaging service. Inspired by Kaleado's https://github.com/Kaleado/nqueue and
https://github.com/Kaleado/nchat; independently implemented in Go.

TYPES

type Config struct {
	// SocketPath selects the private same-user Unix transport.
	SocketPath string
	// ListenAddress selects the authenticated TLS transport instead of SocketPath.
	ListenAddress string
	// TLSConfig supplies static Certificates and ClientCAs. Keys must remain immutable.
	TLSConfig *tls.Config
	// AllowedClientIdentities lists exact URI SAN identities admitted over TLS.
	AllowedClientIdentities []string
	Namespace               string
	DataDir                 string
	ValkeyBinary            string
	Messaging               messaging.Config
	MaxClients              int
	// MaxPendingChannelOperations bounds durable unsubscribe/delete wait state.
	MaxPendingChannelOperations int
	// HeartbeatInterval defaults to five seconds and LeaseDuration to sixty.
	// Expiry fences the client and discards its registrations and pending inboxes.
	HeartbeatInterval time.Duration
	LeaseDuration     time.Duration
	// MaxReadMessages and MaxReadBytes bound server batches. Smaller caller budgets
	// still apply. Zero defaults to 64 and max(256 KiB, MaxMessageBytes).
	MaxReadMessages int
	MaxReadBytes    int
}
    Config is snapshotted at Start. Callback captures remain application-owned.
    The service owns one namespace and private Valkey instance. Queue policy
    runs here; remote consumption handlers run in the calling Zenloop process.

type Server struct {
	// Has unexported fields.
}
    Server owns the service listener and private Valkey instance. Restart with
    the same configuration and DataDir to resume live clients; this does not
    restore a crashed Zenloop process or transact with external conversation
    storage.

func Start(ctx context.Context, cfg Config) (*Server, error)
    Start explicitly enables a single messaging service. It starts or adopts its
    verified private Valkey, loads durable state, and returns once listening.
    It refuses incompatible persisted configuration and concurrent data writers.

func (s *Server) Addr() net.Addr
    Addr returns the bound service address.

func (s *Server) Close(ctx context.Context) error
    Close permanently stops admission. Its context bounds only joining;
    subsequent calls may join cleanup after a timeout. Durable queue state is
    preserved.

func (s *Server) Done() <-chan struct{}
    Done closes after service shutdown and owned-process cleanup finish.
```
