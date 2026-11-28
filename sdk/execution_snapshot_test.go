package sdk_test

import (
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestExecutionPolicyCanBeReplacedFromSnapshot(t *testing.T) {
	configured, err := tool.WithExecution(tooltest.Fixture{Spec: spec("test")}, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	session := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(nil)}, Tools: []tool.Tool{configured}})
	snapshot := session.Definition().Tools[0]
	foreground, err := tool.WithExecution(snapshot, tool.ExecutionOptions{Mode: tool.ForegroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry([]tool.Tool{foreground})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.Definitions()[0].Parameters["properties"].(map[string]any)["background"]; ok {
		t.Fatal("scheduling field retained after policy replacement")
	}
	if _, err := registry.PrepareCall(model.NewToolCall(model.ToolCallInput{Name: "test", Arguments: json.RawMessage(`{}`)})); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.WithExecution(snapshot, tool.ExecutionOptions{Mode: tool.ModelChoice}); err != nil {
		t.Fatal(err)
	}
}
