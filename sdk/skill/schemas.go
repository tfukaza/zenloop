package skill

import (
	"github.com/tfukaza/zenloop/sdk/tool"
)

// ConfigureDefinition supplies the explicit validation contract for LoadSkill.
func (LoadSkill) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = map[string]any{
		"additionalProperties": false,
		"properties": map[string]any{
			"name": map[string]any{
				"type": "string",
			},
		},
		"required": []any{"name"},
		"type":     "object",
	}
	d.OutputSchema = map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"name": map[string]any{"type": "string"}, "directory": map[string]any{"type": "string"}, "instructions": map[string]any{"type": "string"}, "uri": map[string]any{"type": "string"}, "paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "scripts": map[string]any{"type": []any{"array", "null"}, "items": map[string]any{"type": "object"}}, "truncated": map[string]any{"type": "boolean"}}, "required": []any{"name", "directory", "instructions", "uri", "paths", "scripts", "truncated"}}
}
