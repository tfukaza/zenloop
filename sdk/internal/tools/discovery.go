package tools

import (
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

const (
	SearchName = model.ClientSearchToolName
	LoadName   = "load_tools"
)

// DiscoveryDefinition describes one of the runtime's deferred-tool entry points.
func DiscoveryDefinition(kind string) tool.Definition {
	properties := map[string]any{}
	required := []string{}
	description := "Search permitted deferred tools by tool or namespace name and description substring. Results contain metadata only. Exact names do not load tools. Use " + LoadName + " before native invocation."
	if kind == SearchName {
		properties["filter"] = map[string]any{"type": "string"}
		properties["namespace"] = map[string]any{"type": "string", "description": "Optional exact namespace name."}
		properties["cursor"] = map[string]any{"type": "string"}
	} else {
		description = "Expose named deferred tools for native calls starting with the next model request. This acknowledges loading without returning schemas or executing the tools. Use canonical names directly when supplied by skills or prompts; prior search is not required. Batch all desired names together."
		properties["names"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1}
		required = []string{"names"}
	}
	return tool.Definition{Name: kind, Description: description, Parameters: map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}, OutputSchema: map[string]any{"type": "object"}}
}
