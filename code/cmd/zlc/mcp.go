package main

import (
	"context"
	"fmt"
	"time"

	"github.com/tfukaza/zenloop/code"
)

var connectMCP func(context.Context, code.MCPConfig, string) (code.MCPCatalog, func() error, error)

func openMCP(ctx context.Context, cfg code.MCPConfig, dir string) (code.MCPCatalog, func() error, error) {
	if len(cfg.Servers) == 0 {
		return nil, func() error { return nil }, nil
	}
	if connectMCP == nil {
		return nil, nil, fmt.Errorf("MCP support is not compiled in; build with -tags zenloop_mcp or zenloop_all")
	}
	connectContext, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return connectMCP(connectContext, cfg, dir)
}
