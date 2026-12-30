package anthropic

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

const mcpBeta = "mcp-client-2025-11-20"

type mcpServer struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	URL   string `json:"url"`
	Token string `json:"authorization_token,omitempty"`
}

type mcpToolConfig struct {
	Enabled  bool `json:"enabled"`
	Deferred bool `json:"defer_loading,omitempty"`
}

func (m *Model) validateProviderMCP(servers []model.ProviderMCP) error {
	for _, server := range servers {
		if err := m.validateMCPServer(server); err != nil {
			return err
		}
	}
	return nil
}

func (m *Model) validateMCPServer(server model.ProviderMCP) error {
	if server.AllowedTools != nil && len(server.AllowedTools) == 0 {
		return nil
	}
	if !m.direct {
		return fmt.Errorf("anthropic: provider MCP requires direct Messages access")
	}
	if err := server.Validate(); err != nil {
		return err
	}
	if server.Deferred && !m.hostedDiscovery {
		return fmt.Errorf("anthropic: deferred MCP server %q requires provider tool discovery", server.Name)
	}
	return nil
}

func (m *Model) addProviderMCP(ctx context.Context, servers model.List[model.ProviderMCP], fields map[string]any, client *wire.HTTP) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, server := range servers.All() {
		if err := m.validateMCPServer(server); err != nil {
			return err
		}
	}
	var connections []mcpServer
	tools, _ := fields["tools"].([]functionTool)
	for _, server := range servers.All() {
		if server.AllowedTools != nil && len(server.AllowedTools) == 0 {
			continue
		}
		connection := mcpServer{Type: "url", Name: server.Name, URL: server.URL}
		if server.Token != nil {
			token, err := server.Token(ctx)
			if err != nil || strings.TrimSpace(token) == "" {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("anthropic: could not resolve MCP credential for %q", server.Name)
			}
			connection.Token = token
		}
		toolset := functionTool{Type: "mcp_toolset", MCPServerName: server.Name,
			DefaultConfig: &mcpToolConfig{Enabled: server.AllowedTools == nil, Deferred: server.Deferred}}
		if len(server.AllowedTools) > 0 {
			toolset.Configs = make(map[string]mcpToolConfig, len(server.AllowedTools))
			for _, name := range server.AllowedTools {
				toolset.Configs[name] = mcpToolConfig{Enabled: true, Deferred: server.Deferred}
			}
		}
		connections = append(connections, connection)
		tools = append(tools, toolset)
	}
	if len(connections) > 0 {
		fields["mcp_servers"], fields["tools"] = connections, tools
		client.Headers = maps.Clone(client.Headers)
		betas := strings.Split(client.Headers.Get("Anthropic-Beta"), ",")
		if !slices.Contains(betas, mcpBeta) {
			if len(betas) == 1 && betas[0] == "" {
				betas = nil
			}
			client.Headers.Set("Anthropic-Beta", strings.Join(append(betas, mcpBeta), ","))
		}
	}
	return nil
}
