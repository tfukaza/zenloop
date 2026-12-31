package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestIdleAgentWakesWithItsExistingConversation(t *testing.T) {
	for _, childCase := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "child"}[childCase], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			broker := testkit.LifecycleBroker(t)
			sender, err := broker.Register(ctx, "sender")
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			delivered := make(chan struct{})
			worker := &sdk.Agent{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				n := calls.Add(1)
				if r.Messages().Len() != int(2*n-1) || r.Messages().At(0).Text() != "first" {
					t.Errorf("call %d lost conversation: %+v", n, r.Messages())
				}
				switch n {
				case 1:
				case 2:
					if r.Messages().At(r.Messages().Len()-1).Text() != "second" {
						t.Errorf("queued message: %+v", r.Messages())
					}
				case 3:
					if !strings.Contains(r.Messages().At(r.Messages().Len()-1).Text(), "third") {
						t.Errorf("broker message: %+v", r.Messages())
					}
					close(delivered)
				default:
					t.Errorf("unsolicited model call %d", n)
				}
				return testkit.Completion("response"), nil
			})}}
			root := worker
			if childCase {
				root = &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("ack"), nil })}, Subagents: []*sdk.Agent{worker}}
			}
			s, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			a := s
			var first *sdk.TestRun
			if childCase {
				a, first = assignChild(t, a, "worker", "first")
			} else if first, err = startTask(a, "first"); err != nil {
				t.Fatal(err)
			}
			if _, err = first.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if err = s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			id := a.ID()
			if a.Snapshot().Status != sdk.AgentIdle || calls.Load() != 1 {
				t.Fatal("agent did not remain idle")
			}
			second := "second"
			queued, err := a.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: second}})
			if err != nil {
				t.Fatal(err)
			}
			taskErr := queued.Wait(ctx)
			task := a.CurrentRunForTest()
			err = taskErr
			if err != nil {
				t.Fatal(err)
			}
			if _, err = task.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if err = s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err = sender.Send(ctx, a.ID(), messaging.Outgoing{Body: "third"}); err != nil {
				t.Fatal(err)
			}
			testkit.AwaitSignal(t, delivered, "idle broker wake")
			if err = s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			if a.ID() != id || a.Snapshot().Status != sdk.AgentIdle || len(sdk.RunSlotForTest(a)) != 1 || calls.Load() != 3 || a.History().Len() != 6 {
				t.Fatalf("retained agent: %+v calls=%d history=%+v", a.Snapshot(), calls.Load(), a.History())
			}
		})
	}
}

func TestDeleteIdleAgentReleasesStateAndRejectsStaleAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	broker := testkit.LifecycleBroker(t)
	sender, err := broker.Register(ctx, "sender")
	if err != nil {
		t.Fatal(err)
	}
	m := testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("retained outcome"), nil
	})
	bg, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("background"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		t.Error("deleted tool ran")
		return nil, nil
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{bg}}
	dir := t.TempDir()
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Subagents: []*sdk.Agent{child}}, sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: dir, Messaging: broker})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	a, task := assignChild(t, s, "child", "work")
	original, err := task.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(dir, s.ID(), a.ID()+".jsonl")
	if _, err = os.Stat(transcript); err != nil {
		t.Fatal(err)
	}
	if err = a.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Agent(a.ID()); ok {
		t.Fatal("deleted agent remains indexed")
	}
	if len(s.Agents()) != 1 || a.History().Len() != 0 || a.ContextWindow().Len() != 0 || a.CurrentRunForTest() != nil || a.Snapshot().Status != sdk.AgentDeleted {
		t.Fatalf("deleted state retained: %+v", a.Snapshot())
	}
	if _, err = os.Stat(transcript); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("transcript remains: %v", err)
	}
	if _, err = sender.Send(ctx, a.ID(), messaging.Outgoing{Body: "late"}); err == nil {
		t.Fatal("deleted inbox accepted delivery")
	}
	message := "late"
	checks := []struct {
		name string
		call func() error
	}{
		{"start", func() error { _, err := startTask(a, "late"); return err }},
		{"submit", func() error {
			_, err := a.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}})
			return err
		}},
		{"update", func() error { _, err := a.Update(ctx, sdk.AgentUpdate{}); return err }},
		{"edit", func() error {
			return a.EditContext(ctx, func(sdk.ContextEditContext) error { t.Error("deleted editor ran"); return nil })
		}},
		{"spawn", func() error {
			_, err := a.PrepareChildren(sdk.SpawnRequest{Name: "unknown", Instruction: "late"})
			return err
		}},
		{"tool", func() error { _, err := a.StartTool("background", json.RawMessage(`{}`)); return err }},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.call(); !errors.Is(err, sdk.ErrAgentDeleted) {
				t.Fatalf("got %v", err)
			}
		})
	}
	again, err := task.Wait(ctx)
	if err != nil || !reflect.DeepEqual(again, original) {
		t.Fatalf("issued outcome changed: %+v %v", again, err)
	}
	task.Cancel()
	if err = a.Delete(ctx); err != nil {
		t.Fatalf("repeat deletion: %v", err)
	}
	if _, err = startTask(s, "parent still alive"); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteSubtreeCancelsOwnedWorkAndPreservesSibling(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{}, 2)
	blocked := testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		entered <- struct{}{}
		<-c.Done()
		return model.Response{}, c.Err()
	})
	plain := testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("ok"), nil })
	toolEntered, toolCanceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("held"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		close(toolEntered)
		<-c.Done()
		close(toolCanceled)
		<-release
		return nil, c.Err()
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	leaf := &sdk.Agent{Name: "leaf", Description: "leaf", Parameters: agentctx.AgentParameters{Model: blocked}}
	spawnsLeaf := testkit.NewScriptedModel(t, "branch", testkit.CallsTool("spawn_agent", map[string]string{"name": "leaf", "instruction": "work"}), testkit.ModelStep(blocked))
	branch := &sdk.Agent{Name: "branch", Description: "branch", Parameters: agentctx.AgentParameters{Model: spawnsLeaf}, Tools: []tool.Tool{wrapped}, Subagents: []*sdk.Agent{leaf}}
	sibling := &sdk.Agent{Name: "sibling", Description: "sibling", Parameters: agentctx.AgentParameters{Model: plain}}
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: plain}, Subagents: []*sdk.Agent{branch, sibling}})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	// The branch's model spawns the leaf, then both block in their next model calls.
	a, first := assignChild(t, s, "branch", "work")
	testkit.AwaitSignal(t, entered, "first blocked model")
	testkit.AwaitSignal(t, entered, "second blocked model")
	descendant, second := spawnedChild(t, a, "leaf")
	other, otherTask := assignChild(t, s, "sibling", "work")
	if _, err = otherTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := a.StartTool("held", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, toolEntered, "owned tool")
	message := "must not run"
	pending, err := a.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}})
	if err != nil {
		t.Fatal(err)
	}
	expired, expire := context.WithCancel(ctx)
	expire()
	if err = a.Delete(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait cancellation: %v", err)
	}
	testkit.AwaitSignal(t, toolCanceled, "tool cancellation")
	if err = pending.Wait(ctx); !errors.Is(err, sdk.ErrAgentDeleted) {
		t.Fatalf("pending admission result: %v", err)
	}
	if _, err = startTask(descendant, "late"); !errors.Is(err, sdk.ErrAgentDeleted) {
		t.Fatalf("descendant admission: %v", err)
	}
	joined := make(chan error, 1)
	go func() { joined <- a.Delete(ctx) }()
	select {
	case err := <-joined:
		t.Fatalf("Delete returned before tool cleanup: %v", err)
	default:
	}
	close(release)
	if err = testkit.AwaitError(t, joined, "subtree cleanup"); err != nil {
		t.Fatal(err)
	}
	for _, task := range []*sdk.TestRun{first, second} {
		if _, err = task.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("task cancellation: %v", err)
		}
	}
	if _, err = job.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("tool cancellation: %v", err)
	}
	for _, deleted := range []*sdk.Session{a, descendant} {
		if _, ok := s.Agent(deleted.ID()); ok {
			t.Fatal("deleted descendant indexed")
		}
	}
	if _, ok := s.Agent(other.ID()); !ok {
		t.Fatal("sibling deleted")
	}
	queued := "more"
	op, err := other.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: queued}})
	if err != nil {
		t.Fatal(err)
	}
	nextErr := op.Wait(ctx)
	next := other.CurrentRunForTest()
	err = nextErr
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRunEndDeleteForAllOutcomes(t *testing.T) {
	failure := errors.New("provider failed")
	for _, outcome := range []string{"success", "failure", "cancel"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			entered := make(chan struct{})
			m := testkit.ModelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
				close(entered)
				switch outcome {
				case "failure":
					return model.Response{}, failure
				case "cancel":
					<-c.Done()
					return model.Response{}, c.Err()
				default:
					return testkit.Completion("final"), nil
				}
			})
			s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, RunEnd: agentctx.RunEndDelete}})
			root := s
			task, err := startTask(s, "work")
			if err != nil {
				t.Fatal(err)
			}
			testkit.AwaitSignal(t, entered, "model entry")
			if outcome == "cancel" {
				task.Cancel()
			}
			result, err := task.Wait(ctx)
			switch outcome {
			case "success":
				if err != nil || result.Text != "final" {
					t.Fatalf("result %+v %v", result, err)
				}
			case "failure":
				if !errors.Is(err, failure) {
					t.Fatal(err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			}
			if err = s.WaitClosed(ctx); err != nil {
				t.Fatal(err)
			}
			if len(s.Agents()) != 0 || root.Snapshot().Status != sdk.AgentDeleted || !s.Closed() {
				t.Fatalf("root deletion status: %+v closed=%v", root.Snapshot(), s.Closed())
			}
			if _, err = startTask(s, "again"); !errors.Is(err, sdk.ErrAgentDeleted) {
				t.Fatalf("deleted root start: %v", err)
			}
			if err = root.Delete(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRunEndDeleteUsesConfigurationAndQueuedUpdates(t *testing.T) {
	for _, source := range []string{"configure", "update"} {
		for _, value := range []agentctx.RunEndAction{agentctx.RunEndIdle, agentctx.RunEndDelete} {
			t.Run(source+"/"+string(value), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				opposite := agentctx.RunEndDelete
				if value == agentctx.RunEndDelete {
					opposite = agentctx.RunEndIdle
				}
				definition := sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil }), RunEnd: opposite}}
				if source == "configure" {
					definition.Callbacks.Configure = func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
						return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{RunEnd: &value}}, nil
					}
				}
				s := testkit.MustSession(t, definition)
				var task *sdk.TestRun
				var err error
				if source == "update" {
					desired := value
					op, e := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{RunEnd: &desired}})
					if e != nil {
						t.Fatal(e)
					}
					desired = opposite // Admission must own the patch value.
					err = op.Wait(ctx)
					if err == nil {
						task, err = startTask(s, "work")
					}
				} else {
					task, err = startTask(s, "work")
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err = task.Wait(ctx); err != nil {
					t.Fatal(err)
				}
				if err = s.WaitIdle(ctx); err != nil {
					t.Fatal(err)
				}
				_, exists := s.Agent(s.ID())
				if exists == (value == agentctx.RunEndDelete) {
					t.Fatalf("source %s value %s roster %+v", source, value, s.Agents())
				}
			})
		}
	}
}

func TestDisposableChildPublishesItsResultOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{RunEnd: agentctx.RunEndDelete, Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("unique finding"), nil
	})}}
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			return testkit.Completion("ready"), nil
		}
		count := 0
		for _, m := range r.Messages().All() {
			if strings.Contains(m.Text(), "unique finding") {
				count++
			}
		}
		if count != 1 {
			t.Errorf("terminal deliveries=%d messages=%+v", count, r.Messages())
		}
		return testkit.Completion("ack"), nil
	})}, Subagents: []*sdk.Agent{child}})
	// The parent has started, so the child's ended task is reported to it.
	ready, err := startTask(s, "ready")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ready.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	a, task := assignChild(t, s, "child", "work")
	if result, err := task.Wait(ctx); err != nil || result.Text != "unique finding" {
		t.Fatalf("issued result %+v %v", result, err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Agent(a.ID()); ok || a.History().Len() != 0 || calls.Load() != 2 {
		t.Fatalf("child not deleted or extra continuation: calls=%d", calls.Load())
	}
	if s.Closed() {
		t.Fatal("child deletion ended the session")
	}
}

// Ending the parent while a child initializes cancels the initialization and
// joins it, whether the host prepares the child or the parent's model spawns it.
func TestEndingJoinsChildInitialization(t *testing.T) {
	for _, tc := range []struct {
		name    string
		delete  bool
		spawned bool
		// rejection is what the interrupted preparation or spawn tool reports; a
		// tool whose task the ending canceled reports the cancellation.
		rejection error
		remaining int
	}{
		{"delete/prepared", true, false, sdk.ErrSessionClosed, 0},
		{"delete/spawned", true, true, context.Canceled, 0},
		{"close/prepared", false, false, sdk.ErrSessionClosed, 1},
		{"close/spawned", false, true, context.Canceled, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				gate := &testkit.GatedChildRegistration{Broker: testkit.LifecycleBroker(t), Entered: make(chan struct{}), Canceled: make(chan struct{}), Release: make(chan struct{})}
				child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "child")}}
				root := testkit.NewScriptedModel(t, "root")
				if tc.spawned {
					root.Then(testkit.CallsTool("spawn_agent", map[string]string{"name": "child", "instruction": "work"}))
				}
				rejected := make(chan error, 1)
				s, err := sdk.NewSession(t.Context(), &sdk.Agent{
					Parameters: agentctx.AgentParameters{Model: root},
					Subagents:  []*sdk.Agent{child},
					Callbacks:  sdk.AgentCallbacks{AfterTool: []tool.AfterCallCallback{func(c tool.CallResultContext) { rejected <- c.Err }}},
				}, sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: t.TempDir(), Messaging: gate})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					select {
					case <-gate.Release:
					default:
						close(gate.Release)
					}
					_ = s.Close(context.Background())
				})
				if tc.spawned {
					if _, err = startTask(s, "delegate"); err != nil {
						t.Fatal(err)
					}
				} else {
					go func() {
						_, err := s.PrepareChildren(sdk.SpawnRequest{Name: "child", Instruction: "work"})
						rejected <- err
					}()
				}
				testkit.AwaitSignal(t, gate.Entered, "initializing child")
				end := s.Close
				if tc.delete {
					end = s.Delete
				}
				expired, expire := context.WithCancel(ctx)
				expire()
				if err = end(expired); !errors.Is(err, context.Canceled) {
					t.Fatalf("expired wait: %v", err)
				}
				testkit.AwaitSignal(t, gate.Canceled, "initialization cancellation")
				done := make(chan error, 1)
				go func() { done <- end(ctx) }()
				// With every other goroutine blocked, an ending that skipped the join has returned.
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("ending did not join initialization: %v", err)
				default:
				}
				close(gate.Release)
				if err = testkit.AwaitError(t, rejected, "initialization rejection"); !errors.Is(err, tc.rejection) {
					t.Fatalf("interrupted initialization: %v, want %v", err, tc.rejection)
				}
				if err = testkit.AwaitError(t, done, "ending cleanup"); err != nil {
					t.Fatal(err)
				}
				if len(s.Agents()) != tc.remaining {
					t.Fatalf("late child published: %+v", s.Agents())
				}
			})
		})
	}
}

func TestDeleteJoinsAnExecutingProcessor(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}, Callbacks: sdk.AgentCallbacks{}}, testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
		if c.Event.Kind == "task_end" {
			close(entered)
			<-c.Done()
			close(canceled)
			<-release
		}
	}}))
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	task, err := startTask(s, "work")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "task-end callback")
	expired, expire := context.WithCancel(ctx)
	expire()
	if err = s.Delete(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("deletion wait: %v", err)
	}
	testkit.AwaitSignal(t, canceled, "callback cancellation")
	if _, err = startTask(s, "late"); !errors.Is(err, sdk.ErrAgentDeleted) {
		t.Fatalf("admission during callback cleanup: %v", err)
	}
	joined := make(chan error, 1)
	go func() { joined <- s.Delete(ctx) }()
	select {
	case err := <-joined:
		t.Fatalf("Delete skipped callback: %v", err)
	default:
	}
	select {
	case <-task.Done():
		t.Fatal("task completed before final callback returned")
	default:
	}
	close(release)
	if err = testkit.AwaitError(t, joined, "callback cleanup"); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, task.Done(), "retained task completion")
}

func TestAutomaticDeletionReportsCleanupFailureWithoutChangingTaskResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cleanupErr := errors.New("unregister cleanup failed")
	hooks := &testkit.InboxHooks{}
	broker := testkit.HookedBroker{Broker: testkit.LifecycleBroker(t), Hooks: hooks}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{RunEnd: agentctx.RunEndDelete, Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("finished"), nil
	})}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	hooks.FailUnregister(s.ID(), cleanupErr)
	task, err := startTask(s, "work")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(ctx)
	if err != nil || result.Text != "finished" {
		t.Fatalf("task result: %+v %v", result, err)
	}
	if err = errors.Join(s.WaitIdle(ctx), s.Delete(ctx), s.WaitClosed(ctx), s.CleanupError()); err != nil {
		t.Fatalf("later queries reported automatic deletion cleanup: %v", err)
	}
	if again, err := task.Wait(ctx); err != nil || !reflect.DeepEqual(again, result) {
		t.Fatalf("cleanup changed successful task: %+v %v", again, err)
	}
}

type lifecycleConsumeGate struct {
	messaging.Broker
	entered chan struct{}
}

func (b lifecycleConsumeGate) Register(ctx context.Context, id string) (messaging.Agent, error) {
	a, err := b.Broker.Register(ctx, id)
	if err != nil {
		return nil, err
	}
	return lifecycleGatedInbox{Agent: a, entered: b.entered}, nil
}

type lifecycleGatedInbox struct {
	messaging.Agent
	entered chan struct{}
}

func (a lifecycleGatedInbox) Consume(ctx context.Context, _ messaging.ReadOptions, _ messaging.Handler) (int, error) {
	close(a.entered)
	<-ctx.Done()
	return 0, ctx.Err()
}

func TestDeleteDoesNotReportCanceledSchedulingAsFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	base := testkit.LifecycleBroker(t)
	broker := lifecycleConsumeGate{Broker: base, entered: entered}
	sender, err := base.Register(ctx, "sender")
	if err != nil {
		t.Fatal(err)
	}
	var failures atomic.Int32
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("deleted queued task inferred")
		return testkit.Completion("unexpected"), nil
	})}, Callbacks: sdk.AgentCallbacks{}}, testkit.WithTraceConfig(sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker}, testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
		if c.Event.Kind == "scheduling_failed" {
			failures.Add(1)
		}
	}})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if _, err := sender.Send(ctx, s.ID(), messaging.Outgoing{Body: "queued"}); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "scheduler inbox reservation")
	if tasks := sdk.RunSlotForTest(s); len(tasks) != 0 {
		t.Fatalf("idle reservation admitted %d tasks before delivery", len(tasks))
	}
	if err = s.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if tasks := sdk.RunSlotForTest(s); len(tasks) != 0 {
		t.Fatalf("canceled idle admission created %d tasks", len(tasks))
	}
	if failures.Load() != 0 {
		t.Fatalf("normal deletion emitted %d scheduling failures", failures.Load())
	}
}

func TestCanceledAgentAcceptsConfigurationButRequiresExplicitStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	var calls atomic.Int32
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{
		SystemPrompt: "original prompt",
		Model: testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
			switch calls.Add(1) {
			case 1:
				close(entered)
				<-c.Done()
				<-release
				return model.Response{}, c.Err()
			case 2:
				if r.Messages().Len() != 2 || r.Messages().At(0).Text() != "begin" || r.Messages().At(1).Text() != "resume" || !strings.Contains(r.SystemPrompt(), "updated while stopped") {
					t.Errorf("rejected operation changed resumed request: %+v", r)
				}
			case 3:
				if r.Messages().Len() == 0 || r.Messages().At(r.Messages().Len()-1).Text() != "accepted after resume" {
					t.Errorf("queued follow-up missing: %+v", r.Messages())
				}
			default:
				t.Error("unexpected automatic model call")
			}
			return testkit.Completion("done"), nil
		}),
	}})
	task, err := startTask(s, "begin")
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "initial model request")
	s.Stop()

	message := "rejected message"
	operations := []struct {
		name string
		op   sdk.Operation
	}{
		{"message", sdk.Operation{Input: &sdk.UserMessage{Text: message}}},
		{"completion", sdk.Operation{Completion: &sdk.BackgroundCompletion{ID: "external", Kind: "tool", Text: "rejected completion"}}},
	}
	for _, phase := range []string{"canceling", "stopped"} {
		if phase == "stopped" {
			unblock.Do(func() { close(release) })
			if _, err := task.Wait(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled task: %v", err)
			}
			if s.Snapshot().Status != sdk.AgentStopped {
				t.Fatal("agent did not remain stopped")
			}
		}
		for _, operation := range operations {
			handle, err := s.Submit(ctx, operation.op)
			if handle != nil || !errors.Is(err, sdk.ErrAgentStopped) {
				t.Fatalf("%s %s: handle=%v error=%v", phase, operation.name, handle, err)
			}
		}
	}
	prompt := "updated while stopped"
	update, err := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
	if err != nil {
		t.Fatal(err)
	}
	err = update.Wait(ctx)
	if err != nil {
		t.Fatalf("stopped update err=%v", err)
	}
	if s.Parameters().SystemPrompt != prompt || s.Snapshot().Status != sdk.AgentStopped {
		t.Fatal("configuration resumed stopped agent or did not apply")
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("rejected operation restarted the agent")
	}
	resumed, err := startTask(s, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := resumed.Wait(ctx); err != nil || result.Text != "done" {
		t.Fatalf("explicit resume: %+v, %v", result, err)
	}
	message = "accepted after resume"
	op, err := s.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}})
	if err != nil {
		t.Fatal(err)
	}
	followupErr := op.Wait(ctx)
	followup := s.CurrentRunForTest()
	err = followupErr
	if err != nil {
		t.Fatal(err)
	}
	if _, err := followup.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("model calls=%d", calls.Load())
	}
}

func TestStoppedAgentResumesWhenSubagentTreeIsFull(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan string, 2)
	childModel := testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if r.Messages().Len() == 0 {
			t.Error("child received empty history")
			return testkit.Completion("unexpected"), nil
		}
		instruction := r.Messages().At(r.Messages().Len() - 1).Text()
		if instruction == "resume" {
			if r.Messages().Len() != 2 || r.Messages().At(0).Text() != "cancel me" {
				t.Errorf("failed restart changed history: %+v", r.Messages())
			}
			return testkit.Completion("resumed"), nil
		}
		select {
		case entered <- instruction:
		case <-c.Done():
			return model.Response{}, c.Err()
		}
		<-c.Done()
		return model.Response{}, c.Err()
	})
	s := testkit.MustSession(t, sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })},
		Subagents:  []*sdk.Agent{{Name: "worker", Description: "Worker", Parameters: agentctx.AgentParameters{Model: childModel}}},
	})
	if err := s.SetWorkLimits(sdk.WorkLimits{MaxSubagents: 2}); err != nil {
		t.Fatal(err)
	}
	waitEntry := func(want string) {
		t.Helper()
		select {
		case got := <-entered:
			if got != want {
				t.Fatalf("entry=%q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	stopped, first := assignChild(t, s, "worker", "cancel me")
	waitEntry("cancel me")
	first.Cancel()
	if _, err := first.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	_, occupying := assignChild(t, s, "worker", "occupy")
	waitEntry("occupy")
	if stopped.Snapshot().Status != sdk.AgentStopped {
		t.Fatal("stopped child lost its state")
	}
	message := "rejected message"
	if handle, err := stopped.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}}); handle != nil || !errors.Is(err, sdk.ErrAgentStopped) {
		t.Fatalf("stopped admission: handle=%v error=%v", handle, err)
	}
	resumed, err := startTask(stopped, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := resumed.Wait(ctx); err != nil || result.Text != "resumed" {
		t.Fatalf("resume: %+v %v", result, err)
	}
	occupying.Cancel()
	if _, err := occupying.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}
