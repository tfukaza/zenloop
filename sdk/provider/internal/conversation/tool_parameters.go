package conversation

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ToolParameters makes SDK scheduling fields explicit for strict schemas.
// The original schema remains unchanged; non-strict requests retain optionality.
func ToolParameters(schema model.JSON, strict bool) any {
	if schema.Len() == 0 || schema.String() == "null" {
		return nil
	}
	if !strict {
		return schema
	}
	var parameters map[string]any
	decoder := json.NewDecoder(strings.NewReader(schema.String()))
	decoder.UseNumber()
	if decoder.Decode(&parameters) != nil {
		return schema
	}
	properties, _ := parameters["properties"].(map[string]any)
	background, _ := properties["background"].(map[string]any)
	lifetime, _ := properties["lifetime"].(map[string]any)
	required, _ := parameters["required"].([]any)
	if background["type"] == "boolean" && !slices.Contains(required, any("background")) {
		required = append(required, "background")
	}
	values, _ := lifetime["enum"].([]any)
	if slices.Equal(values, []any{"task", "session", nil}) && !slices.Contains(required, any("lifetime")) {
		required = append(required, "lifetime")
	}
	if len(required) > 0 {
		parameters["required"] = required
	}
	return parameters
}
