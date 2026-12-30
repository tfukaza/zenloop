// Command worker serves file and shell tools in its own execution environment.
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/tfukaza/zenloop/sdk/examples/toolworker/internal/identity"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/toolworker"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	tlsConfig, err := identity.Server("/run/secrets")
	if err != nil {
		return err
	}
	server, err := toolworker.NewServer(toolworker.ServerConfig{TLS: tlsConfig, AllowedClients: []string{"spiffe://zenloop.local/app"}, Workspace: "/workspace", Tools: []tool.Tool{filetools.ReadFile{}, filetools.WriteFile{}, shell.Shell{}}})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", ":8443")
	if err != nil {
		return err
	}
	defer listener.Close()
	return server.Serve(ctx, listener)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
