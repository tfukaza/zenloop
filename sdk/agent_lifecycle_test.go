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
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func lifecycleBroker(t *testing.T) messaging.Broker {
	t.Helper()
	b, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 16, MaxChannels: 16, MaxPendingMessages: 64, MaxPendingBytes: 100000, MaxInboxMessages: 16, MaxInboxBytes: 10000, MaxMessageBytes: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	return b
}

func TestIdleAgentWakesWithItsExistingConversation(t *testing.T) {
	for _, childCase := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "child"}[childCase], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			broker := lifecycleBroker(t)
			sender, err := broker.Register(ctx, "sender")
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			delivered := make(chan struct{})
			worker := &sdk.Agent{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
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
				return completion("response"), nil
			})}}
			root := worker
			if childCase {
				root = &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("ack"), nil })}, Subagents: []*sdk.Agent{worker}}
			}
			s, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			a := s
			var first *sdk.Task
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
			task, err := queued.Wait(ctx)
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
			awaitSignal(t, delivered, "idle broker wake")
			if err = s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			if a.ID() != id || a.Snapshot().Status != sdk.AgentIdle || len(a.Tasks()) != 3 || calls.Load() != 3 || a.History().Len() != 6 {
				t.Fatalf("retained agent: %+v calls=%d history=%+v", a.Snapshot(), calls.Load(), a.History())
			}
		})
	}
}

func TestDeleteIdleAgentReleasesStateAndRejectsStaleAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	broker := lifecycleBroker(t)
	sender, err := broker.Register(ctx, "sender")
	if err != nil {
		t.Fatal(err)
	}
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return completion("retained outcome"), nil
	})
	bg, err := tool.WithExecution(tooltest.Fixture{Spec: spec("background"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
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
	if len(s.Agents()) != 1 || a.History().Len() != 0 || a.ContextWindow().Len() != 0 || len(a.Tasks()) != 1 || a.Snapshot().Status != sdk.AgentDeleted {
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
		{"spawn", func() error { _, err := a.Spawn(sdk.SpawnRequest{Name: "unknown", Instruction: "late"}); return err }},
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
	blocked := modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
		entered <- struct{}{}
		<-c.Done()
		return model.Response{}, c.Err()
	})
	plain := modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("ok"), nil })
	toolEntered, toolCanceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("held"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
	spawnsLeaf := newScriptedModel(t, "branch", callsTool("spawn_agent", map[string]string{"name": "leaf", "instruction": "work"}), modelStep(blocked))
	branch := &sdk.Agent{Name: "branch", Description: "branch", Parameters: agentctx.AgentParameters{Model: spawnsLeaf}, Tools: []tool.Tool{wrapped}, Subagents: []*sdk.Agent{leaf}}
	sibling := &sdk.Agent{Name: "sibling", Description: "sibling", Parameters: agentctx.AgentParameters{Model: plain}}
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: plain}, Subagents: []*sdk.Agent{branch, sibling}})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	// The branch's model spawns the leaf, then both block in their next model calls.
	a, first := assignChild(t, s, "branch", "work")
	awaitSignal(t, entered, "first blocked model")
	awaitSignal(t, entered, "second blocked model")
	descendant, second := spawnedChild(t, a, "leaf")
	other, otherTask := assignChild(t, s, "sibling", "work")
	if _, err = otherTask.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := a.StartTool("held", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, toolEntered, "owned tool")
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
	awaitSignal(t, toolCanceled, "tool cancellation")
	if _, err = pending.Wait(ctx); !errors.Is(err, sdk.ErrAgentDeleted) {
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
	if err = awaitError(t, joined, "subtree cleanup"); err != nil {
		t.Fatal(err)
	}
	for _, task := range []*sdk.Task{first, second} {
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
	next, err := op.Wait(ctx)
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

func TestDeleteOnTaskEndForAllOutcomes(t *testing.T) {
	failure := errors.New("provider failed")
	for _, outcome := range []string{"success", "failure", "cancel"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			entered := make(chan struct{})
			m := modelFunc(func(c context.Context, _ model.Request) (model.Response, error) {
				close(entered)
				switch outcome {
				case "failure":
					return model.Response{}, failure
				case "cancel":
					<-c.Done()
					return model.Response{}, c.Err()
				default:
					return completion("final"), nil
				}
			})
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, DeleteOnTaskEnd: true}})
			root := s
			task, err := startTask(s, "work")
			if err != nil {
				t.Fatal(err)
			}
			awaitSignal(t, entered, "model entry")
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

func TestDeleteOnTaskEndUsesConfigurationAndQueuedUpdates(t *testing.T) {
	for _, source := range []string{"configure", "update"} {
		for _, value := range []bool{false, true} {
			t.Run(source+"/"+map[bool]string{false: "retain", true: "delete"}[value], func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				definition := sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil }), DeleteOnTaskEnd: !value}}
				if source == "configure" {
					definition.Callbacks.Configure = func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
						return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{DeleteOnTaskEnd: &value}}, nil
					}
				}
				s := mustSession(t, definition)
				var task *sdk.Task
				var err error
				if source == "update" {
					desired := value
					op, e := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{DeleteOnTaskEnd: &desired}})
					if e != nil {
						t.Fatal(e)
					}
					desired = !desired // Admission must own the patch value.
					_, err = op.Wait(ctx)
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
				if exists == value {
					t.Fatalf("source %s value %v roster %+v", source, value, s.Agents())
				}
			})
		}
	}
}

func TestDisposableChildPublishesItsResultOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{DeleteOnTaskEnd: true, Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("unique finding"), nil })}}
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			return completion("ready"), nil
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
		return completion("ack"), nil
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
				gate := &gatedChildRegistration{Broker: lifecycleBroker(t), entered: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
				child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "child")}}
				root := newScriptedModel(t, "root")
				if tc.spawned {
					root.then(callsTool("spawn_agent", map[string]string{"name": "child", "instruction": "work"}))
				}
				rejected := make(chan error, 1)
				s, err := sdk.NewSession(t.Context(), &sdk.Agent{
					Parameters: agentctx.AgentParameters{Model: root},
					Subagents:  []*sdk.Agent{child},
					Callbacks:  sdk.AgentCallbacks{AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) { rejected <- c.Err }}},
				}, sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: t.TempDir(), Messaging: gate})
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
				awaitSignal(t, gate.entered, "initializing child")
				end := s.Close
				if tc.delete {
					end = s.Delete
				}
				expired, expire := context.WithCancel(ctx)
				expire()
				if err = end(expired); !errors.Is(err, context.Canceled) {
					t.Fatalf("expired wait: %v", err)
				}
				awaitSignal(t, gate.canceled, "initialization cancellation")
				done := make(chan error, 1)
				go func() { done <- end(ctx) }()
				// With every other goroutine blocked, an ending that skipped the join has returned.
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("ending did not join initialization: %v", err)
				default:
				}
				close(gate.release)
				if err = awaitError(t, rejected, "initialization rejection"); !errors.Is(err, tc.rejection) {
					t.Fatalf("interrupted initialization: %v, want %v", err, tc.rejection)
				}
				if err = awaitError(t, done, "ending cleanup"); err != nil {
					t.Fatal(err)
				}
				if len(s.Agents()) != tc.remaining {
					t.Fatalf("late child published: %+v", s.Agents())
				}
			})
		})
	}
}

func TestDeleteCancelsAndJoinsContextEditing(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("unexpected inference")
		return completion("unexpected"), nil
	})}})
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	edited := make(chan error, 1)
	go func() {
		edited <- s.EditContext(ctx, func(c sdk.ContextEditContext) error {
			close(entered)
			<-c.Done()
			close(canceled)
			<-release
			return c.Err()
		})
	}()
	awaitSignal(t, entered, "editor")
	expired, expire := context.WithCancel(ctx)
	expire()
	if err := s.Delete(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("deletion wait: %v", err)
	}
	awaitSignal(t, canceled, "editor cancellation")
	deleted := make(chan error, 1)
	closed := make(chan error, 1)
	go func() { deleted <- s.Delete(ctx) }()
	go func() { closed <- s.Close(ctx) }()
	select {
	case err := <-deleted:
		t.Fatalf("deletion skipped editor: %v", err)
	default:
	}
	close(release)
	if err := awaitError(t, edited, "editor exit"); !errors.Is(err, context.Canceled) {
		t.Fatalf("editor cancellation: %v", err)
	}
	if err := awaitError(t, deleted, "agent deletion"); err != nil {
		t.Fatal(err)
	}
	if err := awaitError(t, closed, "session close"); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteJoinsAnExecutingProcessor(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}, Callbacks: sdk.AgentCallbacks{}}, traceEvents(t, []func(traceObservation){func(c traceObservation) {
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
	awaitSignal(t, entered, "task-end callback")
	expired, expire := context.WithCancel(ctx)
	expire()
	if err = s.Delete(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("deletion wait: %v", err)
	}
	awaitSignal(t, canceled, "callback cancellation")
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
	if err = awaitError(t, joined, "callback cleanup"); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, task.Done(), "retained task completion")
}

func TestAutomaticDeletionReportsCleanupFailureWithoutChangingTaskResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cleanupErr := errors.New("unregister cleanup failed")
	hooks := &inboxHooks{}
	broker := hookedBroker{Broker: lifecycleBroker(t), hooks: hooks}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{DeleteOnTaskEnd: true, Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("finished"), nil })}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	hooks.failUnregister(s.ID(), cleanupErr)
	root := s
	task, err := startTask(s, "work")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(ctx)
	if err != nil || result.Text != "finished" {
		t.Fatalf("task result: %+v %v", result, err)
	}
	if err = s.WaitIdle(ctx); !errors.Is(err, cleanupErr) {
		t.Fatalf("idle cleanup error: %v", err)
	}
	if err = root.Delete(ctx); !errors.Is(err, cleanupErr) {
		t.Fatalf("agent cleanup error: %v", err)
	}
	if err = s.Close(ctx); !errors.Is(err, cleanupErr) {
		t.Fatalf("session cleanup error: %v", err)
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
	base := lifecycleBroker(t)
	broker := lifecycleConsumeGate{Broker: base, entered: entered}
	sender, err := base.Register(ctx, "sender")
	if err != nil {
		t.Fatal(err)
	}
	var failures atomic.Int32
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("deleted queued task inferred")
		return completion("unexpected"), nil
	})}, Callbacks: sdk.AgentCallbacks{}}, withTraceConfig(sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker}, traceEvents(t, []func(traceObservation){func(c traceObservation) {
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
	awaitSignal(t, entered, "scheduler inbox reservation")
	if tasks := s.Tasks(); len(tasks) != 0 {
		t.Fatalf("idle reservation admitted %d tasks before delivery", len(tasks))
	}
	if err = s.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if tasks := s.Tasks(); len(tasks) != 0 {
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
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{
		SystemPrompt: "original prompt",
		Model: modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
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
			return completion("done"), nil
		}),
	}})
	task, err := startTask(s, "begin")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "initial model request")
	task.Cancel()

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
	consuming, err := update.Wait(ctx)
	if err != nil || consuming != nil {
		t.Fatalf("stopped update task=%v err=%v", consuming, err)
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
	followup, err := op.Wait(ctx)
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

func TestFailedRestartPreservesStoppedAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan string, 2)
	childModel := modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if r.Messages().Len() == 0 {
			t.Error("child received empty history")
			return completion("unexpected"), nil
		}
		instruction := r.Messages().At(r.Messages().Len() - 1).Text()
		if instruction == "resume" {
			if r.Messages().Len() != 2 || r.Messages().At(0).Text() != "cancel me" {
				t.Errorf("failed restart changed history: %+v", r.Messages())
			}
			return completion("resumed"), nil
		}
		select {
		case entered <- instruction:
		case <-c.Done():
			return model.Response{}, c.Err()
		}
		<-c.Done()
		return model.Response{}, c.Err()
	})
	s := mustSession(t, sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })},
		Subagents:  []*sdk.Agent{{Name: "worker", Description: "Worker", Parameters: agentctx.AgentParameters{Model: childModel}}},
	})
	if err := s.SetWorkLimits(sdk.WorkLimits{MaxSubagentTasks: 1}); err != nil {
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
	if task, err := startTask(stopped, "rejected start"); task != nil || !errors.Is(err, sdk.ErrWorkCapacity) {
		t.Fatalf("capacity rejection: task=%v error=%v", task, err)
	}
	if stopped.Snapshot().Status != sdk.AgentStopped {
		t.Fatal("failed restart removed stopped state")
	}
	message := "rejected message"
	if handle, err := stopped.Submit(ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}}); handle != nil || !errors.Is(err, sdk.ErrAgentStopped) {
		t.Fatalf("stopped admission: handle=%v error=%v", handle, err)
	}
	occupying.Cancel()
	if _, err := occupying.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	resumed, err := startTask(stopped, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := resumed.Wait(ctx); err != nil || result.Text != "resumed" {
		t.Fatalf("resume: %+v %v", result, err)
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}
