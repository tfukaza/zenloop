package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type taskEndCountingModel struct {
	modelFunc
	count func(context.Context, model.Request) (model.TokenCount, error)
}

func (m taskEndCountingModel) CountInputTokens(ctx context.Context, req model.Request) (model.TokenCount, error) {
	return m.count(ctx, req)
}

func TestTaskEndContinuationIsOneRequestAndSnapshotsAreOwned(t *testing.T) {
	calls, hooks, starts, ends, counts := 0, 0, 0, 0, 0
	const guidance = "Inspect the remaining failure."
	const secondGuidance = "Validate the fix."
	checkRequest := func(req model.Request, call int) {
		t.Helper()
		has := strings.Contains(req.SystemPrompt(), "<task-continuation>\n"+guidance+"\n</task-continuation>")
		hasSecond := strings.Contains(req.SystemPrompt(), "<task-continuation>\n"+secondGuidance+"\n</task-continuation>")
		if has != (call == 2) || hasSecond != (call == 4) || !strings.Contains(req.SystemPrompt(), "baseline") {
			t.Errorf("call %d system prompt: %s", call, req.SystemPrompt())
		}
		for _, msg := range req.Messages().All() {
			if strings.Contains(msg.Text(), guidance) || strings.Contains(msg.Text(), secondGuidance) || msg.Text() == "mutated" {
				t.Errorf("request contains temporary guidance or snapshot mutation: %+v", msg)
			}
		}
	}
	m := taskEndCountingModel{modelFunc: func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		checkRequest(req, calls)
		var r model.Response
		switch calls {
		case 1:
			r = completion("candidate")
		case 2:
			r = batch(call("inspect", "noop"))
		case 3:
			r = completion("second candidate")
		case 4:
			r = completion("accepted")
		case 5:
			r = completion("followup")
		default:
			return model.Response{}, errors.New("unexpected generation")
		}
		r.Usage = model.Usage{InputTokens: 2, OutputTokens: 3, TotalTokens: 5, ReasoningTokens: new(int64(1))}
		return r, nil
	}, count: func(_ context.Context, req model.Request) (model.TokenCount, error) {
		counts++
		checkRequest(req, calls+1)
		return model.TokenCount{Known: true, Tokens: 7}, nil
	}}
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, SystemPrompt: "baseline"}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text("inspected"), nil
	}}}, Callbacks: sdk.AgentCallbacks{
		BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error { _, err := c.Request.TokenCount(c); return err }},
		ReviewTaskResult: func(c sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
			hooks++
			wantCalls := calls
			if calls == 5 {
				wantCalls = 1
			}
			if c.TaskID == "" || c.Agent.ID == "" || c.Result.ModelCalls != wantCalls || c.Result.Text != c.Messages.At(c.Messages.Len()-1).Text() {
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
				return sdk.TaskEndDecision{Continue: true, Feedback: text}, nil
			}
			if hooks == 2 {
				text := secondGuidance
				return sdk.TaskEndDecision{Continue: true, Feedback: text}, nil
			}
			return sdk.TaskEndDecision{}, nil
		},
	}}, traceEvents(t, []func(traceObservation){func(c traceObservation) {
		if c.Event.Kind == "task_start" {
			starts++
		}
		if c.Event.Kind == "task_end" {
			ends++
		}
	}}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	task, err := sdk.StartTaskForTest(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(ctx)
	if err != nil || result.Text != "accepted" || result.ModelCalls != 4 || result.ToolCalls != 1 || result.Usage.TotalTokens != 20 || *result.Usage.ReasoningTokens != 4 || hooks != 3 || starts != 1 || ends != 1 {
		t.Fatalf("task: %+v err=%v hooks=%d starts=%d ends=%d", result, err, hooks, starts, ends)
	}
	next, err := sdk.StartTaskForTest(s, "followup")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if counts != 5 || calls != 5 || hooks != 4 {
		t.Fatalf("calls=%d counts=%d hooks=%d", calls, counts, hooks)
	}
	for _, msg := range s.History().All() {
		if strings.Contains(msg.Text(), guidance) || strings.Contains(msg.Text(), secondGuidance) || msg.Text() == "mutated" {
			t.Fatalf("retained temporary text: %+v", msg)
		}
	}
}

func TestTaskEndDecisionsAndLimits(t *testing.T) {
	failure := errors.New("end policy failed")
	for _, test := range []struct {
		name      string
		decision  sdk.TaskEndDecision
		failure   error
		cancel    bool
		budget    int
		wantCalls int
		wantErr   error
	}{
		{name: "allow at limit", budget: 1, wantCalls: 1},
		{name: "empty denial", decision: sdk.TaskEndDecision{Continue: true}, budget: 2, wantCalls: 2},
		{name: "denial exhausts budget", decision: sdk.TaskEndDecision{Continue: true, Feedback: "continue"}, budget: 1, wantCalls: 1, wantErr: sdk.ErrModelCallLimit},
		{name: "callback error", failure: failure, budget: 2, wantCalls: 1, wantErr: failure},
		{name: "callback cancellation", cancel: true, budget: 2, wantCalls: 1, wantErr: context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls, hooks := 0, 0
			backend, cancelBackend := context.WithCancel(t.Context())
			defer cancelBackend()
			s, err := sdk.NewSession(backend, &sdk.Agent{Parameters: agentctx.AgentParameters{MaxModelCalls: test.budget, Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 2 && !strings.Contains(r.SystemPrompt(), "<task-continuation>\n\n</task-continuation>") {
					t.Errorf("empty denial not supplied: %s", r.SystemPrompt())
				}
				return completion("candidate"), nil
			})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
				hooks++
				if test.cancel {
					cancelBackend()
				}
				if hooks > 1 {
					return sdk.TaskEndDecision{}, nil
				}
				return test.decision, test.failure
			}}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			task, err := sdk.StartTaskForTest(s, "start")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			result, err := task.Wait(ctx)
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
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
				r := completion("candidate")
				r.StopReason = reason
				return r, nil
			})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) { hooks++; return sdk.TaskEndDecision{}, nil }}})
			task, err := sdk.StartTaskForTest(s, "start")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = task.Wait(t.Context()); err == nil || hooks != 0 {
				t.Fatalf("err=%v hooks=%d", err, hooks)
			}
		})
	}
}

func TestTaskEndRechecksOperationsSubmittedByHook(t *testing.T) {
	for _, deny := range []bool{false, true} {
		t.Run(map[bool]string{false: "allow", true: "deny"}[deny], func(t *testing.T) {
			calls, hooks := 0, 0
			var s *sdk.Session
			var handle *sdk.OperationHandle
			s = mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 2 && r.Messages().At(r.Messages().Len()-1).Text() != "queued during hook" {
					t.Errorf("queued operation missing: %+v", r.Messages())
				}
				if calls > 2 {
					return model.Response{}, errors.New("unexpected inference")
				}
				return completion("answer"), nil
			})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
				hooks++
				if hooks == 1 {
					text := "queued during hook"
					var err error
					handle, err = s.Submit(c, sdk.Operation{Message: &text, Urgency: messaging.Normal})
					if err != nil {
						return sdk.TaskEndDecision{}, err
					}
					if deny {
						reason := "continue"
						return sdk.TaskEndDecision{Continue: true, Feedback: reason}, nil
					}
				}
				return sdk.TaskEndDecision{}, nil
			}}})
			task, err := sdk.StartTaskForTest(s, "start")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			result, err := task.Wait(ctx)
			if err != nil || calls != 2 || hooks != 2 || result.ModelCalls != 2 {
				t.Fatalf("result=%+v err=%v calls=%d hooks=%d", result, err, calls, hooks)
			}
			applied, err := handle.Wait(ctx)
			if err != nil || applied != task {
				t.Fatalf("operation task=%v want=%v err=%v", applied, task, err)
			}
		})
	}
}

func TestTaskEndWaitsForBoundedBacklogAndInvalidOperations(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	calls, hooks := 0, 0
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		calls++
		if calls == 1 {
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
		} else if calls > 4 {
			return model.Response{}, errors.New("unexpected inference")
		} else if r.Messages().At(r.Messages().Len()-1).Text() != []string{"one", "two", "three"}[calls-2] {
			t.Errorf("call %d backlog: %+v", calls, r.Messages())
		}
		return completion("answer"), nil
	})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskEndContext) (sdk.TaskEndDecision, error) {
		hooks++
		if c.Result.ModelCalls != 4 {
			t.Errorf("hook ran before backlog exhausted: %+v", c.Result)
		}
		return sdk.TaskEndDecision{}, nil
	}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), QueueLimits: sdk.QueueLimits{BatchSize: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	task, err := sdk.StartTaskForTest(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "model entry")
	bad := -1
	invalid, err := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{MaxConcurrentTools: &bad}})
	if err != nil {
		t.Fatal(err)
	}
	var handles []*sdk.OperationHandle
	for _, text := range []string{"one", "two", "three"} {
		h, err := s.Submit(ctx, sdk.Operation{Message: &text, Urgency: messaging.Normal})
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, h)
	}
	close(release)
	result, err := task.Wait(ctx)
	if err != nil || result.ModelCalls != 4 || hooks != 1 {
		t.Fatalf("result=%+v err=%v hooks=%d", result, err, hooks)
	}
	if _, err = invalid.Wait(ctx); err == nil {
		t.Fatal("invalid update accepted")
	}
	for _, h := range handles {
		applied, err := h.Wait(ctx)
		if err != nil || applied != task {
			t.Fatalf("backlog task=%v want=%v err=%v", applied, task, err)
		}
	}
}

func TestTaskEndCallbackUpdateAndRemoval(t *testing.T) {
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}})
	calls := 0
	callback := sdk.ReviewTaskResultCallback(func(sdk.TaskEndContext) (sdk.TaskEndDecision, error) { calls++; return sdk.TaskEndDecision{}, nil })
	if err := waitUpdate(s, t.Context(), sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{ReviewTaskResult: &callback}}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("idle update invoked completion callback")
	}
	task, err := sdk.StartTaskForTest(s, "exercise callback")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.Definition().Callbacks.ReviewTaskResult == nil {
		t.Fatal("callback update lost")
	}
	callback = nil
	if err := waitUpdate(s, t.Context(), sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{ReviewTaskResult: &callback}}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.Definition().Callbacks.ReviewTaskResult != nil {
		t.Fatal("callback removal failed")
	}
}
