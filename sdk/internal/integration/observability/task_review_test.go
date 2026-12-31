package observability_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestTaskEndContinuationIsOneRequestAndSnapshotsAreOwned(t *testing.T) {
	calls, hooks, starts, ends, counts := 0, 0, 0, 0, 0
	const guidance = "Inspect the remaining failure."
	const secondGuidance = "Validate the fix."
	checkRequest := func(req model.Request, call int) {
		t.Helper()
		has := testkit.RuntimeTextIn(req, guidance)
		hasSecond := testkit.RuntimeTextIn(req, secondGuidance)
		if has != (call >= 2) || hasSecond != (call >= 4) || !strings.Contains(req.SystemPrompt(), "baseline") || strings.Contains(req.SystemPrompt(), guidance) {
			t.Errorf("call %d retained continuation or system prompt changed: %s", call, req.SystemPrompt())
		}
		for _, msg := range req.Messages().All() {
			if msg.Text() == "mutated" {
				t.Error("request contains snapshot mutation")
			}
		}
	}
	m := testkit.CountingModel{ModelFunc: func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		checkRequest(req, calls)
		var r model.Response
		switch calls {
		case 1:
			r = testkit.Completion("candidate")
		case 2:
			r = testkit.Batch(testkit.Call("inspect", "noop"))
		case 3:
			r = testkit.Completion("second candidate")
		case 4:
			r = testkit.Completion("accepted")
		case 5:
			r = testkit.Completion("followup")
		default:
			return model.Response{}, errors.New("unexpected generation")
		}
		r.Usage = model.Usage{InputTokens: 2, OutputTokens: 3, TotalTokens: 5, ReasoningTokens: new(int64(1))}
		return r, nil
	}, Count: func(_ context.Context, req model.Request) (model.TokenCount, error) {
		counts++
		checkRequest(req, calls+1)
		return model.TokenCount{Known: true, Tokens: 7}, nil
	}}
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, SystemPrompt: "baseline"}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text("inspected"), nil
	}}}, Callbacks: sdk.AgentCallbacks{
		BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error { _, err := c.Request.TokenCount(c); return err }},
		ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
			hooks++
			wantCalls := calls
			if calls == 5 {
				wantCalls = 1
			}
			if c.Agent.ID == "" || c.Result.ModelCalls != wantCalls || c.Result.Text != c.Messages.At(c.Messages.Len()-1).Text() {
				t.Errorf("incomplete hook snapshot: %+v", c)
			}
			if hooks == 1 {
				if c.Result.Text != "candidate" || c.Result.Usage.TotalTokens != 5 {
					t.Errorf("candidate result: %+v", c.Result)
				}
				edited := c.Messages.At(0).Input()
				edited.Text = "mutated"
				c.Agent.Name = "mutated"
				*c.Result.Usage.ReasoningTokens = 999
				text := guidance
				return sdk.TaskReviewDecision{Continue: true, Feedback: text}, nil
			}
			if hooks == 2 {
				text := secondGuidance
				return sdk.TaskReviewDecision{Continue: true, Feedback: text}, nil
			}
			return sdk.TaskReviewDecision{}, nil
		},
	}}, testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
		if c.Event.Kind == "task_start" {
			starts++
		}
		if c.Event.Kind == "task_end" {
			ends++
		}
	}}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := s.Start("start"); err != nil {
		t.Fatal(err)
	}
	result, err := s.Wait(ctx)
	if err != nil || result.Text != "accepted" || result.ModelCalls != 4 || result.ToolCalls != 1 || result.Usage.TotalTokens != 20 || *result.Usage.ReasoningTokens != 4 || hooks != 3 || starts != 1 || ends != 1 {
		t.Fatalf("task: %+v err=%v hooks=%d starts=%d ends=%d", result, err, hooks, starts, ends)
	}
	if err := s.Start("followup"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if counts != 5 || calls != 5 || hooks != 4 {
		t.Fatalf("calls=%d counts=%d hooks=%d", calls, counts, hooks)
	}
	var controls []sdk.ContextMessage
	for _, message := range s.ContextWindow().All() {
		if message.Kind == sdk.RuntimeContinuationKind {
			controls = append(controls, message)
		}
		if message.Message.Text() == "mutated" {
			t.Fatal("callback mutated history")
		}
	}
	if len(controls) != 2 || !controls[0].Runtime.RunScoped() || controls[0].Runtime.ModelCall != 2 || !controls[1].Runtime.RunScoped() || controls[1].Runtime.ModelCall != 4 {
		t.Fatalf("incorrect continuation scope: %+v", controls)
	}
}

func TestRunEndDecisionsAndLimits(t *testing.T) {
	failure := errors.New("end policy failed")
	for _, test := range []struct {
		name      string
		decision  sdk.TaskReviewDecision
		failure   error
		cancel    bool
		budget    int
		wantCalls int
		wantErr   error
	}{
		{name: "allow at limit", budget: 1, wantCalls: 1},
		{name: "empty denial", decision: sdk.TaskReviewDecision{Continue: true}, budget: 2, wantCalls: 2},
		{name: "denial exhausts budget", decision: sdk.TaskReviewDecision{Continue: true, Feedback: "continue"}, budget: 1, wantCalls: 1, wantErr: sdk.ErrModelCallLimit},
		{name: "callback error", failure: failure, budget: 2, wantCalls: 1, wantErr: failure},
		{name: "callback cancellation", cancel: true, budget: 2, wantCalls: 1, wantErr: context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls, hooks := 0, 0
			backend, cancelBackend := context.WithCancel(t.Context())
			defer cancelBackend()
			s, err := sdk.NewSession(backend, &sdk.Agent{Parameters: agentctx.AgentParameters{MaxModelCalls: test.budget, Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 2 && !testkit.RuntimeTextIn(r, "Continue the current run.") {
					t.Errorf("empty denial not supplied: %s", r.SystemPrompt())
				}
				return testkit.Completion("candidate"), nil
			})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
				hooks++
				if test.cancel {
					cancelBackend()
				}
				if hooks > 1 {
					return sdk.TaskReviewDecision{}, nil
				}
				return test.decision, test.failure
			}}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			if err := s.Start("start"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			result, err := s.Wait(ctx)
			if !errors.Is(err, test.wantErr) || calls != test.wantCalls {
				t.Fatalf("result=%+v err=%v calls=%d", result, err, calls)
			}
			if err != nil && result.Text != "" {
				t.Fatalf("rejected candidate published: %+v", result)
			}
		})
	}
}

func TestTaskEndGateBypassesTerminalFailures(t *testing.T) {
	for _, reason := range []model.StopReason{model.OutputLimit, model.Refusal, model.Blocked, "unknown"} {
		t.Run(string(reason), func(t *testing.T) {
			hooks := 0
			s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
				r := testkit.Completion("candidate")
				r.StopReason = reason
				return r, nil
			})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
				hooks++
				return sdk.TaskReviewDecision{}, nil
			}}})
			if err := s.Start("start"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Wait(t.Context()); err == nil || hooks != 0 {
				t.Fatalf("err=%v hooks=%d", err, hooks)
			}
		})
	}
}

func TestTaskEndCallbackUpdateAndRemoval(t *testing.T) {
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}})
	calls := 0
	callback := sdk.ReviewTaskResultCallback(func(sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
		calls++
		return sdk.TaskReviewDecision{}, nil
	})
	if err := testkit.WaitUpdate(s, t.Context(), sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{ReviewTaskResult: &callback}}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("idle update invoked completion callback")
	}
	if err := s.Start("exercise callback"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.Definition().Callbacks.ReviewTaskResult == nil {
		t.Fatal("callback update lost")
	}
	callback = nil
	if err := testkit.WaitUpdate(s, t.Context(), sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{ReviewTaskResult: &callback}}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.Definition().Callbacks.ReviewTaskResult != nil {
		t.Fatal("callback removal failed")
	}
}
