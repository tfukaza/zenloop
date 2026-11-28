package tool_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestRegisteredToolExecutionCostDoesNotGrow(t *testing.T) {
	typed, err := tooltest.New("echo", "Echo", func(tool.Context, struct{}) (tool.TextResult, error) {
		return tool.TextResult{Text: strings.Repeat("x", 1024)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := tool.Text(strings.Repeat("x", 1024))
	explicit := tooltest.Fixture{Spec: typed.Definition(), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return payload, nil }}
	for name, initial := range map[string]tool.Tool{"typed": typed, "explicit": explicit} {
		t.Run(name, func(t *testing.T) {
			registry, err := tool.NewRegistry([]tool.Tool{initial})
			if err != nil {
				t.Fatal(err)
			}
			registered, _ := registry.Lookup("echo")
			allocations := func(selected tool.Tool) float64 {
				return testing.AllocsPerRun(10, func() {
					data, err := selected.Execute(tool.Context{Context: t.Context()}, json.RawMessage(`{}`))
					if err != nil || string(data.Data) != string(payload) {
						t.Fatalf("data=%v err=%v", data, err)
					}
				})
			}
			before := allocations(registered)
			for range 100 {
				registry, err = tool.NewRegistry([]tool.Tool{registered})
				if err != nil {
					t.Fatal(err)
				}
				registered, _ = registry.Lookup("echo")
			}
			after := allocations(registered)
			if after > before+5 {
				t.Fatalf("allocations grew after registration: %.0f -> %.0f", before, after)
			}
		})
	}
}
