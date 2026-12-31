package observability_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

type promptBehavior struct {
	mode  atomic.Int32
	calls atomic.Int32
	t     *testing.T
}

func (b *promptBehavior) SystemPrompt(pc sdk.PromptContext) (string, error) {
	b.calls.Add(1)
	if pc.Agent.Session.ID == "" || pc.Agent.ID == "" || pc.Agent.Name != "reviewer" || pc.Agent.Parameters.MaxModelCalls != 32 || pc.ModelCall != int(b.calls.Load()) {
		b.t.Error("missing callback context")
	}
	if pc.Messages.At(0).Role() != model.User {
		b.t.Error("start was not a user message")
	}
	// Mutating callback snapshots must not alter the provider request or transcript.
	edited := pc.Messages.At(0).Input()
	edited.Text = "mutated"
	if pc.Messages.Len() > 1 {
		callInput := pc.Messages.At(1).ToolCalls().At(0).Input()
		callInput.Arguments[0] = '['
	}
	if b.mode.Load() == 0 {
		return "inspect", nil
	}
	return "summarize", nil
}

var _ sdk.SystemPromptCallback = (&promptBehavior{}).SystemPrompt

func TestDynamicPromptCallbackAndSnapshots(t *testing.T) {
	behavior := &promptBehavior{t: t}
	var step atomic.Int32
	s := testkit.MustSession(t, sdk.Agent{
		Name:      "reviewer",
		Callbacks: sdk.AgentCallbacks{SystemPrompt: behavior.SystemPrompt},

		Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("change_mode"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			behavior.mode.Store(1)
			return tool.Text("changed"), nil
		}}}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
			n := step.Add(1)
			if req.Messages().At(0).Text() != "review" {
				t.Error("callback modified request")
			}
			if n == 1 {
				if !strings.Contains(req.SystemPrompt(), "<system-prompt>\ninspect\n</system-prompt>") {
					t.Error("initial prompt")
				}
				return testkit.Batch(testkit.Call("1", "change_mode")), nil
			}
			if !strings.Contains(req.SystemPrompt(), "<system-prompt>\nsummarize\n</system-prompt>") || req.Messages().At(1).ToolCalls().At(0).Arguments().String() != "{}" {
				t.Error("updated prompt or snapshot isolation")
			}
			return testkit.Completion("done"), nil
		})},
	})
	if _, err := testkit.Run(s, context.Background(), "review"); err != nil {
		t.Fatal(err)
	}
	if behavior.calls.Load() != 2 || s.History().Len() != 4 {
		t.Fatal("callback count or accumulated prompt messages")
	}
}

func TestPromptErrorsAndCancellationPreventProviderCall(t *testing.T) {
	failure := errors.New("prompt failed")
	for _, cancelPrompt := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "cancel"}[cancelPrompt], func(t *testing.T) {
			entered := make(chan struct{})
			var providerCalls atomic.Int32
			s := testkit.MustSession(t, sdk.Agent{

				Callbacks: sdk.AgentCallbacks{SystemPrompt: func(ctx sdk.PromptContext) (string, error) {
					if cancelPrompt {
						close(entered)
						<-ctx.Done()
						return "ignored", nil
					}
					return "", failure
				}}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
					providerCalls.Add(1)
					return testkit.Completion("unexpected"), nil
				})},
			})
			if err := s.Start("task"); err != nil {
				t.Fatal(err)
			}
			want := failure
			if cancelPrompt {
				testkit.AwaitSignal(t, entered, "provider entry")
				s.Stop()
				want = context.Canceled
			}
			result, err := s.Wait(context.Background())
			if !errors.Is(err, want) || providerCalls.Load() != 0 || result.ModelCalls != 0 {
				t.Fatalf("prompt failure: %+v %v", result, err)
			}
			expectedStatus := sdk.AgentFailed
			if cancelPrompt {
				expectedStatus = sdk.AgentStopped
			}
			if s.History().Len() != 1 || s.Snapshot().Status != expectedStatus {
				t.Fatal("failed agent not retained")
			}
			if !cancelPrompt {
				if err = s.Start("retry"); !errors.Is(err, sdk.ErrAgentFailed) {
					t.Fatal("unsafe failed transcript resumed")
				}
			}
		})
	}
}
