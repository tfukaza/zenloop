package sdk

import (
	"fmt"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
)

func providerMCPToolKey(server, name string) string { return "mcp/" + server + "/" + name }

func filterProviderMCP(servers []model.ProviderMCP, selected map[string]bool, policies ...capability.Rules) ([]model.ProviderMCP, error) {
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
				return !selected[providerMCPToolKey(server.Name, name)]
			})
			if len(server.AllowedTools) == 0 {
				continue
			}
		}
		effective = append(effective, server)
	}
	return effective, nil
}

func validateProviderMCP(m model.Model, servers []model.ProviderMCP) error {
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

func validateProviderMCPUpdate(base, next *preparedDefinition) error {
	if len(base.catalogProviderMCP) == 0 {
		return nil
	}
	if base.providerMCPModelBinding() != next.providerMCPModelBinding() ||
		runtimeFingerprint(base.providerMCP) != runtimeFingerprint(next.providerMCP) {
		return fmt.Errorf("provider MCP assignments, permissions and model are fixed for the session")
	}
	return validateProviderMCP(next.parameters.Model, next.providerMCP)
}

type providerMCPModelBinding struct {
	Identity     model.Identity
	Loading      model.ToolLoadingCapabilities
	HostedSearch bool
}

func (d *preparedDefinition) providerMCPModelBinding() providerMCPModelBinding {
	m := d.parameters.Model
	return providerMCPModelBinding{model.IdentityOf(m), model.ToolLoadingCapabilitiesOf(m), model.HostedDeferredSearch(m)}
}
