package toolworker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

type scriptedWorkerModel func(context.Context, model.Request) (model.Response, error)

func (scriptedWorkerModel) ModelID() string { return "worker-background-test" }
func (f scriptedWorkerModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

func TestSDKRemoteModelChoiceBackgroundAndDescriptions(t *testing.T) {
	entered, release, launched := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var remoteCalls, localCalls, descriptions, modelCalls atomic.Int32
	workerTool := echoTool(func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
		remoteCalls.Add(1)
		var fields map[string]any
		if err := json.Unmarshal(args, &fields); err != nil {
			return nil, err
		}
		if len(fields) != 1 || fields["text"] != "work" {
			return nil, fmt.Errorf("scheduling arguments crossed worker boundary: %s", args)
		}
		if c.Work != nil || c.Agent != nil {
			return nil, fmt.Errorf("host runtime crossed worker boundary")
		}
		close(entered)
		select {
		case <-release:
			return tool.Text("result-from-worker"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}).(testTool)
	workerTool.spec.DescriptionCallback = func(tool.DescriptionContext) (string, error) {
		return "", fmt.Errorf("worker description callback must not run")
	}
	local := echoTool(func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		localCalls.Add(1)
		return nil, fmt.Errorf("local implementation ran")
	}).(testTool)
	local.spec.DescriptionCallback = func(c tool.DescriptionContext) (string, error) {
		if c.Agent == nil {
			return "", fmt.Errorf("missing host agent description context")
		}
		descriptions.Add(1)
		return "Application-owned dynamic guidance", nil
	}
	scheduled, err := tool.WithExecution(local, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	endpoint, pki := fixture(t, []tool.Tool{workerTool}, Limits{})
	client := dial(t, endpoint, pki.client, []tool.Tool{scheduled})
	scripted := scriptedWorkerModel(func(ctx context.Context, r model.Request) (model.Response, error) {
		if r.Tools().Len() != 1 || r.Tools().At(0).Description() != "Application-owned dynamic guidance" {
			return model.Response{}, fmt.Errorf("dynamic host guidance lost")
		}
		switch modelCalls.Add(1) {
		case 1:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "launch", Name: "echo", Arguments: json.RawMessage(`{"text":"work","background":true}`)})}}), StopReason: model.ToolCalls}, nil
		case 2:
			select {
			case <-entered:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
			found := false
			for _, message := range r.Messages().All() {
				for _, result := range message.ToolResults().All() {
					if result.HasWork() && result.Work().Kind == work.ToolKind && result.Work().Status == work.Running {
						found = true
					}
				}
			}
			if !found {
				return model.Response{}, fmt.Errorf("SDK did not return running background handle")
			}
			close(launched)
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "launched"}), StopReason: model.Complete}, nil
		case 3:
			found := false
			for _, message := range r.Messages().All() {
				if strings.Contains(message.Text(), "<background-result") && strings.Contains(message.Text(), "result-from-worker") {
					found = true
				}
			}
			if !found {
				return model.Response{}, fmt.Errorf("remote completion not delivered to model")
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
		default:
			return model.Response{}, fmt.Errorf("unexpected extra model request")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: scripted}, Tools: client.Tools()}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := session.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	if err := session.Start("Run remotely in the background"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-launched:
	case <-ctx.Done():
		t.Fatal("SDK never received background handle", ctx.Err())
	}
	close(release)
	result, err := session.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "done" || modelCalls.Load() != 3 || descriptions.Load() != 3 || remoteCalls.Load() != 1 || localCalls.Load() != 0 {
		t.Fatalf("result=%q models=%d descriptions=%d remote=%d local=%d", result.Text, modelCalls.Load(), descriptions.Load(), remoteCalls.Load(), localCalls.Load())
	}
}
