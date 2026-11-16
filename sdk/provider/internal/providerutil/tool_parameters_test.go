package providerutil

import "testing"

func TestToolParametersStrictScheduling(t *testing.T) {
	original := map[string]any{"type": "object", "properties": map[string]any{"background": map[string]any{"type": "boolean"}}, "required": []any{"command"}}
	ordinary := toolParameters(original, false)
	if len(ordinary["required"].([]any)) != 1 {
		t.Fatal("non-strict schema changed")
	}
	strict := toolParameters(original, true)
	required := strict["required"].([]any)
	if len(required) != 2 || required[1] != "background" || len(original["required"].([]any)) != 1 {
		t.Fatal("strict schema or ownership")
	}
	if len(toolParameters(strict, true)["required"].([]any)) != 2 {
		t.Fatal("duplicated field")
	}
}
