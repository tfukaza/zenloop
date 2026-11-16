package sdk_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestToolArgumentsCannotMutateConversation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const original = `{"value":1}`
	mutated, release := make(chan struct{}), make(chan struct{})
	var arguments json.RawMessage
	step := 0
	session := mustSession(t, sdk.Agent{

		Tools: []tool.Tool{tooltest.Fixture{
			Spec: spec("mutate"),
			Fn: func(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
				arguments = args
				copy(args, `{"value":9}`)
				close(mutated)
				select {
				case <-release:
					return tool.Text("done"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}}, Parameters: agentctx.AgentParameters{MaxModelCalls: 2,
			Model: modelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
				step++
				switch step {
				case 1:
					if request.Messages().Len() != 1 || request.Messages().At(0).Text() != "task" {
						t.Errorf("initial conversation: %+v", request.Messages())
					}
					return batch(model.NewToolCall(model.ToolCallInput{ID: "edit-arguments", Name: "mutate", Arguments: json.RawMessage(original)})), nil
				case 2:
					if request.Messages().Len() != 3 || request.Messages().At(1).ToolCalls().Len() != 1 {
						t.Errorf("follow-up conversation: %+v", request.Messages())
						return completion("done"), nil
					}
					if got := request.Messages().At(1).ToolCalls().At(0).Arguments().String(); got != original {
						t.Errorf("tool changed next request arguments: %s", got)
					}
					results := request.Messages().At(2).ToolResults()
					if results.Len() != 1 || results.At(0).CallID() != request.Messages().At(1).ToolCalls().At(0).ID() || request.Messages().At(1).ToolCalls().At(0).ProviderID() != "edit-arguments" || results.At(0).Name() != "mutate" || (results.At(0).HasError()) || resultText(results.At(0)) != "done" {
						t.Errorf("tool result: %+v", results)
					}
				default:
					t.Errorf("unexpected model call %d", step)
				}
				return completion("done"), nil
			})},
	})
	run, err := sdk.StartTaskForTest(session, "task")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(run.Cancel)
	awaitSignal(t, mutated, "tool argument mutation")
	history := session.History()
	if history.Len() != 2 || history.At(1).ToolCalls().Len() != 1 {
		t.Fatalf("active conversation: %+v", history)
	}
	if got := history.At(1).ToolCalls().At(0).Arguments().String(); got != original {
		t.Errorf("tool changed active history arguments: %s", got)
	}
	close(release)
	if _, err := run.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	copy(arguments, `{"value":7}`)
	if got := session.History().At(1).ToolCalls().At(0).Arguments().String(); got != original {
		t.Errorf("retained tool arguments changed history after completion: %s", got)
	}
	if step != 2 {
		t.Errorf("model calls: got %d, want 2", step)
	}
}
