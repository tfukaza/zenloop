package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestOperationLanesAndBackgroundTaskBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	calls := 0
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		calls++
		joined := ""
		for _, m := range r.Messages().All() {
			joined += m.Text()
		}
		switch calls {
		case 1:
			return testkit.Batch(testkit.Call("work", "work")), nil
		case 2:
			if r.Messages().Len() < 4 || r.Messages().At(2).Role() != model.Tool || r.Messages().At(3).Text() != "urgent" || strings.Contains(joined, "normal") || strings.Contains(joined, "background payload") {
				t.Errorf("mid-task delivery: %+v", r.Messages())
			}
		case 3:
			if !strings.Contains(joined, "normal") || !strings.Contains(joined, "[Background tool job completed]\nbackground payload") {
				t.Errorf("missing normal deliveries: %+v", r.Messages())
			}
		default:
			t.Errorf("unexpected inference %d", calls)
		}
		return testkit.Completion("done"), nil
	})}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("work"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		close(entered)
		select {
		case <-release:
			return tool.Text("tool result"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}}})
	first, err := startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "tool entry")
	normal, urgent := "normal", "urgent"
	n, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: normal}, Urgency: messaging.Normal})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Submit(ctx, sdk.Operation{Completion: &sdk.BackgroundCompletion{Kind: "tool", ID: "job", Text: "background payload"}, Urgency: messaging.Urgent})
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: urgent}})
	if err != nil {
		t.Fatal(err)
	}
	urgent = "mutated"
	close(release)
	utErr := u.Wait(ctx)
	ut := s.CurrentRunForTest()
	err = utErr
	if err != nil || ut != first {
		t.Fatalf("urgent task: %v %v", ut, err)
	}
	ntErr := n.Wait(ctx)
	nt := s.CurrentRunForTest()
	err = ntErr
	if err != nil || nt != first {
		t.Fatalf("normal task: %v %v", nt, err)
	}
	btErr := b.Wait(ctx)
	bt := s.CurrentRunForTest()
	err = btErr
	if err != nil || bt != nt {
		t.Fatalf("completion task: %v %v", bt, err)
	}
	if _, err = nt.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("calls=%d", calls)
	}
}

func TestQueueBacklogAfterEditingAndInvalidPatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	calls := 0
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if got := r.Messages().At(r.Messages().Len() - 1).Text(); got != []string{"one", "two", "three"}[calls-1] {
			t.Errorf("delivery %d: %q", calls, got)
		}
		return testkit.Completion("done"), nil
	})}}, sdk.SessionConfig{WorkingDir: t.TempDir(), QueueLimits: sdk.QueueLimits{MaxPending: 4, BatchSize: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	var handles []*sdk.OperationHandle
	err = s.EditContext(ctx, func(sdk.ContextEditContext) error {
		bad := -1
		h, err := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{MaxConcurrentTools: &bad}})
		if err != nil {
			return err
		}
		handles = append(handles, h)
		for _, text := range []string{"one", "two", "three"} {
			h, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: text}, Urgency: messaging.Normal})
			if err != nil {
				return err
			}
			handles = append(handles, h)
		}
		extra := "overflow"
		if _, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: extra}}); !errors.Is(err, messaging.ErrFull) {
			t.Errorf("overflow: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = handles[0].Wait(ctx); err == nil {
		t.Fatal("invalid patch applied")
	}
	var previous *sdk.TestRun
	for _, h := range handles[1:] {
		taskErr := h.Wait(ctx)
		task := s.CurrentRunForTest()
		err = taskErr
		if err != nil {
			t.Fatal(err)
		}
		if previous != nil && task != previous {
			t.Error("backlog did not continue in the same task")
		}
		previous = task
		if _, err = task.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 {
		t.Fatalf("calls=%d, invalid patch inferred or backlog lost", calls)
	}
}

func TestPendingHandleCancellationAndTaskFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	failure := errors.New("provider failed")
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		close(entered)
		select {
		case <-release:
			return model.Response{}, failure
		case <-c.Done():
			return model.Response{}, c.Err()
		}
	})}})
	first, err := startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "model entry")
	h, err := s.Submit(ctx, sdk.Operation{Completion: &sdk.BackgroundCompletion{ID: "job", Text: "done"}})
	if err != nil {
		t.Fatal(err)
	}
	wait, cancelWait := context.WithCancel(ctx)
	cancelWait()
	if err = h.Wait(wait); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait: %v", err)
	}
	close(release)
	if _, err = first.Wait(ctx); !errors.Is(err, failure) {
		t.Fatalf("task: %v", err)
	}
	if err = h.Wait(ctx); !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("pending: %v", err)
	}
	if _, err = s.Update(ctx, sdk.AgentUpdate{}); !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("failed admission: %v", err)
	}
}

func TestBrokerDeliveryUsesTaskAndTurnBoundaries(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	broker, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 4, MaxChannels: 32, MaxPendingMessages: 20, MaxPendingBytes: 10000, MaxInboxMessages: 20, MaxInboxBytes: 10000, MaxMessageBytes: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close(context.Background()) })
	sender, err := broker.Register(ctx, "sender")
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	calls, endCalls := 0, 0
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		calls++
		text := ""
		for _, m := range r.Messages().All() {
			text += m.Text()
		}
		switch calls {
		case 1:
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
			return testkit.Batch(testkit.Call("noop", "noop")), nil
		case 2:
			if !strings.Contains(string(text), "urgent broker") || strings.Contains(string(text), "normal broker") {
				t.Errorf("urgent delivery: %+v", r.Messages())
			}
		case 3:
			if !strings.Contains(string(text), "normal broker") {
				t.Errorf("normal delivery: %+v", r.Messages())
			}
			close(done)
		default:
			t.Errorf("unexpected inference %d", calls)
		}
		return testkit.Completion("done"), nil
	})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
		endCalls++
		if c.Result.ModelCalls != 3 {
			t.Errorf("hook called with broker work pending: %+v", c.Result)
		}
		return sdk.TaskReviewDecision{}, nil
	}}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text("ok"), nil
	}}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	_, err = startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "model entry")
	to := s.ID()
	if _, err = sender.Send(ctx, to, messaging.Outgoing{Body: "normal broker", Urgency: messaging.Normal}); err != nil {
		t.Fatal(err)
	}
	if _, err = sender.Send(ctx, to, messaging.Outgoing{Body: "urgent broker", Urgency: messaging.Urgent}); err != nil {
		t.Fatal(err)
	}
	close(release)
	testkit.AwaitSignal(t, done, "normal broker task")
	tasks := sdk.RunSlotForTest(s)
	if len(tasks) != 1 {
		t.Fatalf("broker work split across %d tasks", len(tasks))
	}
	if _, err = tasks[0].Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if endCalls != 1 {
		t.Fatalf("end hook calls=%d", endCalls)
	}
	if err = s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = sender.Send(ctx, sender.ID(), messaging.Outgoing{Body: "still open"}); err != nil {
		t.Fatalf("shared broker closed: %v", err)
	}
}

func TestTaskEndSubmissionAndShutdownPending(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var s *sdk.Session
	var once sync.Once
	queued := make(chan *sdk.OperationHandle, 1)
	s = testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}, Callbacks: sdk.AgentCallbacks{}}, testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
		if c.Event.Kind == "task_end" {
			once.Do(func() {
				text := "after task"
				h, err := s.Submit(c, sdk.Operation{Input: &sdk.UserMessage{Text: text}, Urgency: messaging.Normal})
				if err != nil {
					t.Error(err)
				}
				queued <- h
			})
		}
	}}))
	first, err := startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = first.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	var h *sdk.OperationHandle
	select {
	case h = <-queued:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	nextErr := h.Wait(ctx)
	next := s.CurrentRunForTest()
	err = nextErr
	if err != nil || next == first {
		t.Fatalf("next task: %v %v", next, err)
	}
	if _, err = next.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	err = s.EditContext(ctx, func(sdk.ContextEditContext) error {
		h, err = s.Update(ctx, sdk.AgentUpdate{})
		if err != nil {
			return err
		}
		s.Cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("edit cancel: %v", err)
	}
	if err = h.Wait(ctx); !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatalf("pending shutdown: %v", err)
	}
}

func TestCatalogUpdatesAreNormalAndOwned(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	calls := 0
	m := testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		calls++
		if calls == 1 {
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
		}
		if calls <= 2 {
			if strings.Contains(r.SystemPrompt(), "new-skill") {
				t.Error("catalog changed before completion boundary")
			}
			if calls == 1 {
				return testkit.Batch(testkit.Call("noop", "noop")), nil
			}
		}
		if calls == 3 {
			text := ""
			for _, msg := range r.Messages().All() {
				text += msg.Text()
			}
			if !strings.Contains(text, "skills/new-skill") || strings.Contains(r.SystemPrompt(), "skills://") {
				t.Errorf("missing catalog/notice: %+v", r)
			}
		}
		return testkit.Completion("done"), nil
	})
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text("ok"), nil
	}}}})
	first, err := startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "model entry")
	skills := []skill.Definition{{Name: "new-skill", Description: "skill", Instructions: "Read the instructions."}}
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: m}}
	child.Subagents = []*sdk.Agent{child}
	children := []*sdk.Agent{child}
	patch := sdk.AgentUpdate{Skills: &skills, Subagents: &children}
	h, err := s.Submit(ctx, sdk.Operation{Update: &patch, Urgency: messaging.Normal})
	if err != nil {
		t.Fatal(err)
	}
	skills[0].Name = "mutated"
	child.Name = "mutated"
	close(release)
	nextErr := h.Wait(ctx)
	next := s.CurrentRunForTest()
	err = nextErr
	if err != nil || next != first {
		t.Fatalf("config task: %v %v", next, err)
	}
	if _, err = next.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	d := s.Definition()
	if d.Subagents[0].Name != "child" || d.Subagents[0].Subagents[0] != d.Subagents[0] {
		t.Fatal("catalog snapshot/cycle lost")
	}
}

func TestTaskEndRechecksOperationsSubmittedByHook(t *testing.T) {
	for _, deny := range []bool{false, true} {
		t.Run(map[bool]string{false: "allow", true: "deny"}[deny], func(t *testing.T) {
			calls, hooks := 0, 0
			var s *sdk.Session
			var handle *sdk.OperationHandle
			s = testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if history := testkit.ConversationMessages(r); calls == 2 && history[len(history)-1].Text() != "queued during hook" {
					t.Errorf("queued operation missing: %+v", r.Messages())
				}
				if calls > 2 {
					return model.Response{}, errors.New("unexpected inference")
				}
				return testkit.Completion("answer"), nil
			})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
				hooks++
				if hooks == 1 {
					text := "queued during hook"
					var err error
					handle, err = s.Submit(c, sdk.Operation{Input: &sdk.UserMessage{Text: text}, Urgency: messaging.Normal})
					if err != nil {
						return sdk.TaskReviewDecision{}, err
					}
					if deny {
						reason := "continue"
						return sdk.TaskReviewDecision{Continue: true, Feedback: reason}, nil
					}
				}
				return sdk.TaskReviewDecision{}, nil
			}}})
			task, err := startTask(s, "start")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			result, err := task.Wait(ctx)
			if err != nil || calls != 2 || hooks != 2 || result.ModelCalls != 2 {
				t.Fatalf("result=%+v err=%v calls=%d hooks=%d", result, err, calls, hooks)
			}
			appliedErr := handle.Wait(ctx)
			applied := s.CurrentRunForTest()
			err = appliedErr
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
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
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
		return testkit.Completion("answer"), nil
	})}, Callbacks: sdk.AgentCallbacks{ReviewTaskResult: func(c sdk.TaskReviewContext) (sdk.TaskReviewDecision, error) {
		hooks++
		if c.Result.ModelCalls != 4 {
			t.Errorf("hook ran before backlog exhausted: %+v", c.Result)
		}
		return sdk.TaskReviewDecision{}, nil
	}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), QueueLimits: sdk.QueueLimits{BatchSize: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	task, err := startTask(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "model entry")
	bad := -1
	invalid, err := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{MaxConcurrentTools: &bad}})
	if err != nil {
		t.Fatal(err)
	}
	var handles []*sdk.OperationHandle
	for _, text := range []string{"one", "two", "three"} {
		h, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: text}, Urgency: messaging.Normal})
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
	if err = invalid.Wait(ctx); err == nil {
		t.Fatal("invalid update accepted")
	}
	for _, h := range handles {
		appliedErr := h.Wait(ctx)
		applied := s.CurrentRunForTest()
		err = appliedErr
		if err != nil || applied != task {
			t.Fatalf("backlog task=%v want=%v err=%v", applied, task, err)
		}
	}
}
