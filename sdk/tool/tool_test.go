package tool_test

import (
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestRegistrySnapshotsSchemas(t *testing.T) {
	definition := tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}}, OutputSchema: tool.TextSchema()}
	r, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: definition}})
	if err != nil {
		t.Fatal(err)
	}
	definition.Parameters["type"] = "array"
	returned := r.Definitions()
	returned[0].Parameters["type"] = "string"
	if r.Definitions()[0].Parameters["type"] != "object" {
		t.Fatal("registry schema was mutated")
	}
	if _, ok := r.Lookup("echo"); !ok {
		t.Fatal("registered tool missing")
	}
	if _, ok := r.Lookup("missing"); ok {
		t.Fatal("unknown lookup succeeded")
	}
}

func TestArgumentValidation(t *testing.T) {
	type arguments struct {
		Value string `json:"value"`
		Count int64  `json:"count"`
	}
	for _, test := range []struct {
		name, input string
		want        arguments
		valid       bool
	}{
		{name: "empty object", input: `{}`, valid: true},
		{name: "JSON whitespace", input: " \t\r\n{\"value\":\"hello\"}\n\r\t ", want: arguments{Value: "hello"}, valid: true},
		{name: "escapes and exact integer", input: `{"value":"line\n\"quoted\" 中文","count":9007199254740993}`, want: arguments{Value: "line\n\"quoted\" 中文", Count: 9007199254740993}, valid: true},
		{name: "empty"},
		{name: "whitespace only", input: " \t\r\n"},
		{name: "null", input: `null`},
		{name: "array", input: `[]`},
		{name: "string", input: `"text"`},
		{name: "number", input: `12`},
		{name: "boolean", input: `true`},
		{name: "incomplete object", input: `{`},
		{name: "incomplete value", input: `{"value":`},
		{name: "unknown field", input: `{"unknown":1}`},
		{name: "wrong field type", input: `{"value":1}`},
		{name: "overflow", input: `{"count":9223372036854775808}`},
		{name: "trailing object", input: `{} {}`},
		{name: "trailing scalar", input: `{} true`},
		{name: "trailing garbage", input: `{} x`},
		{name: "leading non-JSON whitespace", input: "\u00a0{}"},
		{name: "trailing non-JSON whitespace", input: "{}\u00a0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got arguments
			err := tool.DecodeArguments(json.RawMessage(test.input), &got)
			if (err == nil) != test.valid {
				t.Fatalf("DecodeArguments(%q): %v", test.input, err)
			}
			if test.valid && got != test.want {
				t.Fatalf("arguments = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestRegistryNestedSchemaOwnershipAndNumbers(t *testing.T) {
	definition := tool.Definition{Name: "echo", Parameters: map[string]any{
		"type": "object", "required": []any{"value"},
		"properties": map[string]any{"value": map[string]any{"type": "integer", "minimum": int64(9007199254740993)}},
	}, OutputSchema: tool.TextSchema(),
	}
	registry, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: definition}})
	if err != nil {
		t.Fatal(err)
	}
	definition.Parameters["required"].([]any)[0] = "changed"
	definition.Parameters["properties"].(map[string]any)["value"].(map[string]any)["minimum"] = int64(0)
	inspection := registry.Definitions()
	inspection[0].Parameters["required"].([]any)[0] = "changed inspection"
	inspection[0].Parameters["properties"].(map[string]any)["value"].(map[string]any)["minimum"] = int64(0)
	retained := registry.Definitions()
	if retained[0].Parameters["required"].([]any)[0] != "value" {
		t.Fatal("nested schema slice aliases a caller")
	}
	encoded, err := json.Marshal(retained[0].Parameters["properties"].(map[string]any)["value"])
	if err != nil {
		t.Fatal(err)
	}
	var value struct{ Minimum json.Number }
	if err := json.Unmarshal(encoded, &value); err != nil {
		t.Fatal(err)
	}
	if value.Minimum.String() != "9007199254740993" {
		t.Fatalf("schema number lost precision: %s", encoded)
	}
}
