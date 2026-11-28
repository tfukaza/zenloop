package tool_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

type preparingTool struct{ tool.Tool }

func (preparingTool) ExecutionOptions() tool.ExecutionOptions {
	return tool.ExecutionOptions{Lifetime: work.TaskLifetime, Timeout: time.Minute}
}
func (preparingTool) PrepareArguments(raw json.RawMessage) (json.RawMessage, bool, error) {
	return json.RawMessage(`{"value":9007199254740993}`), false, nil
}

type foregroundTool struct{ tool.Tool }

func (foregroundTool) RequiresForeground() bool { return true }

type foregroundBaseTool struct{ foregroundTool }

func (t foregroundBaseTool) ExecutionBase() tool.Tool { return t.Tool }

func TestExecutionReplacementRetainsCustomForegroundRequirement(t *testing.T) {
	original := foregroundBaseTool{foregroundTool{executionBase()}}
	bound, err := tool.WithExecution(original, tool.ExecutionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []tool.ExecutionMode{tool.BackgroundOnly, tool.ModelChoice} {
		if _, err := tool.WithExecution(bound, tool.ExecutionOptions{Mode: mode}); err == nil {
			t.Fatalf("mode %v accepted after custom execution base lost foreground marker", mode)
		}
	}
}

func TestRebindPreservesSchemaAndCustomPreparation(t *testing.T) {
	original := preparingTool{executionBase()}
	replacement := tooltest.Fixture{Spec: tool.Definition{Name: "ignored"}, Fn: func(_ tool.Context, args json.RawMessage) (json.RawMessage, error) {
		if string(args) != `{"value":9007199254740993}` {
			t.Errorf("custom preparation lost: %s", args)
		}
		return tool.Text("bound"), nil
	}}
	bound, err := tool.Rebind(original, replacement)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := bound.Definition()
	snapshot.Parameters["properties"].(map[string]any)["value"] = map[string]any{"type": "string"}
	snapshot.OutputSchema["required"] = nil
	registry, err := tool.NewRegistry([]tool.Tool{bound})
	if err != nil {
		t.Fatal(err)
	}
	call := model.NewToolCall(model.ToolCallInput{Name: "check", Arguments: json.RawMessage(`{"value":1}`)})
	prepared, err := registry.PrepareCall(call)
	if err != nil || prepared.Background || prepared.Options != original.ExecutionOptions() {
		t.Fatalf("prepared=%+v err=%v", prepared, err)
	}
	data, err := registry.Invoke(tool.Context{Context: t.Context()}, call)
	if err != nil || string(data.Data) != `{"text":"bound"}` {
		t.Fatalf("data=%v err=%v", data, err)
	}
	if err = registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "check", Arguments: json.RawMessage(`{"value":"wrong"}`)})); err == nil {
		t.Fatal("original input schema lost")
	}
	for range 10 {
		bound, err = tool.Rebind(bound, replacement)
		if err != nil {
			t.Fatal(err)
		}
	}
	invalid := tooltest.Fixture{Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"other":true}`), nil
	}}
	bound, err = tool.Rebind(bound, invalid)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := bound.Execute(tool.Context{Context: t.Context()}, json.RawMessage(`{}`)); err == nil || data.Data != nil {
		t.Fatalf("original output schema lost: %v %v", data, err)
	}
}

func TestReboundExecutionPolicyCanBeReplaced(t *testing.T) {
	original, err := tool.WithExecution(executionBase(), tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	replacement := tooltest.Fixture{Fn: func(_ tool.Context, args json.RawMessage) (json.RawMessage, error) {
		if strings.Contains(string(args), "background") {
			t.Error("scheduling field reached implementation")
		}
		return tool.Text("replacement"), nil
	}}
	bound, err := tool.Rebind(original, replacement)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []tool.ExecutionMode{tool.ForegroundOnly, tool.ModelChoice, tool.ForegroundOnly} {
		bound, err = tool.WithExecution(bound, tool.ExecutionOptions{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		registry, err := tool.NewRegistry([]tool.Tool{bound})
		if err != nil {
			t.Fatal(err)
		}
		_, hasBackground := registry.Definitions()[0].Parameters["properties"].(map[string]any)["background"]
		if hasBackground != (mode == tool.ModelChoice) {
			t.Fatalf("mode=%v has background=%v", mode, hasBackground)
		}
		args := json.RawMessage(`{"value":1}`)
		if mode == tool.ModelChoice {
			args = json.RawMessage(`{"value":1,"background":false}`)
		}
		data, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "check", Arguments: args}))
		if err != nil || string(data.Data) != `{"text":"replacement"}` {
			t.Fatalf("data=%v err=%v", data, err)
		}
	}
}

func TestRebindRejectsInvalidTargetsAndRetainsForegroundRestriction(t *testing.T) {
	if _, err := tool.Rebind(nil, executionBase()); err == nil {
		t.Fatal("nil original accepted")
	}
	if _, err := tool.Rebind(executionBase(), nil); err == nil {
		t.Fatal("nil replacement accepted")
	}
	background, err := tool.WithExecution(executionBase(), tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Rebind(background, foregroundTool{executionBase()}); err == nil {
		t.Fatal("foreground replacement accepted in background")
	}
	wrappedForeground, err := tool.WithExecution(foregroundTool{executionBase()}, tool.ExecutionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Rebind(background, wrappedForeground); err == nil {
		t.Fatal("wrapped foreground replacement accepted in background")
	}
	bound, err := tool.Rebind(foregroundTool{executionBase()}, executionBase())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.WithExecution(bound, tool.ExecutionOptions{Mode: tool.ModelChoice}); err == nil {
		t.Fatal("original foreground requirement lost")
	}
}
