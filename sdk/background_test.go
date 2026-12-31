package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/background"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/work"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestBackgroundToolCompletesAndResumesIdleAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	var calls atomic.Int32
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("slow"), Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
		if string(args) != "{}" {
			t.Errorf("business args %s", args)
		}
		select {
		case <-release:
			return tool.Text("result<&>"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "launch", Name: "slow", Arguments: json.RawMessage(`{"background":true}`)})), nil
		case 2:
			if r.Messages().Len() != 4 || !strings.Contains(r.Messages().At(3).Text(), "<background-work>") {
				t.Errorf("missing active reminder: %+v", r.Messages())
			}
			return testkit.Completion("launched"), nil
		case 3:
			count := 0
			for _, msg := range r.Messages().All() {
				if strings.Contains(msg.Text(), "<background-result") {
					count++
					if !strings.Contains(msg.Text(), `result\u003c\u0026\u003e`) {
						t.Error("unescaped result")
					}
				}
				if strings.Contains(msg.Text(), "<background-work>") {
					t.Error("finished work in reminder")
				}
			}
			if count != 1 {
				t.Errorf("completion count=%d", count)
			}
			return testkit.Completion("done"), nil
		default:
			t.Error("extra inference")
			return testkit.Completion("unexpected"), nil
		}
	})
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{wrapped}})
	subscription, err := s.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Close()
	task, err := startTask(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, subscription.Changed, "background history notification")
	retained := s.Background()
	handle, ok := s.Work(retained[0].ID)
	if !ok || handle.ID() != retained[0].ID || handle.Snapshot().Status != work.Completed {
		t.Fatal("retained background lookup failed")
	}
	if calls.Load() != 3 || len(sdk.RunSlotForTest(s)) != 1 || len(s.Background()) != 1 || s.Background()[0].Status != work.Completed {
		t.Fatalf("calls=%d tasks=%d work=%+v", calls.Load(), len(sdk.RunSlotForTest(s)), s.Background())
	}
}

func TestSpawnRetainsChildAndDeliversResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	child := &sdk.Agent{Name: "reviewer", Description: "Review code", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if r.Messages().Len() != 1 || r.Messages().At(0).Text() != "review task" {
			t.Errorf("child history %+v", r.Messages())
		}
		close(entered)
		select {
		case <-release:
			return testkit.Completion("review findings"), nil
		case <-c.Done():
			return model.Response{}, c.Err()
		}
	})}}
	var rootCalls atomic.Int32
	var spawned struct {
		AgentID string `json:"agent_id"`
	}
	s := testkit.MustSession(t, sdk.Agent{Name: "parent", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		switch rootCalls.Add(1) {
		case 1:
			return testkit.CallsTool("spawn_agent", map[string]string{"name": "reviewer", "instruction": "review task"})(c, r)
		case 2:
			result := latestToolResult(t, r)
			if result.HasError() || json.Unmarshal([]byte(result.Data().String()), &spawned) != nil {
				t.Errorf("spawn result %+v", result)
			}
			return testkit.Completion("spawned"), nil
		default:
			if !strings.Contains(testkit.HistoryText(r.Messages()), "review findings") {
				t.Errorf("parent result %+v", r.Messages())
			}
			return testkit.Completion("ack"), nil
		}
	})}, Subagents: []*sdk.Agent{child}})
	parentTask, err := startTask(s, "delegate review")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parentTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "child model")
	a, ok := s.Agent(spawned.AgentID)
	if !ok || len(s.Agents()) != 2 || a.Snapshot().ParentID != s.ID() || a.ID() == s.ID() {
		t.Fatalf("roster identity: %+v", s.Agents())
	}
	if len(sdk.RunSlotForTest(a)) != 1 || a.ID() != spawned.AgentID {
		t.Fatal("spawn result does not name the child session")
	}
	task := sdk.RunSlotForTest(a)[0]
	if len(s.Background()) != 1 || s.Background()[0].ID != a.ID() || len(a.Background()) != 0 {
		t.Fatal("direct scope")
	}
	close(release)
	if _, err = task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if rootCalls.Load() != 3 || a.History().Len() != 2 || len(s.Agents()) != 2 {
		t.Fatal("child history/result not retained")
	}
}

func TestCompletionArrivingInsideToolBatchUsesNextTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	markerEntered := make(chan work.Controller, 1)
	markerRelease := make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("background"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return testkit.Batch(testkit.Call("launch", "background"), testkit.Call("hold", "marker")), nil
		case 2:
			if r.Messages().Len() != 4 || r.Messages().At(2).Role() != model.Tool || r.Messages().At(2).ToolResults().Len() != 2 || !strings.Contains(r.Messages().At(3).Text(), "background done") {
				t.Errorf("completion split batch or missed next turn: %+v", r.Messages())
			}
			return testkit.Completion("done"), nil
		default:
			t.Error("unexpected automatic task after result was consumed")
			return testkit.Completion("unexpected"), nil
		}
	})}, Tools: []tool.Tool{wrapped, tooltest.Fixture{Spec: testkit.Spec("marker"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		markerEntered <- c.Work
		select {
		case <-markerRelease:
			return tool.Text("marker"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}}})
	task, err := startTask(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	defer task.Cancel()
	testkit.AwaitSignal(t, entered, "background entry")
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
	testkit.AwaitSignal(t, handle.Done(), "background completion")
	close(markerRelease)
	if _, err = task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || len(sdk.RunSlotForTest(s)) != 1 {
		t.Fatalf("calls=%d tasks=%d", calls.Load(), len(sdk.RunSlotForTest(s)))
	}
}

func TestBackgroundTaskAndSessionLifetimes(t *testing.T) {
	for _, lifetime := range []work.Lifetime{work.RunLifetime, work.SessionLifetime} {
		t.Run(map[work.Lifetime]string{work.RunLifetime: "task", work.SessionLifetime: "session"}[lifetime], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			modelEntered, finishTask := make(chan struct{}), make(chan struct{})
			workEntered, releaseWork := make(chan struct{}), make(chan struct{})
			wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
			s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
				if calls.Add(1) == 1 {
					close(modelEntered)
					select {
					case <-finishTask:
					case <-c.Done():
						return model.Response{}, c.Err()
					}
				}
				return testkit.Completion("ok"), nil
			})}, Tools: []tool.Tool{wrapped}})
			task, err := startTask(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			defer task.Cancel()
			testkit.AwaitSignal(t, modelEntered, "initial model")
			job, err := s.StartTool("hold", json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			testkit.AwaitSignal(t, workEntered, "background tool")
			close(finishTask)
			if _, err = task.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if lifetime == work.RunLifetime {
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

func TestModelSelectedToolLifetime(t *testing.T) {
	for _, lifetime := range []string{"default", "run", "session"} {
		t.Run(lifetime, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			entered, release, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
			configured, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("hold"), Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
				defer close(stopped)
				if string(args) != "{}" {
					t.Errorf("business args %s", args)
				}
				close(entered)
				select {
				case <-release:
					return tool.Text("finished"), nil
				case <-c.Done():
					return nil, c.Err()
				}
			}}, tool.ExecutionOptions{Mode: tool.ModelChoice, ModelChoosesLifetime: true})
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, request model.Request) (model.Response, error) {
				switch calls.Add(1) {
				case 1:
					args, _ := json.Marshal(map[string]any{"background": true, "lifetime": lifetime})
					if lifetime == "default" {
						args = json.RawMessage(`{"background":true}`)
					}
					return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "launch", Name: "hold", Arguments: args})), nil
				case 2:
					found := false
					for _, message := range request.Messages().All() {
						for _, result := range message.ToolResults().All() {
							found = found || result.HasWork()
						}
					}
					if !found {
						return model.Response{}, errors.New("missing work handle")
					}
					select {
					case <-entered:
					case <-c.Done():
						return model.Response{}, c.Err()
					case <-ctx.Done():
						return model.Response{}, ctx.Err()
					}
				}
				return testkit.Completion("done"), nil
			})}, Tools: []tool.Tool{configured}})
			task, err := startTask(s, "launch work")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := task.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if lifetime == "run" {
				testkit.AwaitSignal(t, stopped, "task-owned work canceled")
			} else {
				runs := s.Background()
				if len(runs) != 1 || runs[0].Status != work.Running {
					t.Fatalf("session-owned work did not outlive task: %+v", runs)
				}
				close(release)
			}
			if err := s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			want := work.Completed
			if lifetime == "run" {
				want = work.Canceled
			}
			runs := s.Background()
			if len(runs) != 1 || runs[0].Status != want {
				t.Fatalf("background work = %+v, want %s", runs, want)
			}
		})
	}
}

func TestExplicitCancellationSuppressesCompletionRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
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
		return testkit.Completion("restarted"), nil
	})}, Tools: []tool.Tool{wrapped}})
	task, err := startTask(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "parent model")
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
	if calls.Load() != 1 || len(sdk.RunSlotForTest(s)) != 1 {
		t.Fatal("completion restarted canceled parent")
	}
	next, err := startTask(s, "continue")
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

func TestBackgroundReminderAndControlsOnlySeeDirectWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	blocked := func(label string) (model.Model, <-chan struct{}) {
		entered := make(chan struct{})
		var calls atomic.Int32
		return testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
			if calls.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-c.Done():
					return model.Response{}, c.Err()
				}
			}
			return testkit.Completion(label), nil
		}), entered
	}
	leafModel, leafEntered := blocked("leaf done")
	childBlocked, childEntered := blocked("child done")
	var childCalls atomic.Int32
	childModel := testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if childCalls.Add(1) == 1 {
			return testkit.CallsTool("spawn_agent", map[string]string{"name": "leaf", "instruction": "leaf task"})(c, r)
		}
		return childBlocked.Generate(c, r)
	})
	leaf := &sdk.Agent{Name: "leaf", Description: "leaf", Parameters: agentctx.AgentParameters{Model: leafModel}}
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: childModel}, Subagents: []*sdk.Agent{leaf}}
	var childID, leafID string
	var calls atomic.Int32
	s := testkit.MustSession(t, sdk.Agent{Subagents: []*sdk.Agent{child}, Tools: background.BackgroundTools(), Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		n := calls.Add(1)
		if n == 1 {
			notice := r.Messages().At(r.Messages().Len() - 1).Text()
			if !strings.Contains(notice, childID) || strings.Contains(notice, leafID) {
				t.Errorf("direct reminder: %s", notice)
			}
			args, _ := json.Marshal(map[string]string{"id": leafID})
			return testkit.Batch(testkit.Call("list", "list_background"), model.NewToolCall(model.ToolCallInput{ID: "cancel", Name: "cancel_background", Arguments: args})), nil
		}
		if n == 2 {
			results := r.Messages().At(2).ToolResults()
			var list struct {
				Work []work.Info `json:"work"`
			}
			if results.Len() != 2 || json.Unmarshal([]byte(testkit.ResultText(results.At(0))), &list) != nil || len(list.Work) != 1 || list.Work[0].ID != childID || (results.At(1).HasError() == false) {
				t.Errorf("direct controls: %+v", results)
			}
		}
		return testkit.Completion("parent ack"), nil
	})}})
	// The child's model spawns the leaf, then both block in their next model calls.
	childAgent, _ := assignChild(t, s, "child", "child task")
	testkit.AwaitSignal(t, childEntered, "child request")
	testkit.AwaitSignal(t, leafEntered, "leaf request")
	leafAgent, _ := spawnedChild(t, childAgent, "leaf")
	childID, leafID = childAgent.ID(), leafAgent.ID()
	if list := s.Background(); len(list) != 1 || list[0].ID != childID {
		t.Fatalf("parent scope %+v", list)
	}
	if list := childAgent.Background(); len(list) != 1 || list[0].ID != leafID {
		t.Fatalf("child scope %+v", list)
	}
	handle, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: "inspect work"}})
	if err != nil {
		t.Fatal(err)
	}
	taskErr := handle.Wait(ctx)
	task := s.CurrentRunForTest()
	err = taskErr
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if leafAgent.Snapshot().State != sdk.AgentRunning {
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
	gate := &testkit.GatedChildRegistration{Broker: backend, BlockAt: 3, Entered: make(chan struct{}), Canceled: make(chan struct{}), Release: make(chan struct{})}
	enteredChild := make(chan struct{})
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		close(enteredChild)
		<-c.Done()
		return model.Response{}, c.Err()
	})}}
	// The root's model spawns three children; the second registers as the third
	// agent, and the third is refused while the first fills the shrunken limit.
	rejected := make(chan model.ToolResult, 2)
	var rootCalls atomic.Int32
	root := testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		switch rootCalls.Add(1) {
		case 1:
			return testkit.CallsTool("spawn_agent", map[string]string{"name": "child", "instruction": "first"})(c, r)
		case 2:
			return testkit.CallsTool("spawn_agent", map[string]string{"name": "child", "instruction": "second"})(c, r)
		case 3:
			rejected <- latestToolResult(t, r)
			return testkit.CallsTool("spawn_agent", map[string]string{"name": "child", "instruction": "third"})(c, r)
		case 4:
			rejected <- latestToolResult(t, r)
		}
		return testkit.Completion("ack"), nil
	})
	transcripts := t.TempDir()
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: root}, Subagents: []*sdk.Agent{child}}, sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: transcripts, Messaging: gate})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		select {
		case <-gate.Release:
		default:
			close(gate.Release)
		}
		_ = s.Close(context.Background())
	}()
	if err = s.SetWorkLimits(sdk.WorkLimits{MaxSubagents: 2}); err != nil {
		t.Fatal(err)
	}
	parentTask, err := startTask(s, "spawn two")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, enteredChild, "first child model")
	testkit.AwaitSignal(t, gate.Entered, "second child registration")
	if err = s.SetWorkLimits(sdk.WorkLimits{MaxSubagents: 1}); err != nil {
		t.Fatal(err)
	}
	close(gate.Release)
	if _, err = parentTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	for _, spawn := range []string{"second", "third"} {
		if result := <-rejected; !result.HasError() || !strings.Contains(result.Error().Message, sdk.ErrWorkCapacity.Error()) {
			t.Fatalf("%s spawn: %+v", spawn, result)
		}
	}
	firstAgent, first := spawnedChild(t, s, "child")
	if len(s.Agents()) != 2 || firstAgent.Snapshot().State != sdk.AgentRunning {
		t.Fatal("limit shrink published or preempted a child")
	}
	// The full limit refuses the third spawn before it registers, and the
	// refused second child leaves no transcript.
	if gate.Calls.Load() != 3 {
		t.Fatalf("registrations=%d, want root, first, and second", gate.Calls.Load())
	}
	entries, err := os.ReadDir(filepath.Join(transcripts, s.ID()))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, entry := range entries {
		files = append(files, entry.Name())
	}
	if want := []string{firstAgent.ID() + ".jsonl", s.ID() + ".jsonl"}; !slices.Equal(files, slices.Sorted(slices.Values(want))) {
		t.Fatalf("transcripts=%v, want %v", files, want)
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
	for _, tc := range []struct {
		name    string
		spawned bool
	}{{"host", false}, {"spawn_agent", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			backend, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 4, MaxChannels: 4, MaxPendingMessages: 4, MaxPendingBytes: 1000, MaxInboxMessages: 4, MaxInboxBytes: 1000, MaxMessageBytes: 1000}})
			if err != nil {
				t.Fatal(err)
			}
			defer backend.Close(context.Background())
			// The gate only counts registrations, so a missed size check fails rather than hangs.
			gate := &testkit.GatedChildRegistration{Broker: backend, BlockAt: 1 << 30}
			rejected := make(chan model.ToolResult, 1)
			root := testkit.NewScriptedModel(t, "root")
			if tc.spawned {
				root.Then(testkit.CallsTool("spawn_agent", map[string]string{"name": "child", "instruction": "12345"}), func(_ context.Context, r model.Request) (model.Response, error) {
					rejected <- latestToolResult(t, r)
					return testkit.Completion("ack"), nil
				})
			}
			child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "child")}}
			s := testkit.OpenSession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: root}, Subagents: []*sdk.Agent{child}}, sdk.SessionConfig{WorkingDir: t.TempDir(), QueueLimits: sdk.QueueLimits{MaxBytes: 4}, Messaging: gate})
			if tc.spawned {
				task, err := startTask(s, "go")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = task.Wait(ctx); err != nil {
					t.Fatal(err)
				}
				if result := <-rejected; !result.HasError() || !strings.Contains(result.Error().Message, messaging.ErrFull.Error()) {
					t.Fatalf("oversized spawn: %+v", result)
				}
			} else if _, err = s.PrepareChildren(sdk.SpawnRequest{Name: "child", Instruction: "12345"}); !errors.Is(err, messaging.ErrFull) {
				t.Fatalf("oversized spawn: %v", err)
			}
			if gate.Calls.Load() != 1 || len(s.Agents()) != 1 || len(s.Background()) != 0 {
				t.Fatal("oversized instruction caused admission side effects")
			}
			if err = s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			root.Settled()
		})
	}
}

func TestCompletedTaskCancellationDoesNotSuppressLaterContinuation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	secondEntered, finishSecond, releaseWork := make(chan struct{}), make(chan struct{}), make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		if calls.Add(1) == 2 {
			close(secondEntered)
			select {
			case <-finishSecond:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
		}
		return testkit.Completion("ok"), nil
	})}, Tools: []tool.Tool{wrapped}})
	first, err := startTask(s, "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = first.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := startTask(s, "second")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, secondEntered, "second task")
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
	if calls.Load() != 3 || len(sdk.RunSlotForTest(s)) != 1 {
		t.Fatal("canceling completed task suppressed newer completion")
	}
}

func TestSpawnedChildTaskAndSessionLifetimes(t *testing.T) {
	for _, lifetime := range []work.Lifetime{work.RunLifetime, work.SessionLifetime} {
		t.Run(map[work.Lifetime]string{work.RunLifetime: "task", work.SessionLifetime: "session"}[lifetime], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			parentEntered, finishParent, childEntered, releaseChild := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
				close(childEntered)
				select {
				case <-releaseChild:
					return testkit.Completion("child result"), nil
				case <-c.Done():
					return model.Response{}, c.Err()
				}
			})}}
			var calls atomic.Int32
			s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{SubagentLifetime: lifetime, Model: testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
				switch calls.Add(1) {
				case 1:
					return testkit.CallsTool("spawn_agent", map[string]string{"name": "child", "instruction": "go"})(c, r)
				case 2:
					close(parentEntered)
					select {
					case <-finishParent:
					case <-c.Done():
						return model.Response{}, c.Err()
					}
				}
				return testkit.Completion("ack"), nil
			})}, Subagents: []*sdk.Agent{child}})
			parentTask, err := startTask(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			testkit.AwaitSignal(t, parentEntered, "parent model after spawn")
			testkit.AwaitSignal(t, childEntered, "child model")
			childSession, childTask := spawnedChild(t, s, "child")
			close(finishParent)
			if _, err = parentTask.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if lifetime == work.RunLifetime {
				if _, err = childTask.Wait(ctx); !errors.Is(err, context.Canceled) || childSession.Snapshot().State != sdk.AgentStopped {
					t.Fatalf("task-owned child status=%s err=%v", childSession.Snapshot().State, err)
				}
			} else {
				if childSession.Snapshot().State != sdk.AgentRunning {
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

func TestBackgroundToolCallbacksJoinActualExecution(t *testing.T) {
	for _, source := range []string{"model", "direct-after-only"} {
		t.Run(source, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			executing := make(chan work.Handle, 1)
			releaseExecution, releaseAfter := make(chan struct{}), make(chan struct{})
			defer func() {
				for _, gate := range []chan struct{}{releaseExecution, releaseAfter} {
					select {
					case <-gate:
					default:
						close(gate)
					}
				}
			}()
			afterEntered := make(chan tool.CallResultContext, 1)
			var beforeCount, afterCount, modelCalls atomic.Int32
			wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("hold"), Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
				if string(args) != `{}` {
					t.Errorf("execution arguments = %s", args)
				}
				items := c.Work.List()
				if len(items) != 1 {
					t.Errorf("registered background work = %+v", items)
					return nil, context.Canceled
				}
				handle, ok := c.Work.Lookup(items[0].ID)
				if !ok {
					t.Error("registered background work has no handle")
					return nil, context.Canceled
				}
				executing <- handle
				select {
				case <-releaseExecution:
					return tool.Text("original"), nil
				case <-c.Done():
					return nil, c.Err()
				}
			}}, tool.ExecutionOptions{Mode: tool.ModelChoice})
			if err != nil {
				t.Fatal(err)
			}
			callbacks := sdk.AgentCallbacks{AfterTool: []tool.AfterCallCallback{func(c tool.CallResultContext) {
				afterCount.Add(1)
				afterEntered <- c
				select {
				case <-releaseAfter:
				case <-c.Done():
				}
				if len(c.Result.Data) > 0 {
					c.Result.Data[0] = '!'
				}
			}}}
			if source == "model" {
				callbacks.BeforeTool = []tool.BeforeCallCallback{func(c tool.CallContext) error {
					beforeCount.Add(1)
					if string(c.Arguments) != `{}` {
						t.Errorf("hook received scheduling arguments: %s", c.Arguments)
					}
					return nil
				}}
			}
			s := testkit.MustSession(t, sdk.Agent{Tools: []tool.Tool{wrapped}, Callbacks: callbacks, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				n := modelCalls.Add(1)
				if source == "model" && n == 1 {
					return testkit.Batch(model.NewToolCall(model.ToolCallInput{ID: "background-call", Name: "hold", Arguments: json.RawMessage(`{"background":true}`)})), nil
				}
				if source == "model" && n == 2 {
					return testkit.Completion("launched"), nil
				}
				wantCalls := int32(1)
				if source == "model" {
					wantCalls = 3
				}
				if n != wantCalls {
					t.Errorf("unexpected model call %d", n)
				}
				found := false
				for _, message := range r.Messages().All() {
					if strings.Contains(message.Text(), "<background-result") && strings.Contains(message.Text(), "original") {
						found = true
					}
				}
				if !found {
					t.Errorf("missing original completion: %+v", r.Messages())
				}
				return testkit.Completion("ack"), nil
			})}})
			if source == "model" {
				task, err := startTask(s, "launch")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := task.Wait(ctx); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.StartTool("hold", json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
			var handle work.Handle
			select {
			case handle = <-executing:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if afterCount.Load() != 0 {
				t.Fatal("AfterTool ran at background admission")
			}
			close(releaseExecution)
			var outcome tool.CallResultContext
			select {
			case outcome = <-afterEntered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if !outcome.Invoked || outcome.Err != nil || outcome.WorkID != handle.ID() || outcome.CallID == "" || outcome.ToolName != "hold" || string(outcome.Result.Data) != string(tool.Text("original")) {
				t.Fatalf("outcome = %+v", outcome)
			}
			if outcome.CallID != handle.ID() {
				t.Fatalf("model call identity = %q", outcome.CallID)
			}
			select {
			case <-handle.Done():
				t.Fatal("background handle completed before AfterTool returned")
			default:
			}
			close(releaseAfter)
			value, err := handle.(*sdk.ToolRun).Wait(ctx)
			if err != nil || string(value.Data) != string(tool.Text("original")) {
				t.Fatalf("retained result = %v, error = %v", value, err)
			}
			if err := s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			wantBefore := int32(0)
			if source == "model" {
				wantBefore = 1
			}
			if beforeCount.Load() != wantBefore || afterCount.Load() != 1 {
				t.Fatalf("callbacks before=%d after=%d", beforeCount.Load(), afterCount.Load())
			}
		})
	}
}

func TestToolCallbackUpdatesPreserveInFlightPair(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	var executions atomic.Int32
	events := make(chan string, 6)
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("work"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		if executions.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return nil, c.Err()
			}
		}
		return tool.Text("done"), nil
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	s := testkit.MustSession(t, sdk.Agent{Tools: []tool.Tool{wrapped}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("ack"), nil
	})}, Callbacks: sdk.AgentCallbacks{
		BeforeTool: []tool.BeforeCallCallback{func(tool.CallContext) error { events <- "old-before"; return nil }},
		AfterTool:  []tool.AfterCallCallback{func(tool.CallResultContext) { events <- "old-after" }},
	}})
	first, err := s.StartTool("work", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "original tool execution")
	before := []tool.BeforeCallCallback{func(tool.CallContext) error { events <- "new-before"; return nil }}
	after := []tool.AfterCallCallback{func(tool.CallResultContext) { events <- "new-after" }}
	if err := waitUpdate(s, ctx, sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{BeforeTool: &before, AfterTool: &after}}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if _, err := first.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if i == 1 {
			before, after = nil, nil
			if err := waitUpdate(s, ctx, sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{BeforeTool: &before, AfterTool: &after}}); err != nil {
				t.Fatal(err)
			}
		}
		handle, err := s.StartTool("work", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := handle.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.WaitIdle(ctx); err != nil {
			t.Fatal(err)
		}
	}
	close(events)
	var observed []string
	for event := range events {
		observed = append(observed, event)
	}
	if want := []string{"old-before", "old-after", "new-before", "new-after"}; !reflect.DeepEqual(observed, want) || executions.Load() != 3 {
		t.Fatalf("callbacks = %v, executions = %d", observed, executions.Load())
	}
}

func TestConfigureRejectsTaskAndDeliveryCallbackPatches(t *testing.T) {
	for _, clear := range []bool{false, true} {
		configure := sdk.ConfigureCallback(func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) { return sdk.AgentUpdate{}, nil })
		beforeTask := []sdk.BeforeTaskCallback{func(sdk.TaskContext) error { return nil }}
		afterTask := []sdk.AfterTaskCallback{func(sdk.TaskResultContext) {}}
		beforeDelivery := []sdk.BeforeDeliveryCallback{func(sdk.DeliveryContext) error { return nil }}
		afterDelivery := []sdk.AfterDeliveryCallback{func(sdk.DeliveryResultContext) {}}
		shouldDeliver := sdk.ShouldDeliverCallback(func(sdk.DeliveryContext) (bool, error) { return true, nil })
		shouldWake := sdk.ShouldWakeCallback(func(sdk.DeliveryContext) (bool, error) { return true, nil })
		formatDelivery := sdk.FormatDeliveryCallback(func(sdk.DeliveryContext) (string, error) { return "formatted", nil })
		operation := "replace"
		if clear {
			operation = "clear"
			configure, beforeTask, afterTask = nil, nil, nil
			beforeDelivery, afterDelivery, shouldDeliver, shouldWake, formatDelivery = nil, nil, nil, nil, nil
		}
		cases := []struct {
			name  string
			patch sdk.AgentCallbacksUpdate
		}{
			{"Configure", sdk.AgentCallbacksUpdate{Configure: &configure}},
			{"BeforeTask", sdk.AgentCallbacksUpdate{BeforeTask: &beforeTask}},
			{"AfterTask", sdk.AgentCallbacksUpdate{AfterTask: &afterTask}},
			{"BeforeDelivery", sdk.AgentCallbacksUpdate{BeforeDelivery: &beforeDelivery}},
			{"AfterDelivery", sdk.AgentCallbacksUpdate{AfterDelivery: &afterDelivery}},
			{"ShouldDeliver", sdk.AgentCallbacksUpdate{ShouldDeliver: &shouldDeliver}},
			{"ShouldWake", sdk.AgentCallbacksUpdate{ShouldWake: &shouldWake}},
			{"FormatDelivery", sdk.AgentCallbacksUpdate{FormatDelivery: &formatDelivery}},
		}
		for _, tc := range cases {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				var generates, configured atomic.Int32
				s := testkit.MustSession(t, sdk.Agent{Name: "original", Parameters: agentctx.AgentParameters{SystemPrompt: "original prompt", Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
					generates.Add(1)
					return testkit.Completion("unexpected"), nil
				})}, Callbacks: sdk.AgentCallbacks{Configure: func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
					configured.Add(1)
					name, prompt := "must not publish", "must not publish"
					return sdk.AgentUpdate{Name: &name, Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}, Callbacks: tc.patch}, nil
				}}})
				task, err := startTask(s, "go")
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				if _, err := task.Wait(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) || s.Snapshot().State != sdk.AgentFailed {
					t.Fatalf("Configure patch error = %v; want rejected %s", err, tc.name)
				}
				definition := s.Definition()
				if generates.Load() != 0 || configured.Load() != 1 || definition.Name != "original" || definition.Parameters.SystemPrompt != "original prompt" || definition.Callbacks.Configure == nil {
					t.Fatalf("invalid patch altered baseline or generated: definition=%+v configured=%d generated=%d", definition, configured.Load(), generates.Load())
				}
			})
		}
	}
}
