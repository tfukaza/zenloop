package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestHostForkHasIndependentHistoryAndStartsExplicitly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	agent := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		last := req.Messages().At(req.Messages().Len() - 1).Text()
		return completion("answer to " + last), nil
	})}})
	run := func(agent *sdk.Session, input string) {
		t.Helper()
		task, err := agent.StartInputTask(sdk.UserMessage{Text: input})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := task.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run(agent, "original")
	fork, err := agent.Fork()
	if err != nil {
		t.Fatal(err)
	}
	if fork.ID() == agent.ID() || fork.Snapshot().ParentID != agent.ID() || fork.History().Len() != 2 {
		t.Fatal("fork did not inherit conversation under a new identity")
	}
	run(agent, "parent follow-up")
	if fork.History().Len() != 2 {
		t.Fatal("parent assignment changed or started the idle fork")
	}
	if err := fork.EditContext(ctx, func(edit sdk.ContextEditContext) error {
		_, err := edit.Editor.AppendUser("fork-only edit")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	run(fork, "child follow-up")
	if fork.History().Len() != 5 || fork.History().At(2).Text() != "fork-only edit" ||
		agent.History().At(2).Text() != "parent follow-up" {
		t.Fatal("fork and parent histories did not diverge independently")
	}
}

func TestModelForkUsesCompleteToolBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	fixture := tooltest.Fixture{Spec: spec("echo")}
	agent := mustSession(t, sdk.Agent{Tools: []tool.Tool{fixture, sdk.ForkAgentTool()}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		msg := req.Messages()
		if msg.At(msg.Len()-1).Text() == "child assignment" {
			if msg.Len() != 4 || msg.At(1).ToolCalls().At(0).Name() != "echo" ||
				msg.At(2).ToolResults().At(0).Name() != "echo" {
				return model.Response{}, errors.New("fork did not end at the complete tool batch")
			}
			return completion("fork result"), nil
		}
		switch msg.Len() {
		case 1:
			return batch(forkTestCall("earlier", "echo", "{}")), nil
		case 3:
			return batch(forkTestCall("fork", "fork_agent", `{"instruction":"child assignment"}`), forkTestCall("sibling", "echo", "{}")), nil
		default:
			return completion("parent result"), nil
		}
	})}})
	if err := agent.Start("parent assignment"); err != nil {
		t.Fatal(err)
	}
	if err := agent.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	agents := agent.Agents()
	if len(agents) != 2 {
		t.Fatalf("expected a fork, got %+v", agents)
	}
	child, ok := agent.Agent(agents[1].ID)
	if !ok || child.History().Len() != 5 || child.History().At(4).Text() != "fork result" {
		if !ok {
			t.Fatal("missing child")
		}
		for _, task := range child.Tasks() {
			result, err := task.Wait(ctx)
			t.Logf("task=%+v error=%v", result, err)
		}
		for _, message := range child.History().All() {
			t.Logf("message %s %q", message.Role(), message.Text())
		}
		t.Fatal("fork did not finish from the expected history")
	}
	parent := agent.History()
	if parent.At(4).ToolResults().Len() != 2 || parent.At(4).ToolResults().At(1).Name() != "echo" {
		t.Fatal("parent lost tool results")
	}
}

func TestForkCheckpointFailureLeavesNoChild(t *testing.T) {
	want := errors.New("failed fork checkpoint")
	root, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("unexpected inference")
		return completion("unexpected"), nil
	})}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(c sdk.Checkpoint) error {
		if len(c.CreatedAgents) != 0 {
			return want
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close(context.Background())
	child, err := root.Fork()
	if child != nil || !errors.Is(err, want) || len(root.Agents()) != 1 {
		t.Fatalf("fork checkpoint failure published child or was lost: %v, %v", child, err)
	}
}

func forkTestCall(id, name, args string) model.ToolCall {
	return model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: json.RawMessage(args)})
}
