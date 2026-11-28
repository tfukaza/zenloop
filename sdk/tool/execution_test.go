package tool_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

func executionBase() tool.Tool {
	return tooltest.Fixture{Spec: tool.Definition{Name: "check", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "integer"}}, "required": []string{"value"}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}}
}
func TestExecutionModesAndArguments(t *testing.T) {
	for _, test := range []struct {
		name  string
		mode  tool.ExecutionMode
		args  string
		bg    bool
		valid bool
	}{
		{"foreground", tool.ForegroundOnly, `{"value":1}`, false, true},
		{"background", tool.BackgroundOnly, `{"value":1}`, true, true},
		{"omitted", tool.ModelChoice, `{"value":1}`, false, true},
		{"false", tool.ModelChoice, `{"value":1,"background":false}`, false, true},
		{"true exact number", tool.ModelChoice, `{"value":9007199254740993,"background":true}`, true, true},
		{"wrong scheduling type", tool.ModelChoice, `{"value":1,"background":"yes"}`, false, false},
		{"null scheduling", tool.ModelChoice, `{"value":1,"background":null}`, false, false},
		{"wrong business type", tool.ModelChoice, `{"value":"1","background":true}`, false, false},
		{"unknown business field", tool.ModelChoice, `{"value":1,"other":true,"background":true}`, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			wrapped, err := tool.WithExecution(executionBase(), tool.ExecutionOptions{Mode: test.mode, Lifetime: work.TaskLifetime, Timeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			registry, err := tool.NewRegistry([]tool.Tool{wrapped})
			if err != nil {
				t.Fatal(err)
			}
			original := json.RawMessage(test.args)
			prepared, err := registry.PrepareCall(model.NewToolCall(model.ToolCallInput{Name: "check", Arguments: original}))
			if (err == nil) != test.valid {
				t.Fatalf("valid=%v err=%v", test.valid, err)
			}
			if err != nil {
				return
			}
			if prepared.Background != test.bg || prepared.Options.Lifetime != work.TaskLifetime || prepared.Options.Timeout != time.Minute {
				t.Fatalf("prepared: %+v", prepared)
			}
			var data map[string]json.RawMessage
			if err := json.Unmarshal(prepared.Arguments, &data); err != nil {
				t.Fatal(err)
			}
			if _, ok := data["background"]; ok {
				t.Fatal("business arguments contain scheduling field")
			}
			var before map[string]json.RawMessage
			json.Unmarshal(original, &before)
			if string(data["value"]) != string(before["value"]) || string(original) != test.args {
				t.Fatal("argument precision or source changed")
			}
		})
	}
}
func TestExecutionSchemaOwnershipAndRejection(t *testing.T) {
	wrapped, err := tool.WithExecution(executionBase(), tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	d := wrapped.Definition()
	d.Parameters["properties"].(map[string]any)["background"] = nil
	if wrapped.Definition().Parameters["properties"].(map[string]any)["background"] == nil {
		t.Fatal("schema aliases caller")
	}
	for _, key := range []string{"background", "allOf", "$ref"} {
		spec := executionBase().Definition()
		if key == "background" {
			spec.Parameters["properties"].(map[string]any)[key] = map[string]any{"type": "boolean"}
		} else if key == "allOf" {
			spec.Parameters[key] = []any{map[string]any{"type": "object"}}
		} else {
			spec.Parameters[key] = "#/$defs/object"
			spec.Parameters["$defs"] = map[string]any{"object": map[string]any{"type": "object"}}
		}
		if _, err := tool.WithExecution(tooltest.Fixture{Spec: spec}, tool.ExecutionOptions{Mode: tool.ModelChoice}); err == nil {
			t.Fatalf("accepted %s", key)
		}
	}
	for _, opts := range []tool.ExecutionOptions{{Mode: 99}, {Lifetime: 99}, {Timeout: -1}} {
		if _, err := tool.WithExecution(executionBase(), opts); err == nil {
			t.Fatal("accepted invalidoptions")
		}
	}
}

func TestExecutionRejectsRootValueConstraints(t *testing.T) {
	for key, value := range map[string]any{"maxProperties": 1, "minProperties": 1, "const": map[string]any{"value": 1}, "enum": []any{map[string]any{"value": 1}}} {
		spec := executionBase().Definition()
		spec.Parameters[key] = value
		if _, err := tool.WithExecution(tooltest.Fixture{Spec: spec}, tool.ExecutionOptions{Mode: tool.ModelChoice}); err == nil {
			t.Fatalf("accepted root %s", key)
		}
	}
}
