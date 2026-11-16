package providerutil

import (
	"encoding/json"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ToolParameters makes the SDK scheduling boolean explicit for strict schemas.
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
	return toolParameters(parameters, strict)
}

func toolParameters(parameters map[string]any, strict bool) map[string]any {
	if !strict {
		return parameters
	}
	properties, _ := parameters["properties"].(map[string]any)
	background, _ := properties["background"].(map[string]any)
	if background["type"] != "boolean" {
		return parameters
	}
	var required []any
	switch v := parameters["required"].(type) {
	case []any:
		required = append(required, v...)
	case []string:
		for _, name := range v {
			required = append(required, name)
		}
	}
	for _, name := range required {
		if name == "background" {
			return parameters
		}
	}
	out := make(map[string]any, len(parameters))
	for key, v := range parameters {
		out[key] = v
	}
	out["required"] = append(required, "background")
	return out
}
