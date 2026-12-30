package conversation

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
)

func TestToolParametersStrictScheduling(t *testing.T) {
	configured, err := tool.WithExecution(shell.Shell{}, tool.ExecutionOptions{
		Mode: tool.ModelChoice, ModelChoosesLifetime: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry([]tool.Tool{configured})
	if err != nil {
		t.Fatal(err)
	}
	definitions, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: context.Background()})
	if err != nil || len(definitions) != 1 {
		t.Fatalf("definitions=%v err=%v", definitions, err)
	}
	original := definitions[0].Parameters()
	strict := ToolParameters(original, true).(map[string]any)
	if got := strict["required"].([]any); len(got) != 3 || got[1] != "background" || got[2] != "lifetime" {
		t.Fatal("strict required fields", got)
	}
	if ordinary := ToolParameters(original, false); ordinary != original {
		t.Fatal("non-strict schema changed")
	}
	encoded, err := json.Marshal(strict)
	if err != nil {
		t.Fatal(err)
	}
	again := ToolParameters(model.NewJSON(encoded), true).(map[string]any)
	if len(again["required"].([]any)) != 3 {
		t.Fatal("duplicated field")
	}
}
