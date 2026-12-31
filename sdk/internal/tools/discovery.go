package tools

import (
	"github.com/tfukaza/zenloop/sdk/tool"
)

const LoadName = "load_tools"

// LoadDefinition describes the portable tool loading entry point.
func LoadDefinition() tool.Definition {
	return tool.Definition{
		Name:        LoadName,
		Description: "Expose named deferred tools starting with the next model request. Pass canonical names from tool_search or names you already know.",
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{"names": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1}},
			"required":             []string{"names"},
			"additionalProperties": false,
		},
		OutputSchema: map[string]any{"type": "object"},
	}
}
