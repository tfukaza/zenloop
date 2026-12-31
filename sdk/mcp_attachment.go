package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/internal/providerbinding"
	"github.com/tfukaza/zenloop/sdk/internal/runtime"

	"github.com/tfukaza/zenloop/sdk/mcp/catalog"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// MCPServer attaches one server. URL and Token are for provider connections.
// Local tools and helpers are supplied by the host's connected catalog.
// AllowedTools uses original MCP names. Nil allows all, and an empty list allows none.
type MCPServer struct {
	Name, Description, URL string
	Direct                 bool
	AllowedTools           []string
	Token                  func(context.Context) (string, error) `json:"-"`
	Tools                  []catalog.Tool
	// Helpers use a server argument. Implementations sharing a name share a schema.
	Helpers []tool.Tool
}

type attachedMCPTool struct {
	Tool   tool.Tool
	direct bool
}

func cloneMCPServers(servers []MCPServer) []MCPServer {
	out := slices.Clone(servers)
	for i := range out {
		out[i].AllowedTools = slices.Clone(out[i].AllowedTools)
		out[i].Tools = slices.Clone(out[i].Tools)
		out[i].Helpers = slices.Clone(out[i].Helpers)
	}
	return out
}

func bindMCPAttachments(servers []MCPServer) ([]attachedMCPTool, []model.ProviderMCP, []model.ToolNamespace, error) {
	var local []attachedMCPTool
	var provider []model.ProviderMCP
	var groups []model.ToolNamespace
	seen := make(map[string]bool)
	helpers := make(map[string]scopedMCPHelper)
	for i := range servers {
		server := &servers[i]
		if strings.TrimSpace(server.Name) == "" || strings.Contains(server.Name, "/") || seen[server.Name] {
			return nil, nil, nil, fmt.Errorf("invalid or duplicate MCP server %q", server.Name)
		}
		seen[server.Name] = true
		if server.URL != "" {
			if len(server.Tools) != 0 || len(server.Helpers) != 0 {
				return nil, nil, nil, fmt.Errorf("MCP server %q cannot use both connections", server.Name)
			}
			provider = append(provider, model.ProviderMCP{Name: server.Name, Description: server.Description, URL: server.URL, Token: server.Token, Deferred: !server.Direct, AllowedTools: server.AllowedTools})
			continue
		}
		if server.Token != nil {
			return nil, nil, nil, fmt.Errorf("MCP server %q has a provider token without a provider endpoint", server.Name)
		}
		group := model.ToolNamespace{Name: server.Name, Description: server.Description}
		if group.Description == "" {
			group.Description = "Tools from " + server.Name
		}
		allowed := make(map[string]bool)
		for _, name := range server.AllowedTools {
			if allowed[name] || strings.TrimSpace(name) == "" {
				return nil, nil, nil, fmt.Errorf("invalid or duplicate MCP tool %q on %q", name, server.Name)
			}
			allowed[name] = true
		}
		names := make(map[string]bool)
		for i := range server.Tools {
			member := &server.Tools[i]
			if strings.TrimSpace(member.Name) == "" || names[member.Name] {
				return nil, nil, nil, fmt.Errorf("invalid or duplicate MCP catalog tool %q on %q", member.Name, server.Name)
			}
			names[member.Name] = true
			bound, err := tool.WithNestedExecution(member.Tool, tool.Execution(member.Tool))
			if err != nil {
				return nil, nil, nil, fmt.Errorf("MCP server %q: %w", server.Name, err)
			}
			frozen, err := tool.NewRegistry([]tool.Tool{bound})
			if err != nil {
				return nil, nil, nil, fmt.Errorf("MCP server %q: %w", server.Name, err)
			}
			member.Tool, _ = frozen.Lookup(frozen.Names()[0])
			if server.AllowedTools != nil && !allowed[member.Name] {
				continue
			}
			delete(allowed, member.Name)
			local = append(local, attachedMCPTool{member.Tool, server.Direct})
			group.Tools = append(group.Tools, member.Tool.Definition().Name)
		}
		if len(allowed) != 0 {
			return nil, nil, nil, fmt.Errorf("MCP server %q does not advertise allowlisted tool %q", server.Name, slices.Sorted(maps.Keys(allowed))[0])
		}
		groups = append(groups, group)
		for i, helper := range server.Helpers {
			frozen, err := tool.NewRegistry([]tool.Tool{helper})
			if err != nil {
				return nil, nil, nil, fmt.Errorf("MCP server %q helper: %w", server.Name, err)
			}
			name := frozen.Names()[0]
			helper, _ = frozen.Lookup(name)
			server.Helpers[i] = helper
			if server.AllowedTools != nil && len(server.AllowedTools) == 0 {
				continue
			}
			entry, exists := helpers[name]
			if !exists {
				entry = scopedMCPHelper{Tool: helper, targets: make(map[string]tool.Tool), direct: server.Direct}
			}
			if entry.targets[server.Name] != nil {
				return nil, nil, nil, fmt.Errorf("duplicate MCP helper %q on %q", name, server.Name)
			}
			base, other := tool.BusinessTool(entry.Tool).Definition(), tool.BusinessTool(helper).Definition()
			if tool.Execution(entry.Tool) != tool.Execution(helper) || mcpRequiresForeground(entry.Tool) != mcpRequiresForeground(helper) ||
				!reflect.DeepEqual(base.Parameters, other.Parameters) || !reflect.DeepEqual(base.OutputSchema, other.OutputSchema) {
				return nil, nil, nil, fmt.Errorf("inconsistent MCP helper contract %q on %q", name, server.Name)
			}
			entry.targets[server.Name] = helper
			entry.direct = entry.direct && server.Direct
			helpers[name] = entry
		}
	}
	for _, name := range slices.Sorted(maps.Keys(helpers)) {
		entry := helpers[name]
		bound, err := tool.WithExecution(entry, tool.Execution(entry.Tool))
		if err != nil {
			return nil, nil, nil, err
		}
		local = append(local, attachedMCPTool{bound, entry.direct})
	}
	return local, provider, groups, nil
}

func (d *preparedDefinition) effectiveMCPServers(servers []MCPServer) []MCPServer {
	for i := range servers {
		server := &servers[i]
		if server.URL != "" {
			for _, active := range d.providerMCP {
				if active.Name == server.Name {
					server.AllowedTools = slices.Clone(active.AllowedTools)
					break
				}
			}
			continue
		}
		server.Tools = slices.DeleteFunc(server.Tools, func(member catalog.Tool) bool {
			return server.AllowedTools != nil && !slices.Contains(server.AllowedTools, member.Name) || !d.selected.Tools[member.Tool.Definition().Name]
		})
		server.Helpers = slices.DeleteFunc(server.Helpers, func(helper tool.Tool) bool {
			return server.AllowedTools != nil && len(server.AllowedTools) == 0 || !d.selected.Tools[helper.Definition().Name]
		})
	}

	return slices.DeleteFunc(servers, func(server MCPServer) bool {
		if server.URL == "" {
			return len(server.Tools) == 0 && len(server.Helpers) == 0
		}
		return !slices.ContainsFunc(d.providerMCP, func(active model.ProviderMCP) bool { return active.Name == server.Name })
	})
}

type scopedMCPHelper struct {
	tool.Tool
	targets map[string]tool.Tool
	direct  bool
}

func mcpRequiresForeground(t tool.Tool) bool {
	policy, ok := tool.BusinessTool(t).(interface{ RequiresForeground() bool })
	return ok && policy.RequiresForeground()
}

func (t scopedMCPHelper) RequiresForeground() bool { return mcpRequiresForeground(t.Tool) }

func (t scopedMCPHelper) ExecutionBase() tool.Tool {
	if base, ok := t.Tool.(interface{ ExecutionBase() tool.Tool }); ok {
		t.Tool = base.ExecutionBase()
	}
	return t
}

func (t scopedMCPHelper) RuntimeContextMCPServers() []string {
	return slices.Sorted(maps.Keys(t.targets))
}

func (t scopedMCPHelper) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	var args struct {
		Server string `json:"server"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return tool.Result{}, err
	}
	target := t.targets[args.Server]
	if target == nil {
		return tool.Result{}, fmt.Errorf("MCP server %q is not attached", args.Server)
	}
	return target.Execute(ctx, raw)
}

func bindToolNamespaces(namespaces []model.ToolNamespace, servers []MCPServer, registry *tool.Registry, mcpNames map[string]bool, mcpGroups []model.ToolNamespace) (map[string]model.ToolNamespace, error) {
	names := make(map[string]bool)
	for _, server := range servers {
		names[server.Name] = true
	}
	membership := make(map[string]model.ToolNamespace)
	for _, group := range namespaces {
		if strings.TrimSpace(group.Name) == "" || strings.TrimSpace(group.Description) == "" || names[group.Name] || len(group.Tools) == 0 {
			return nil, fmt.Errorf("invalid or duplicate tool namespace %q", group.Name)
		}
		names[group.Name] = true
		for _, name := range group.Tools {
			if _, registered := registry.Lookup(name); !registered || mcpNames[name] || membership[name].Name != "" {
				return nil, fmt.Errorf("namespace %q has unknown or already grouped tool %q", group.Name, name)
			}
			membership[name] = group
		}
	}
	for _, group := range mcpGroups {
		for _, name := range group.Tools {
			membership[name] = group
		}
	}
	return membership, nil
}

func (d *preparedDefinition) discoveryNamespaces() []model.ToolNamespace {
	var groups []model.ToolNamespace
	index := make(map[string]int)
	for _, name := range d.tools.Names() {
		group, ok := d.namespaceOf[name]
		if !ok || !d.selected.Tools[name] || !d.deferredNames[name] {
			continue
		}
		i, exists := index[group.Name]
		if !exists {
			i = len(groups)
			index[group.Name] = i
			groups = append(groups, model.ToolNamespace{Name: group.Name, Description: group.Description})
		}
		groups[i].Tools = append(groups[i].Tools, name)
	}
	return groups
}

func validateProviderMCPUpdate(base, next *preparedDefinition) error {
	if len(base.catalogProviderMCP) == 0 {
		return nil
	}
	if base.providerMCPModelBinding() != next.providerMCPModelBinding() ||
		runtime.Fingerprint(base.providerMCP) != runtime.Fingerprint(next.providerMCP) {
		return fmt.Errorf("provider MCP assignments, permissions and model are fixed for the session")
	}
	return providerbinding.ValidateMCP(next.parameters.Model, next.providerMCP)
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

func initialToolSessionBindings(definition *preparedDefinition) map[string]string {
	if binding := definition.toolBinding; binding.Key != "" {
		return map[string]string{binding.Key: binding.Value}
	}
	return nil
}
