package tool_test

import (
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type recursiveOutput struct {
	Next *recursiveOutput `json:"next"`
}
type embeddedOutput struct{ tool.TextResult }
type customOutput struct{}

func (customOutput) MarshalJSON() ([]byte, error) { return []byte(`"custom"`), nil }

type customInput string

func (c *customInput) UnmarshalJSON([]byte) error { *c = "changed"; return nil }

func TestDerivedSchemaBoundaries(t *testing.T) {
	for name, derive := range map[string]func() error{
		"recursive": func() error { _, e := tool.Schema[recursiveOutput](); return e },
		"embedded":  func() error { _, e := tool.Schema[embeddedOutput](); return e },
		"marshaler": func() error { _, e := tool.Schema[customOutput](); return e },
		"unmarshaler": func() error {
			_, e := tool.Schema[struct {
				Value customInput `json:"value"`
			}]()
			return e
		},
		"bytes":     func() error { _, e := tool.Schema[struct{ Data []byte }](); return e },
		"raw":       func() error { _, e := tool.Schema[struct{ Data json.RawMessage }](); return e },
		"interface": func() error { _, e := tool.Schema[struct{ Data any }](); return e },
	} {
		t.Run(name, func(t *testing.T) {
			if derive() == nil {
				t.Fatal("unsupported type accepted")
			}
		})
	}
	type result struct {
		Slice    []string       `json:"slice"`
		Map      map[string]int `json:"map"`
		Pointer  *int           `json:"pointer"`
		Optional *string        `json:"optional,omitempty"`
		Ignored  any            `json:"-"`
	}
	defined, err := tooltest.New("nulls", "null fields", func(tool.Context, struct{}) (result, error) { return result{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	r, err := tool.NewRegistry([]tool.Tool{defined})
	if err != nil {
		t.Fatal(err)
	}
	data, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "nulls", Arguments: json.RawMessage(`{}`)}))
	if err != nil || string(data.Data) != `{"slice":null,"map":null,"pointer":null}` {
		t.Fatalf("%v %v", data, err)
	}
}

func TestTypedIntegerRangeIsAdvertisedAndEnforced(t *testing.T) {
	type input struct {
		Value uint8 `json:"value"`
	}
	defined, err := tooltest.New("integer", "integer", func(tool.Context, input) (tool.TextResult, error) { return tool.TextResult{Text: "ok"}, nil })
	if err != nil {
		t.Fatal(err)
	}
	r, err := tool.NewRegistry([]tool.Tool{defined})
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"-1", "256"} {
		if r.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "integer", Arguments: json.RawMessage(`{"value":` + value + `}`)})) == nil {
			t.Fatal("out-of-range value accepted")
		}
	}
	if err := r.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "integer", Arguments: json.RawMessage(`{"value":255}`)})); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryOwnsResultBytesAndRecoversPanic(t *testing.T) {
	original := tool.Text("original")
	defined := tooltest.Fixture{Spec: tool.Definition{Name: "owned", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return original, nil }}
	r, err := tool.NewRegistry([]tool.Tool{defined})
	if err != nil {
		t.Fatal(err)
	}
	data, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "owned", Arguments: json.RawMessage(`{}`)}))
	if err != nil {
		t.Fatal(err)
	}
	original[0] = 'x'
	if string(data.Data) != `{"text":"original"}` {
		t.Fatal("returned data aliases implementation")
	}
	defined.Fn = func(tool.Context, json.RawMessage) (json.RawMessage, error) { panic("private panic payload") }
	r, err = tool.NewRegistry([]tool.Tool{defined})
	if err != nil {
		t.Fatal(err)
	}
	data, err = r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "owned", Arguments: json.RawMessage(`{}`)}))
	if err == nil || err.Error() != "tool panic" || data.Data != nil {
		t.Fatalf("panic leaked: %v %v", data, err)
	}
}
