package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type identifiedModel struct {
	id       string
	generate func(context.Context, model.Request) (model.Response, error)
}

func (m identifiedModel) ModelID() string { return m.id }
func (m identifiedModel) Generate(c context.Context, r model.Request) (model.Response, error) {
	return m.generate(c, r)
}
func (m identifiedModel) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	return model.TokenCount{Known: true, Tokens: 10, Model: m.id}, nil
}

func TestDescriptionsRefreshWithTurnModel(t *testing.T) {
	calls, requests := 0, 0
	dynamic := tooltest.Fixture{Spec: tool.Definition{Name: "dynamic", Description: "fallback", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), DescriptionCallback: func(c tool.DescriptionContext) (string, error) {
		calls++
		if c.Agent.Name != "agent" || c.Agent.Session == nil {
			return "", fmt.Errorf("missing agent context")
		}
		return "current <" + c.Agent.Parameters.Model.ModelID() + ">", nil
	}}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("tool result"), nil }}
	check := func(id string, r model.Request) error {
		requests++
		if calls != requests {
			return fmt.Errorf("description resolved %d times for %d requests", calls, requests)
		}
		if r.Tools().Len() != 1 || r.Tools().At(0).Description() != "current <"+id+">" {
			return fmt.Errorf("roster=%+v", r.Tools())
		}
		sections, err := promptSections(r.SystemPrompt())
		if err != nil {
			return err
		}
		if !strings.Contains(sections["tools"], r.Tools().At(0).Description()) {
			return fmt.Errorf("prompt and roster disagree")
		}
		return nil
	}
	second := identifiedModel{id: "claude-test", generate: func(_ context.Context, r model.Request) (model.Response, error) {
		if err := check("claude-test", r); err != nil {
			return model.Response{}, err
		}
		if r.Messages().Len() != 4 || r.Messages().At(2).ToolCalls().At(0).Name() != "dynamic" || r.Messages().At(3).ToolResults().At(0).Data().String() != string(tool.Text("tool result")) {
			return model.Response{}, fmt.Errorf("history lost: %+v", r.Messages())
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	}}
	first := identifiedModel{id: "gpt-5-test", generate: func(_ context.Context, r model.Request) (model.Response, error) {
		if err := check("gpt-5-test", r); err != nil {
			return model.Response{}, err
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call", Name: "dynamic", Arguments: json.RawMessage(`{}`)})}}), StopReason: model.ToolCalls}, nil
	}}
	session, ctx := newPromptSession(t, t.TempDir(), sdk.Agent{Name: "agent", Parameters: agentctx.AgentParameters{Model: first}, Tools: []tool.Tool{dynamic}, Callbacks: sdk.AgentCallbacks{
		Configure: func(c sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
			if c.ModelCall == 2 {
				var m model.Model = second
				return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &m}}, nil
			}
			return sdk.AgentUpdate{}, nil
		},
		BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error { _, err := c.Request.TokenCount(c); return err }},
	}})
	// Inspect and reconfigure through the public recipe to exercise callback retention.
	recipe := session.Definition()
	if recipe.Tools[0].Definition().DescriptionCallback == nil {
		t.Fatal("recipe lost callback")
	}
	queued, err := session.Update(ctx, sdk.AgentUpdate{Tools: &recipe.Tools})
	if err != nil {
		t.Fatal(err)
	}
	updateTask, err := queued.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if updateTask != nil {
		t.Fatal("update scheduled a task")
	}
	updateTask, err = sdk.StartTaskForTest(session, "exercise descriptions")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := updateTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || requests != 2 {
		t.Fatalf("calls=%d requests=%d", calls, requests)
	}
}

func TestDescriptionErrorPreventsGeneration(t *testing.T) {
	failure := errors.New("bad description")
	generated := 0
	session, ctx := newPromptSession(t, t.TempDir(), sdk.Agent{Parameters: agentctx.AgentParameters{Model: identifiedModel{id: "test", generate: func(context.Context, model.Request) (model.Response, error) {
		generated++
		return model.Response{}, errors.New("unexpected generation")
	}}}, Tools: []tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "broken", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), DescriptionCallback: func(tool.DescriptionContext) (string, error) { return "", failure }}}}})
	run, err := sdk.StartTaskForTest(session, "go")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Wait(ctx); !errors.Is(err, failure) {
		t.Fatalf("error=%v", err)
	}
	if generated != 0 {
		t.Fatalf("generated %d times", generated)
	}
}

func TestDescriptionContextUsesEachAgentsModel(t *testing.T) {
	shared := tooltest.Fixture{Spec: tool.Definition{Name: "dynamic", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), DescriptionCallback: func(c tool.DescriptionContext) (string, error) {
		return c.Agent.Name + ":" + c.Agent.Parameters.Model.ModelID(), nil
	}}}
	client := func(name, id string) model.Model {
		return identifiedModel{id: id, generate: func(_ context.Context, r model.Request) (model.Response, error) {
			want := name + ":" + id
			sections, err := promptSections(r.SystemPrompt())
			if err != nil {
				return model.Response{}, err
			}
			if r.Tools().Len() == 0 || r.Tools().At(0).Description() != want || !strings.Contains(sections["tools"], want) {
				return model.Response{}, fmt.Errorf("wrong %s description: %+v", name, r.Tools())
			}
			return completion(name), nil
		}}
	}
	child := &sdk.Agent{Name: "child", Description: "Child agent", Parameters: agentctx.AgentParameters{Model: client("child", "claude")}, Tools: []tool.Tool{shared}}
	session, ctx := newPromptSession(t, t.TempDir(), sdk.Agent{Name: "root", Parameters: agentctx.AgentParameters{Model: client("root", "gpt-5")}, Tools: []tool.Tool{shared}, Subagents: []*sdk.Agent{child}})
	rootTask, err := sdk.StartTaskForTest(session, "go")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rootTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	_, childTask, err := sdk.SpawnForTest(session, "child", "go", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := childTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := session.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}
