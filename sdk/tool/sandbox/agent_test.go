package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

type scriptedModel func(context.Context, model.Request) (model.Response, error)

func (scriptedModel) ModelID() string { return "test" }

func (m scriptedModel) Generate(c context.Context, r model.Request) (model.Response, error) {
	return m(c, r)
}

func TestAgentDiscoversSchemaAndReceivesStructuredResult(t *testing.T) {
	pythonAvailable(t)
	type output struct {
		Value int64 `json:"value"`
	}
	lookup, err := tooltest.New("lookup", "lookup", func(tool.Context, struct{}) (output, error) { return output{9007199254740993}, nil })
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{lookup}})
	if err != nil {
		t.Fatal(err)
	}
	step := 0
	fake := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		if step == 1 {
			guidance := html.UnescapeString(r.SystemPrompt())
			if !strings.Contains(guidance, `"name":"lookup"`) || !strings.Contains(guidance, `"output_schema":{"additionalProperties":false,"properties":{"value":`) {
				return model.Response{}, fmt.Errorf("tool return declaration missing from actual request")
			}
			args, _ := json.Marshal(map[string]string{"code": `from zenloop_tools import tools; print(tools.call("lookup",{})["value"])`})
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "code", Name: "execute_code", Arguments: args})}}), StopReason: model.ToolCalls}, nil
		}
		if step != 2 {
			return model.Response{}, fmt.Errorf("unexpected model call")
		}
		if r.Messages().Len() != 3 || r.Messages().At(2).ToolResults().Len() != 1 {
			return model.Response{}, fmt.Errorf("unexpected history")
		}
		result := r.Messages().At(2).ToolResults().At(0)
		var out builtin.ShellOutput
		if result.HasError() || result.Data().Decode(&out) != nil || out.Stdout != "9007199254740993\n" || out.ExitCode != 0 {
			return model.Response{}, fmt.Errorf("incorrect structured result: %+v", result)
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	session, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: fake, MaxConcurrentTools: 1}, Tools: []tool.Tool{e.CodeTool()}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.WithoutCancel(ctx))
	err = session.Start("lookup")
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.Wait(ctx)
	if err != nil || result.Text != "done" || step != 2 {
		t.Fatalf("%+v %v calls=%d", result, err, step)
	}
}
