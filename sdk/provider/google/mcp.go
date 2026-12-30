package google

import (
	"context"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
)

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
		return fmt.Errorf("google: provider MCP requires direct Interactions access")
	}
	if err := server.Validate(); err != nil {
		return err
	}
	if strings.Contains(server.Name, "-") {
		return fmt.Errorf("google: provider MCP server names cannot contain hyphens: %q", server.Name)
	}
	if server.Deferred && m.toolRetrieval != "server" {
		return fmt.Errorf("google: deferred MCP server %q requires provider tool discovery", server.Name)
	}
	return nil
}

func (m *Model) addProviderMCP(ctx context.Context, servers model.List[model.ProviderMCP], fields map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, server := range servers.All() {
		if err := m.validateMCPServer(server); err != nil {
			return err
		}
	}
	tools, _ := fields["tools"].([]functionTool)
	for _, server := range servers.All() {
		if server.AllowedTools != nil && len(server.AllowedTools) == 0 {
			continue
		}
		entry := functionTool{Type: "mcp_server", Name: server.Name, URL: server.URL, Deferred: server.Deferred,
			AllowedTools: server.AllowedTools}
		if server.Token != nil {
			token, err := server.Token(ctx)
			if err != nil || strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n") {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("google: could not resolve MCP credential for %q", server.Name)
			}
			entry.Headers = map[string]string{"Authorization": "Bearer " + token}
		}
		tools = append(tools, entry)
	}
	if len(tools) > 0 {
		fields["tools"] = tools
	}
	return nil
}
