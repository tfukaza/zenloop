//go:build zenloop_mcp || zenloop_all

package main

import (
	"context"
	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/mcp"
	"path/filepath"
)

func init() {
	connectMCP = func(ctx context.Context, cfg code.MCPConfig, dir string) (code.MCPCatalog, func() error, error) {
		servers := map[string]mcp.ServerConfig{}
		for name, s := range cfg.Servers {
			cwd := s.Cwd
			if cwd == "" {
				cwd = dir
			} else if !filepath.IsAbs(cwd) {
				cwd = filepath.Join(dir, cwd)
			}
			servers[name] = mcp.ServerConfig{InheritEnvironment: true, Command: s.Command, Args: s.Args, Env: s.Env, Cwd: cwd, URL: s.URL, Headers: s.Headers, Description: s.Description}
		}
		client, err := mcp.Connect(ctx, servers)
		if err != nil {
			return nil, nil, err
		}
		return client, client.Close, nil
	}
}
