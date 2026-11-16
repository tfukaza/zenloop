package sdk_test

import (
	"context"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestExecutionUpdatesComposeWithoutEnablingTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	selected, _ := tool.WithExecution(tooltest.Fixture{Spec: spec("example")}, tool.ExecutionOptions{Mode: tool.ModelChoice, Timeout: time.Second})
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(nil)}, Tools: []tool.Tool{selected}, Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"example": false}}})
	var handles []*sdk.OperationHandle
	timeout := 5 * time.Second
	mode := tool.BackgroundOnly
	err := s.EditContext(ctx, func(sdk.ContextEditContext) error {
		for _, patch := range []sdk.AgentUpdate{
			{Execution: map[string]sdk.ToolExecutionUpdate{"example": {Timeout: &timeout}}},
			{Execution: map[string]sdk.ToolExecutionUpdate{"example": {Mode: &mode}}},
		} {
			h, err := s.Update(ctx, patch)
			if err != nil {
				return err
			}
			handles = append(handles, h)
		}
		timeout = time.Hour
		mode = tool.ForegroundOnly
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if task, err := h.Wait(ctx); err != nil || task != nil {
			t.Fatalf("task=%v err=%v", task, err)
		}
	}
	definition := s.Definition()
	policy := tool.Execution(definition.Tools[0])
	if policy.Timeout != 5*time.Second || policy.Mode != tool.BackgroundOnly || s.Capabilities().Tools["example"] {
		t.Fatalf("policy=%+v capabilities=%+v", policy, s.Capabilities())
	}
	if len(s.Tasks()) != 0 {
		t.Fatal("execution update ran a task")
	}
	unknown := sdk.AgentUpdate{Execution: map[string]sdk.ToolExecutionUpdate{"missing": {Timeout: new(time.Second)}}}
	h, err := s.Update(ctx, unknown)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.Wait(ctx); err == nil {
		t.Fatal("unknown execution name accepted")
	}
}
