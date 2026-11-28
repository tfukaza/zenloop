package code

import (
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tool"
	"slices"
	"strings"
)

// MCPServerConfig describes an external server without importing an MCP adapter.
type MCPServerConfig struct {
	Connector   string            `yaml:"connector,omitempty"`
	Command     string            `yaml:"command"`
	Args        []string          `yaml:"args"`
	Env         map[string]string `yaml:"env"`
	Cwd         string            `yaml:"cwd"`
	URL         string            `yaml:"url"`
	Headers     map[string]string `yaml:"headers"`
	Description string            `yaml:"description"`
}

// MCPConfig contains construction-time server configuration; reload does not reconnect it.
type MCPConfig struct {
	Servers map[string]MCPServerConfig `yaml:"servers"`
}

// MCPCatalog is a connected host-owned catalog. Close it after dependent sessions finish.
type MCPCatalog interface {
	Tools() []tool.Tool
	Descriptions() map[string]string
}

func configureMCP(document Config, cfg Bindings) (Bindings, error) {
	if cfg.MCP == nil {
		if len(document.MCP.Servers) > 0 {
			return cfg, fmt.Errorf("MCP servers require a connected catalog in Bindings.MCP")
		}
		return cfg, nil
	}
	cfg.Tools = append(slices.Clone(cfg.Tools), cfg.MCP.Tools()...)
	if cfg.Sandbox != nil {
		var err error
		cfg.Sandbox, err = cfg.Sandbox.WithTools(cfg.MCP.Tools())
		if err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}
func mcpAgentDefaults(settings *AgentConfig, cfg Bindings) {
	if cfg.MCP == nil {
		return
	}
	for _, t := range cfg.MCP.Tools() {
		name := t.Definition().Name
		if !slices.Contains(settings.Tools, name) && !slices.Contains(settings.DeferredTools, name) {
			settings.DeferredTools = append(settings.DeferredTools, name)
		}
	}
	var summaries []string
	for name, description := range cfg.MCP.Descriptions() {
		permitted := false
		for _, t := range cfg.MCP.Tools() {
			source, hasSource := tool.Implementation(t).(interface{ Source() string })
			toolName := t.Definition().Name
			helper := slices.Contains([]string{"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource", "list_mcp_prompts", "get_mcp_prompt"}, toolName)
			if (helper || (hasSource && source.Source() == name)) && capabilityAllowed(toolName, settings.Policy.Tools, cfg.sessionPolicy.Tools) {
				if enabled, set := settings.Capabilities.Tools[t.Definition().Name]; !set || enabled {
					permitted = true
					break
				}
			}
		}
		if !permitted {
			continue
		}
		if description == "" {
			description = "MCP tools, resources, and prompts"
		}
		description, _, _ = strings.Cut(description, "\n")
		runes := []rune(description)
		if len(runes) > 240 {
			description = string(runes[:240]) + "…"
		}
		summaries = append(summaries, name+": "+description)
	}
	slices.Sort(summaries)
	if len(summaries) > 0 {
		settings.SystemPrompt += "\nAvailable MCP servers (use search_tools to discover tools, or load_tools directly for known canonical names):\n" + strings.Join(summaries, "\n")
	}
}

func isDiscoveryTool(name string) bool { return name == "search_tools" || name == "load_tools" }
