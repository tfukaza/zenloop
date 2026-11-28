package toolcontainer

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/toolcontainer/internal/protocol"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type mcpHelper struct {
	tool.Tool
	byServer map[string]tool.Tool
}

func (t mcpHelper) RequiresForeground() bool { return protocol.RequiresForeground(t.Tool) }

func (t mcpHelper) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	var input struct {
		Server string `json:"server"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return tool.Result{}, err
	}
	target, ok := t.byServer[input.Server]
	if !ok {
		return tool.Result{}, fmt.Errorf("unknown MCP server %q", input.Server)
	}
	return target.Execute(ctx, raw)
}

func mergeMCPCatalogs(catalogs []mcpCatalog) (mcpCatalog, error) {
	merged := mcpCatalog{desc: make(map[string]string)}
	helpers := make(map[string]mcpHelper)
	for _, catalog := range catalogs {
		maps.Copy(merged.desc, catalog.desc)
		for _, implementation := range catalog.tools {
			source, hasSource := tool.Implementation(implementation).(interface{ Source() string })
			if hasSource && source.Source() != "" {
				merged.tools = append(merged.tools, implementation)
				continue
			}
			name := implementation.Definition().Name
			helper, exists := helpers[name]
			if !exists {
				helper = mcpHelper{Tool: implementation, byServer: make(map[string]tool.Tool)}
				helpers[name] = helper
			}
			for server := range catalog.desc {
				helper.byServer[server] = implementation
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(helpers)) {
		merged.tools = append(merged.tools, helpers[name])
	}
	if _, err := tool.NewRegistry(merged.tools); err != nil {
		return mcpCatalog{}, fmt.Errorf("register managed MCP tools: %w", err)
	}
	return merged, nil
}

func offlineMCP(project string, cfg code.MCPConfig) (code.MCPConfig, error) {
	config := code.MCPConfig{Servers: make(map[string]code.MCPServerConfig, len(cfg.Servers))}
	var unsupported []string
	for name, server := range cfg.Servers {
		if server.Connector != "" {
			if server.Command != "" || len(server.Args) != 0 || len(server.Env) != 0 || server.Cwd != "" || server.URL != "" || len(server.Headers) != 0 {
				return code.MCPConfig{}, fmt.Errorf("MCP server %q cannot override its connector profile", name)
			}
			config.Servers[name] = server
			continue
		}
		if server.URL != "" || len(server.Headers) != 0 {
			unsupported = append(unsupported, name)
			continue
		}
		if filepath.IsAbs(server.Cwd) {
			if !within(project, server.Cwd) {
				return code.MCPConfig{}, fmt.Errorf("offline MCP server %q cwd must be inside the project", name)
			}
			server.Cwd, _ = filepath.Rel(project, server.Cwd)
		}
		if server.Cwd != "" && !filepath.IsLocal(server.Cwd) {
			return code.MCPConfig{}, fmt.Errorf("offline MCP server %q cwd must be inside the project", name)
		}
		config.Servers[name] = server
	}
	if len(unsupported) != 0 {
		slices.Sort(unsupported)
		return code.MCPConfig{}, fmt.Errorf("offline tools do not support HTTP MCP servers %s", strings.Join(unsupported, ", "))
	}
	return config, nil
}
