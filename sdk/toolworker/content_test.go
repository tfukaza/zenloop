package toolworker

import (
	"encoding/json"
	"errors"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"testing"
)

type contentFixture struct {
	parts   []model.ContentPart
	partial bool
}

func (contentFixture) Definition() tool.Definition {
	return tool.Definition{Name: "content", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (t contentFixture) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	var err error
	if t.partial {
		err = errors.New("partial remote error")
	}
	return tool.Result{Data: json.RawMessage(`{"value":7}`), Content: t.parts}, err
}
func TestWorkerPreservesContentAndPartialData(t *testing.T) {
	for _, name := range []string{"absent", "empty", "partial"} {
		t.Run(name, func(t *testing.T) {
			source := contentFixture{}
			switch name {
			case "empty":
				source.parts = []model.ContentPart{}
			case "partial":
				source.parts = []model.ContentPart{{Text: "first"}, {Text: "second"}}
				source.partial = true
			}
			endpoint, pki := fixture(t, []tool.Tool{source}, Limits{})
			client := dial(t, endpoint, pki.client, []tool.Tool{source})
			registry, err := tool.NewRegistry(client.Tools())
			if err != nil {
				t.Fatal(err)
			}
			result, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "content", Arguments: json.RawMessage(`{}`)}))
			if (err != nil) != source.partial || string(result.Data) != `{"value":7}` || (result.Content == nil) != (source.parts == nil) || len(result.Content) != len(source.parts) {
				t.Fatalf("wire result lost: %+v %v", result, err)
			}
			for i, part := range source.parts {
				if result.Content[i] != part {
					t.Fatal("content order changed")
				}
			}
		})
	}
}
