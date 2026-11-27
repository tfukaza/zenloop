package tool

import (
	"encoding/json"
	"fmt"
	"testing"
)

type bindingTarget struct{ text string }

func (t *bindingTarget) Definition() Definition {
	return Definition{Name: "target", Parameters: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, OutputSchema: TextSchema()}
}
func (t *bindingTarget) Execute(ctx Context, raw json.RawMessage) (Result, error) {
	data, err := t.executeObject(ctx, raw)
	return Result{Data: data}, err
}
func (t *bindingTarget) executeObject(Context, json.RawMessage) (json.RawMessage, error) {
	return Text(t.text), nil
}

func TestPolicyReplacementDoesNotRetainOldBoundTargets(t *testing.T) {
	var selected Tool = &bindingTarget{text: "original"}
	for i := range 10 {
		var err error
		selected, err = WithExecution(selected, ExecutionOptions{Mode: ModelChoice})
		if err != nil {
			t.Fatal(err)
		}
		selected, err = Rebind(selected, &bindingTarget{text: fmt.Sprintf("latest-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
	}
	targets := make(map[*bindingTarget]bool)
	var visit func(Tool)
	visit = func(selected Tool) {
		switch selected := selected.(type) {
		case resultTool:
			visit(selected.inner)
		case executionTool:
			visit(selected.inner)
		case executionBaseTool:
			visit(selected.inner)
		case reboundTool:
			visit(selected.implementation)
			if policy, ok := any(selected.policy).(Tool); ok {
				visit(policy)
			}
		case *bindingTarget:
			targets[selected] = true
		}
	}
	visit(selected)
	if len(targets) != 1 {
		t.Fatalf("retained %d executable targets, want only the latest", len(targets))
	}
	data, err := selected.Execute(Context{Context: t.Context()}, json.RawMessage(`{}`))
	if err != nil || string(data.Data) != `{"text":"latest-9"}` {
		t.Fatalf("data=%v err=%v", data, err)
	}
}
