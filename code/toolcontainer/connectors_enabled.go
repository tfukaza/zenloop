//go:build zenloop_mcp || zenloop_all

package toolcontainer

import (
	"context"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/mcp"
)

const gatewayConnectorsEnabled = true

func dialConnector(ctx context.Context, name string, server code.MCPServerConfig) (code.MCPCatalog, func() error, error) {
	client, err := mcp.Connect(ctx, map[string]mcp.ServerConfig{
		name: {Command: server.Command, Args: server.Args, Env: server.Env, Description: server.Description},
	})
	if err != nil {
		return nil, nil, err
	}
	return client, client.Close, nil
}
