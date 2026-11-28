package tool_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestTypedToolContract(t *testing.T) {
	type input struct {
		ID int `json:"id"`
	}
	type output struct {
		Title string   `json:"title" description:"Issue title"`
		Tags  []string `json:"tags"`
		Note  *string  `json:"note,omitempty"`
	}
	defined, err := tooltest.New("lookup", "Lookup an issue", func(_ tool.Context, args input) (output, error) {
		return output{Title: "issue", Tags: []string{"open"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry([]tool.Tool{defined})
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "lookup", Arguments: json.RawMessage(`{"id":1}`)})); err != nil {
		t.Fatal(err)
	}
	data, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "lookup", Arguments: json.RawMessage(`{"id":1}`)}))
	if err != nil || string(data.Data) != `{"title":"issue","tags":["open"]}` {
		t.Fatalf("data=%v err=%v", data, err)
	}
	schema := registry.Definitions()[0].OutputSchema
	props := schema["properties"].(map[string]any)
	if props["title"].(map[string]any)["description"] != "Issue title" {
		t.Fatal("missing field description")
	}
	props["title"].(map[string]any)["description"] = "changed"
	props["title"] = nil
	if registry.Definitions()[0].OutputSchema["properties"].(map[string]any)["title"].(map[string]any)["description"] != "Issue title" {
		t.Fatal("output schema aliases caller")
	}
}

func TestRegistryResultValidation(t *testing.T) {
	for _, test := range []struct {
		name, data     string
		failure, valid bool
	}{
		{"object", `{"text":"ok"}`, false, true},
		{"partial", `{"text":"partial"}`, true, true},
		{"failure without data", "", true, true},
		{"nil success", "", false, false},
		{"null", "null", false, false},
		{"string", `"wrong"`, false, false},
		{"wrong field", `{"text":4}`, false, false},
		{"invalid partial", `{"text":4}`, true, false},
		{"malformed partial", `{`, true, false},
		{"missing required", `{}`, false, false},
		{"extra field", `{"text":"ok","extra":1}`, false, false},
		{"trailing", `{"text":"ok"} {}`, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure := errors.New("controlled failure")
			defined := tooltest.Fixture{Spec: tool.Definition{Name: "test", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				var err error
				if test.failure {
					err = failure
				}
				return json.RawMessage(test.data), err
			}}
			r, err := tool.NewRegistry([]tool.Tool{defined})
			if err != nil {
				t.Fatal(err)
			}
			data, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "test", Arguments: json.RawMessage(`{}`)}))
			if !test.valid {
				if err == nil || data.Data != nil {
					t.Fatalf("invalid output passed: %v %v", data, err)
				}
				return
			}
			if test.failure && !errors.Is(err, failure) {
				t.Fatalf("failure lost: %v", err)
			}
			if !test.failure && err != nil {
				t.Fatal(err)
			}
			if string(data.Data) != test.data {
				t.Fatalf("data=%v", data)
			}
		})
	}
}

func TestOutputSchemaRequired(t *testing.T) {
	for _, schema := range []map[string]any{nil, {"type": "string"}, {"type": "object", "properties": map[string]any{"text": map[string]any{"type": "invalid"}}}} {
		_, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "test", Parameters: map[string]any{"type": "object"}, OutputSchema: schema}}})
		if err == nil {
			t.Fatalf("accepted output schema: %v", schema)
		}
	}
}
