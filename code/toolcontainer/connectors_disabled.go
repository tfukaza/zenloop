//go:build !zenloop_mcp && !zenloop_all

package toolcontainer

import (
	"context"

	"github.com/tfukaza/zenloop/code"
)

const gatewayConnectorsEnabled = false

func dialConnector(context.Context, string, code.MCPServerConfig) (code.MCPCatalog, func() error, error) {
	return nil, nil, errGatewayConnectorBuild
}
