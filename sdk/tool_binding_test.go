package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type identifyingAgentTool struct{}

func (identifyingAgentTool) Definition() tool.Definition {
	return tool.Definition{Name: "identity", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}, "required": []string{"value"}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}
}
func (t identifyingAgentTool) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	data, err := t.executeObject(ctx, raw)
	return tool.Result{Data: data}, err
}
func (identifyingAgentTool) executeObject(tool.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("unbound tool")
}
func (identifyingAgentTool) ExecutionOptions() tool.ExecutionOptions {
	return tool.ExecutionOptions{Timeout: time.Minute}
}
func (identifyingAgentTool) PrepareArguments(json.RawMessage) (json.RawMessage, bool, error) {
	return json.RawMessage(`{"value":"prepared"}`), false, nil
}
func (t identifyingAgentTool) BindAgent(agent *sdk.Session) tool.Tool {
	return tooltest.Fixture{Spec: t.Definition(), Fn: func(_ tool.Context, raw json.RawMessage) (json.RawMessage, error) {
		var args struct {
			Value string `json:"value"`
		}
		if err := tool.DecodeArguments(raw, &args); err != nil {
			return nil, err
		}
		return tool.Text(agent.ID() + ":" + args.Value), nil
	}}
}

func TestSharedAgentToolBindsIndependentTargetsAndPreservesPreparation(t *testing.T) {
	ready, release := make(chan struct{}, 2), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		switch r.Messages().Len() {
		case 1:
			ready <- struct{}{}
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
			return batch(model.NewToolCall(model.ToolCallInput{ID: "identity", Name: "identity", Arguments: json.RawMessage(`{"value":"wire"}`)})), nil
		case 3:
			results := r.Messages().At(2).ToolResults()
			if results.Len() != 1 || results.At(0).HasError() || resultText(results.At(0)) != r.Messages().At(0).Text()+":prepared" {
				t.Errorf("binding or custom preparation lost: %+v", results)
				return model.Response{}, errors.New("wrong tool result")
			}
			return completion("done"), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected request with %d messages", r.Messages().Len())
		}
	})
	recipe := sdk.Agent{Parameters: agentctx.AgentParameters{Model: client}, Tools: []tool.Tool{identifyingAgentTool{}}}
	first, second := mustSession(t, recipe), mustSession(t, recipe)
	var tasks []*sdk.Task
	for _, s := range []*sdk.Session{first, second} {
		task, err := sdk.StartTaskForTest(s, s.ID())
		if err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(release)
	for _, task := range tasks {
		result, err := task.Wait(ctx)
		if err != nil || result.ModelCalls != 2 || result.ToolCalls != 1 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	}
}

func TestCapabilityUpdatesKeepToolExecutionCostStable(t *testing.T) {
	payload := tool.Text(strings.Repeat("x", 1024))
	selected := tooltest.Fixture{Spec: spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return payload, nil }}
	session := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}, Tools: []tool.Tool{selected}})
	count := func() float64 {
		selected := session.Definition().Tools[0]
		return testing.AllocsPerRun(10, func() {
			data, err := selected.Execute(tool.Context{Context: t.Context()}, json.RawMessage(`{}`))
			if err != nil || string(data.Data) != string(payload) {
				t.Fatalf("data=%v err=%v", data, err)
			}
		})
	}
	before := count()
	for i := range 100 {
		patch := sdk.AgentUpdate{Skills: new([]skill.Definition{})}
		if i%2 == 1 {
			patch = sdk.AgentUpdate{Subagents: new([]*sdk.Agent{})}
		}
		if err := waitUpdate(session, t.Context(), patch); err != nil {
			t.Fatal(err)
		}
	}
	if after := count(); after > before+5 {
		t.Fatalf("tool allocations grew after capability updates: %.0f -> %.0f", before, after)
	}
	snapshot := session.Definition()
	snapshot.Tools[0].Definition().OutputSchema["required"] = nil
	if err := waitUpdate(session, t.Context(), sdk.AgentUpdate{Tools: &snapshot.Tools}); err != nil {
		t.Fatal(err)
	}
	if after := count(); after > before+5 {
		t.Fatalf("definition roundtrip added allocation layers: %.0f -> %.0f", before, after)
	}
}

func BenchmarkToolAfterCapabilityUpdates(b *testing.B) {
	for _, updates := range []int{0, 1, 10, 100} {
		b.Run(fmt.Sprintf("updates=%d", updates), func(b *testing.B) {
			payload := tool.Text(strings.Repeat("x", 32<<10))
			selected := tooltest.Fixture{Spec: spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return payload, nil }}
			session, err := sdk.NewSession(b.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}, Tools: []tool.Tool{selected}}, sdk.SessionConfig{})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = session.Close(context.Background()) })
			for range updates {
				if err := waitUpdate(session, b.Context(), sdk.AgentUpdate{Skills: new([]skill.Definition{})}); err != nil {
					b.Fatal(err)
				}
			}
			registered := session.Definition().Tools[0]
			ctx := tool.Context{Context: b.Context()}
			args := json.RawMessage(`{}`)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := registered.Execute(ctx, args); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
