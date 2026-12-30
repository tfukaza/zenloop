//go:build zenloop_mcp || zenloop_all

package main

import (
	"context"
	"net/http"
	"path/filepath"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/mcp"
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
			configured := mcp.ServerConfig{InheritEnvironment: true, Command: s.Command, Args: s.Args, Env: s.Env, Cwd: cwd, URL: s.URL, Headers: s.Headers, Description: s.Description}
			source, account, err := s.CredentialBinding(name)
			if err != nil {
				return nil, nil, err
			}
			if !source.IsZero() {
				configured.Authenticate = func(ctx context.Context, request *http.Request) error {
					token, err := source.Resolve(ctx, account)
					if err != nil {
						return err
					}
					request.Header.Set("Authorization", "Bearer "+token)
					return nil
				}
			}
			servers[name] = configured
		}
		client, err := mcp.Connect(ctx, servers)
		if err != nil {
			return nil, nil, err
		}
		return client, client.Close, nil
	}
}
