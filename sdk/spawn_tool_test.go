package sdk_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

func TestModelSpawnsAndWaitsForChildWithoutDuplicatedResult(t *testing.T) {
	var calls atomic.Int32
	child := &sdk.Agent{Name: "reviewer", Description: "Review", Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("child result"), nil })}}
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return batch(model.NewToolCall(model.ToolCallInput{ID: "spawn", Name: "spawn_agent", Arguments: json.RawMessage(`{"name":"reviewer","instruction":"review"}`)})), nil
		case 2:
			var ack struct {
				TaskID string `json:"task_id"`
			}
			if err := json.Unmarshal([]byte(r.Messages().At(2).ToolResults().At(0).Data().String()), &ack); err != nil || ack.TaskID == "" {
				t.Errorf("launch ack: %+v", r.Messages().At(2))
				return completion("bad"), nil
			}
			args, _ := json.Marshal(map[string]string{"task_id": ack.TaskID})
			return batch(model.NewToolCall(model.ToolCallInput{ID: "wait", Name: "wait_agent", Arguments: args})), nil
		case 3:
			count := 0
			for _, m := range r.Messages().All() {
				if strings.Contains(m.Text(), "<background-result") {
					count++
				}
				for _, v := range m.ToolResults().All() {
					if strings.Contains(resultText(v), "child result") {
						t.Error("result duplicated in control output")
					}
				}
			}
			if count != 1 {
				t.Errorf("result messages=%d", count)
			}
			return completion("reviewed"), nil
		default:
			t.Error("unexpected continuation")
			return completion("bad"), nil
		}
	})}, Tools: builtin.BackgroundTools(), Subagents: []*sdk.Agent{child}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	task, err := sdk.StartTaskForTest(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(ctx)
	if err != nil || result.Text != "reviewed" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatal("extra requests")
	}
}
func TestSpawnToolCollisionFailsBeforeAdmission(t *testing.T) {
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("unexpected inference")
		return completion("bad"), nil
	})
	_, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("spawn_agent")}}, Subagents: []*sdk.Agent{{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: m}}}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err == nil {
		t.Fatal("reserved collision accepted")
	}
}
