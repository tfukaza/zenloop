package openai

import (
	"context"
	"fmt"
	"regexp"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
	"github.com/tfukaza/zenloop/sdk/provider/internal/responses"
)

var mcpLabel = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,127}$`)

func (m *Model) validateProviderMCP(servers []model.ProviderMCP) error {
	return m.validateMCPServers(model.NewList(servers))
}

func hasProviderMCP(servers model.List[model.ProviderMCP]) bool {
	for _, server := range servers.All() {
		if server.AllowedTools == nil || len(server.AllowedTools) > 0 {
			return true
		}
	}
	return false
}

func (m *Model) validateMCPServers(servers model.List[model.ProviderMCP]) error {
	if hasProviderMCP(servers) && !m.acceptsDeveloperMessages() {
		return fmt.Errorf("openai: provider MCP requires the direct Responses API")
	}
	seen := make(map[string]bool, servers.Len())
	for _, server := range servers.All() {
		if server.AllowedTools != nil && len(server.AllowedTools) == 0 {
			continue
		}
		if err := server.Validate(); err != nil {
			return err
		}
		if !mcpLabel.MatchString(server.Name) || seen[server.Name] {
			return fmt.Errorf("openai: invalid or duplicate MCP server label %q", server.Name)
		}
		seen[server.Name] = true
		if server.Deferred && !m.hostedToolSearch {
			return fmt.Errorf("openai: deferred provider MCP requires provider tool discovery")
		}
	}
	return nil
}

func (m *Model) namespaces(req model.Request) map[string]string {
	if !m.hostedToolSearch || req.ToolNamespaces().Len() == 0 {
		return nil
	}
	deferred := make(map[string]bool)
	for _, definition := range req.Tools().All() {
		if definition.Deferred() {
			deferred[definition.Name()] = true
		}
	}
	namespaces := make(map[string]string)
	for _, group := range req.ToolNamespaces().All() {
		for _, name := range group.Tools {
			if deferred[name] {
				namespaces[name] = group.Name
			}
		}
	}
	return namespaces
}

type namespaceTool struct {
	Type        string                   `json:"type"`
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	Tools       []responses.FunctionTool `json:"tools"`
}

func (m *Model) leadingTools(req model.Request, definitions model.List[model.ToolDefinition]) ([]any, error) {
	servers := req.ProviderMCP()
	if err := m.validateMCPServers(servers); err != nil {
		return nil, err
	}
	namespaces := m.namespaces(req)
	grouped := make(map[string][]responses.FunctionTool)
	var baseline map[string]bool
	if m.hybridSearch {
		baseline = conversation.BaselineSearchMatches(req, conversation.ToolCatalog(req))
	}
	tools := make([]any, 0, definitions.Len()+servers.Len()+1)
	for _, definition := range definitions.All() {
		if m.hybridSearch {
			if definition.Name() == model.ToolSearchName {
				tools = append(tools, responses.SearchDeclaration(definition, m.strictTools))
				continue
			}
			if definition.Deferred() {
				if !baseline[definition.Name()] {
					continue
				}
				definition = definition.WithDeferred(false)
			}
		}
		if !m.nativeToolLoading || m.hostedToolSearch && definition.Deferred() {
			function := m.function(definition)
			if namespace := namespaces[definition.Name()]; namespace != "" {
				grouped[namespace] = append(grouped[namespace], function)
			} else {
				tools = append(tools, function)
			}
		}
	}
	for _, group := range req.ToolNamespaces().All() {
		if members := grouped[group.Name]; len(members) > 0 {
			description := group.Description
			if description == "" {
				description = "Tools from " + group.Name
			}
			tools = append(tools, namespaceTool{Type: "namespace", Name: group.Name, Description: description, Tools: members})
		}
	}
	for _, server := range servers.All() {
		if server.AllowedTools != nil && len(server.AllowedTools) == 0 {
			continue
		}
		item := map[string]any{"type": "mcp", "server_label": server.Name, "server_url": server.URL, "require_approval": "never"}
		if server.Description != "" {
			item["server_description"] = server.Description
		}
		if server.Deferred {
			item["defer_loading"] = true
		}
		if server.AllowedTools != nil {
			item["allowed_tools"] = server.AllowedTools
		}
		tools = append(tools, item)
	}
	if m.hostedToolSearch {
		tools = append(tools, map[string]string{"type": "tool_search"})
	}
	return tools, nil
}

func (m *Model) authorizeProviderMCP(ctx context.Context, req model.Request, fields map[string]any) error {
	resolvers := make(map[string]func(context.Context) (string, error))
	for _, server := range req.ProviderMCP().All() {
		if server.Token != nil && (server.AllowedTools == nil || len(server.AllowedTools) > 0) {
			resolvers[server.Name] = server.Token
		}
	}
	if len(resolvers) == 0 {
		return nil
	}
	tools, _ := fields["tools"].([]any)
	for _, item := range tools {
		server, ok := item.(map[string]any)
		if !ok || server["type"] != "mcp" {
			continue
		}
		name := server["server_label"].(string)
		if resolve := resolvers[name]; resolve != nil {
			token, err := resolve(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("openai: MCP server %q credential failed", name)
			}
			token, err = credential.Validate(token)
			if err != nil {
				return fmt.Errorf("openai: MCP server %q credential is invalid", name)
			}
			server["authorization"] = token
		}
	}
	return ctx.Err()
}
