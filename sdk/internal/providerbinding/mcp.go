// Package providerbinding validates provider-connected tools.
package providerbinding

import (
	"fmt"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
)

func MCPToolKey(server, name string) string { return "mcp/" + server + "/" + name }

func FilterMCP(servers []model.ProviderMCP, selected map[string]bool, policies ...capability.Rules) ([]model.ProviderMCP, error) {
	var effective []model.ProviderMCP
	seen := make(map[string]bool)
	for _, server := range model.CloneProviderMCP(servers) {
		if err := server.Validate(); err != nil {
			return nil, err
		}
		if seen[server.Name] || strings.Contains(server.Name, "/") {
			return nil, fmt.Errorf("invalid or duplicate provider MCP server %q", server.Name)
		}
		seen[server.Name] = true
		if server.AllowedTools == nil {
			for _, rules := range policies {
				if rules.Allow != nil || len(rules.Deny) != 0 {
					return nil, fmt.Errorf("provider MCP %q requires named tools under tool policy", server.Name)
				}
			}
		} else {
			names := make(map[string]bool)

			for _, name := range server.AllowedTools {
				if strings.TrimSpace(name) == "" || name == "*" || names[name] {
					return nil, fmt.Errorf("invalid or duplicate MCP tool %q on %q", name, server.Name)
				}
				names[name] = true
			}
			server.AllowedTools = slices.DeleteFunc(server.AllowedTools, func(name string) bool {
				return !selected[MCPToolKey(server.Name, name)]
			})
			if len(server.AllowedTools) == 0 {
				continue
			}
		}
		effective = append(effective, server)
	}
	return effective, nil
}

func ValidateMCP(m model.Model, servers []model.ProviderMCP) error {
	if len(servers) == 0 {
		return nil
	}
	hook := model.ToolHooksOf(m).ValidateProviderMCP
	if hook == nil {
		return fmt.Errorf("selected model does not support provider-connected MCP")
	}
	for _, server := range servers {
		if server.Deferred && !model.HostedDeferredSearch(m) {
			return fmt.Errorf("deferred provider MCP %q requires provider discovery", server.Name)
		}
	}
	return hook(model.CloneProviderMCP(servers))
}
