package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestCompletionArrivingInsideToolBatchUsesNextTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	markerEntered := make(chan work.Controller, 1)
	markerRelease := make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("background"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		close(entered)
		select {
		case <-release:
			return tool.Text("background done"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return batch(call("launch", "background"), call("hold", "marker")), nil
		case 2:
			if r.Messages().Len() != 4 || r.Messages().At(2).Role() != model.Tool || r.Messages().At(2).ToolResults().Len() != 2 || !strings.Contains(r.Messages().At(3).Text(), "background done") {
				t.Errorf("completion split batch or missed next turn: %+v", r.Messages())
			}
			return completion("done"), nil
		default:
			t.Error("unexpected automatic task after result was consumed")
			return completion("unexpected"), nil
		}
	})}, Tools: []tool.Tool{wrapped, tooltest.Fixture{Spec: spec("marker"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		markerEntered <- c.Work
		select {
		case <-markerRelease:
			return tool.Text("marker"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}}})
	task, err := sdk.StartTaskForTest(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	defer task.Cancel()
	awaitSignal(t, entered, "background entry")
	var control work.Controller
	select {
	case control = <-markerEntered:
	case <-ctx.Done():
		t.Fatal("marker never started")
	}
	handles := s.Background()
	if len(handles) != 1 {
		t.Fatalf("work=%+v", handles)
	}
	handle, ok := control.Lookup(handles[0].ID)
	if !ok {
		t.Fatal("direct work lookup failed")
	}
	close(release)
	awaitSignal(t, handle.Done(), "background completion")
	close(markerRelease)
	if _, err = task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || len(s.Tasks()) != 1 {
		t.Fatalf("calls=%d tasks=%d", calls.Load(), len(s.Tasks()))
	}
}

func TestBackgroundTaskAndSessionLifetimes(t *testing.T) {
	for _, lifetime := range []work.Lifetime{work.TaskLifetime, work.SessionLifetime} {
		t.Run(map[work.Lifetime]string{work.TaskLifetime: "task", work.SessionLifetime: "session"}[lifetime], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			modelEntered, finishTask := make(chan struct{}), make(chan struct{})
			workEntered, releaseWork := make(chan struct{}), make(chan struct{})
			wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
				close(workEntered)
				select {
				case <-releaseWork:
					return tool.Text("finished"), nil
				case <-c.Done():
					return nil, c.Err()
				}
			}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly, Lifetime: lifetime})
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
				if calls.Add(1) == 1 {
					close(modelEntered)
					select {
					case <-finishTask:
					case <-c.Done():
						return model.Response{}, c.Err()
					}
				}
				return completion("ok"), nil
			})}, Tools: []tool.Tool{wrapped}})
			task, err := sdk.StartTaskForTest(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			defer task.Cancel()
			awaitSignal(t, modelEntered, "initial model")
			job, err := s.StartTool("hold", json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			awaitSignal(t, workEntered, "background tool")
			close(finishTask)
			if _, err = task.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if lifetime == work.TaskLifetime {
				if _, err = job.Wait(ctx); !errors.Is(err, context.Canceled) || job.Status() != work.Canceled {
					t.Fatalf("task-owned result: status=%s err=%v", job.Status(), err)
				}
			} else {
				if job.Status() != work.Running {
					t.Fatalf("session work stopped with parent: %s", job.Status())
				}
				close(releaseWork)
				if text, err := job.Wait(ctx); err != nil || string(text.Data) != `{"text":"finished"}` {
					t.Fatalf("session result %v %v", text, err)
				}
			}
			if err = s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestExplicitCancellationSuppressesCompletionRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		select {
		case <-release:
			return tool.Text("retained after cancellation"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-c.Done()
			return model.Response{}, c.Err()
		}
		found := false
		for _, m := range r.Messages().All() {
			found = found || strings.Contains(m.Text(), "retained after cancellation")
		}
		if !found {
			t.Error("explicit restart missed completion")
		}
		return completion("restarted"), nil
	})}, Tools: []tool.Tool{wrapped}})
	task, err := sdk.StartTaskForTest(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "parent model")
	job, err := s.StartTool("hold", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	task.Cancel()
	if _, err = task.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("parent cancellation: %v", err)
	}
	close(release)
	if _, err = job.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || len(s.Tasks()) != 1 {
		t.Fatal("completion restarted canceled parent")
	}
	next, err := sdk.StartTaskForTest(s, "continue")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := next.Wait(ctx); err != nil || result.Text != "restarted" {
		t.Fatalf("explicit restart %+v %v", result, err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestShrinkingBackgroundLimitsDoesNotPreemptWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	entered := make(chan struct{}, 2)
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		entered <- struct{}{}
		select {
		case <-release:
			return tool.Text("done"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("ack"), nil })}, Tools: []tool.Tool{wrapped}})
	handles := make([]*sdk.ToolRun, 0, 2)
	for range 2 {
		h, err := s.StartTool("hold", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, h)
		awaitSignal(t, entered, "tool entry")
	}
	if err = s.SetWorkLimits(sdk.WorkLimits{MaxBackgroundTools: 1}); err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if h.Status() != work.Running {
			t.Fatal("shrinking limit preempted admitted work")
		}
	}
	if _, err = s.StartTool("hold", json.RawMessage(`{}`)); !errors.Is(err, sdk.ErrWorkCapacity) {
		t.Fatalf("new admission with shrunk limit: %v", err)
	}
	close(release)
	for _, h := range handles {
		if _, err = h.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

type gatedChildRegistration struct {
	messaging.Broker
	calls    atomic.Int32
	blockAt  int32
	entered  chan struct{}
	canceled chan struct{}
	release  chan struct{}
}

func (b *gatedChildRegistration) Register(ctx context.Context, id string) (messaging.Agent, error) {
	target := b.blockAt
	if target == 0 {
		target = 2
	}
	if b.calls.Add(1) == target {
		close(b.entered)
		select {
		case <-ctx.Done():
			close(b.canceled)
			<-b.release
		case <-b.release:
		}
	}
	return b.Broker.Register(ctx, id)
}

func TestSessionCloseJoinsChildInitialization(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	backend, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 4, MaxChannels: 4, MaxPendingMessages: 4, MaxPendingBytes: 1000, MaxInboxMessages: 4, MaxInboxBytes: 1000, MaxMessageBytes: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close(context.Background()) })
	gate := &gatedChildRegistration{Broker: backend, entered: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-gate.release:
		default:
			close(gate.release)
		}
	})
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("inference during failed initialization")
		return completion("unexpected"), nil
	})
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: m}}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Subagents: []*sdk.Agent{child}}, sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: t.TempDir(), Messaging: gate})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		select {
		case <-gate.release:
		default:
			close(gate.release)
		}
		_ = s.Close(context.Background())
	})
	finished := make(chan error, 1)
	go func() { _, _, err := sdk.SpawnForTest(s, "child", "go", sdk.SpawnOptions{}); finished <- err }()
	awaitSignal(t, gate.entered, "child registration")
	expired, expire := context.WithCancel(ctx)
	expire()
	if err = s.Close(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("close must leave initialization joined by later call: %v", err)
	}
	awaitSignal(t, gate.canceled, "initialization cancellation")
	close(gate.release)
	select {
	case err = <-finished:
		if err == nil {
			t.Fatal("spawn succeeded after close")
		}
	case <-ctx.Done():
		t.Fatal("spawn did not settle")
	}
	if err = s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if len(s.Agents()) != 1 {
		t.Fatal("failed child initialization published an instance")
	}
}

func TestBackgroundReminderAndControlsOnlySeeDirectWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	blocked := func(label string) (model.Model, <-chan struct{}) {
		entered := make(chan struct{})
		var calls atomic.Int32
		return modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
			if calls.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-c.Done():
					return model.Response{}, c.Err()
				}
			}
			return completion(label), nil
		}), entered
	}
	leafModel, leafEntered := blocked("leaf done")
	childModel, childEntered := blocked("child done")
	leaf := &sdk.Agent{Name: "leaf", Description: "leaf", Parameters: agentctx.AgentParameters{Model: leafModel}}
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: childModel}, Subagents: []*sdk.Agent{leaf}}
	var childID, leafID string
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Subagents: []*sdk.Agent{child}, Tools: builtin.BackgroundTools(), Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		n := calls.Add(1)
		if n == 1 {
			notice := r.Messages().At(r.Messages().Len() - 1).Text()
			if !strings.Contains(notice, childID) || strings.Contains(notice, leafID) {
				t.Errorf("direct reminder: %s", notice)
			}
			args, _ := json.Marshal(map[string]string{"id": leafID})
			return batch(call("list", "list_background"), model.NewToolCall(model.ToolCallInput{ID: "cancel", Name: "cancel_background", Arguments: args})), nil
		}
		if n == 2 {
			results := r.Messages().At(2).ToolResults()
			var list struct {
				Work []work.Info `json:"work"`
			}
			if results.Len() != 2 || json.Unmarshal([]byte(resultText(results.At(0))), &list) != nil || len(list.Work) != 1 || list.Work[0].ID != childID || (results.At(1).HasError() == false) {
				t.Errorf("direct controls: %+v", results)
			}
		}
		return completion("parent ack"), nil
	})}})
	childAgent, childTask, err := sdk.SpawnForTest(s, "child", "child task", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, childEntered, "child request")
	_, leafTask, err := sdk.SpawnForTest(childAgent, "leaf", "leaf task", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, leafEntered, "leaf request")
	childID, leafID = childTask.ID(), leafTask.ID()
	if list := s.Background(); len(list) != 1 || list[0].ID != childID {
		t.Fatalf("parent scope %+v", list)
	}
	if list := childAgent.Background(); len(list) != 1 || list[0].ID != leafID {
		t.Fatalf("child scope %+v", list)
	}
	task, err := sdk.StartTaskForTest(s, "inspect work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if leafTask.Status() != sdk.TaskRunning {
		t.Fatal("parent canceled work it did not invoke")
	}
	close(release)
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestShrinkingAgentLimitDuringInitializationRejectsPublication(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	backend, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 4, MaxChannels: 4, MaxPendingMessages: 4, MaxPendingBytes: 1000, MaxInboxMessages: 4, MaxInboxBytes: 1000, MaxMessageBytes: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close(context.Background())
	gate := &gatedChildRegistration{Broker: backend, blockAt: 3, entered: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
	enteredChild := make(chan struct{})
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		close(enteredChild)
		<-c.Done()
		return model.Response{}, c.Err()
	})}}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("ack"), nil })}, Subagents: []*sdk.Agent{child}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: gate})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		select {
		case <-gate.release:
		default:
			close(gate.release)
		}
		_ = s.Close(context.Background())
	}()
	if err = s.SetWorkLimits(sdk.WorkLimits{MaxSubagentTasks: 2}); err != nil {
		t.Fatal(err)
	}
	_, first, err := sdk.SpawnForTest(s, "child", "first", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, enteredChild, "first child model")
	finished := make(chan error, 1)
	go func() { _, _, err := sdk.SpawnForTest(s, "child", "second", sdk.SpawnOptions{}); finished <- err }()
	awaitSignal(t, gate.entered, "second child registration")
	if err = s.SetWorkLimits(sdk.WorkLimits{MaxSubagentTasks: 1}); err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	select {
	case err = <-finished:
		if !errors.Is(err, sdk.ErrWorkCapacity) {
			t.Fatalf("shrink during init: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("second spawn did not settle")
	}
	if len(s.Agents()) != 2 || first.Status() != sdk.TaskRunning {
		t.Fatal("limit shrink published or preempted a child")
	}
	first.Cancel()
	if _, err = first.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestOversizedSpawnHasNoRegistrationSideEffects(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	backend, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 4, MaxChannels: 4, MaxPendingMessages: 4, MaxPendingBytes: 1000, MaxInboxMessages: 4, MaxInboxBytes: 1000, MaxMessageBytes: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close(context.Background())
	gate := &gatedChildRegistration{Broker: backend, entered: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("unexpected inference")
		return completion("unexpected"), nil
	})
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: m}}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Subagents: []*sdk.Agent{child}}, sdk.SessionConfig{WorkingDir: t.TempDir(), QueueLimits: sdk.QueueLimits{MaxBytes: 4}, Messaging: gate})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		select {
		case <-gate.release:
		default:
			close(gate.release)
		}
		_ = s.Close(context.Background())
	}()
	if _, _, err = sdk.SpawnForTest(s, "child", "12345", sdk.SpawnOptions{}); !errors.Is(err, messaging.ErrFull) {
		t.Fatalf("oversized spawn: %v", err)
	}
	if gate.calls.Load() != 1 || len(s.Agents()) != 1 || len(s.Background()) != 0 {
		t.Fatal("oversized instruction caused admission side effects")
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCompletedTaskCancellationDoesNotSuppressLaterContinuation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	secondEntered, finishSecond, releaseWork := make(chan struct{}), make(chan struct{}), make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		select {
		case <-releaseWork:
			return tool.Text("background done"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		if calls.Add(1) == 2 {
			close(secondEntered)
			select {
			case <-finishSecond:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
		}
		return completion("ok"), nil
	})}, Tools: []tool.Tool{wrapped}})
	first, err := sdk.StartTaskForTest(s, "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = first.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := sdk.StartTaskForTest(s, "second")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, secondEntered, "second task")
	job, err := s.StartTool("hold", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	first.Cancel()
	close(finishSecond)
	if _, err = second.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	close(releaseWork)
	if _, err = job.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || len(s.Tasks()) != 3 {
		t.Fatal("canceling completed task suppressed newer completion")
	}
}

func TestSpawnedChildTaskAndSessionLifetimes(t *testing.T) {
	for _, lifetime := range []work.Lifetime{work.TaskLifetime, work.SessionLifetime} {
		t.Run(map[work.Lifetime]string{work.TaskLifetime: "task", work.SessionLifetime: "session"}[lifetime], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			parentEntered, finishParent, childEntered, releaseChild := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
				close(childEntered)
				select {
				case <-releaseChild:
					return completion("child result"), nil
				case <-c.Done():
					return model.Response{}, c.Err()
				}
			})}}
			var calls atomic.Int32
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
				if calls.Add(1) == 1 {
					close(parentEntered)
					select {
					case <-finishParent:
					case <-c.Done():
						return model.Response{}, c.Err()
					}
				}
				return completion("ack"), nil
			})}, Subagents: []*sdk.Agent{child}})
			parentTask, err := sdk.StartTaskForTest(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			awaitSignal(t, parentEntered, "parent model")
			_, childTask, err := sdk.SpawnForTest(s, "child", "go", sdk.SpawnOptions{Lifetime: lifetime})
			if err != nil {
				t.Fatal(err)
			}
			awaitSignal(t, childEntered, "child model")
			close(finishParent)
			if _, err = parentTask.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if lifetime == work.TaskLifetime {
				if _, err = childTask.Wait(ctx); !errors.Is(err, context.Canceled) || childTask.Status() != sdk.TaskCanceled {
					t.Fatalf("task-owned child status=%s err=%v", childTask.Status(), err)
				}
			} else {
				if childTask.Status() != sdk.TaskRunning {
					t.Fatal("session-owned child stopped with parent")
				}
				close(releaseChild)
				if result, err := childTask.Wait(ctx); err != nil || result.Text != "child result" {
					t.Fatalf("session child %+v %v", result, err)
				}
			}
			if err = s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
