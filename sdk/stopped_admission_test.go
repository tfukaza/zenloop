package sdk_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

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
				if r.Messages().Len() != 3 || r.Messages().At(0).Text() != "begin" || r.Messages().At(1).Text() != "[System notice]\nAgent configuration updated." || r.Messages().At(2).Text() != "resume" || !strings.Contains(r.SystemPrompt(), "updated while stopped") {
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
	task, err := sdk.StartTaskForTest(s, "begin")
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
		{"message", sdk.Operation{Message: &message}},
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
	resumed, err := sdk.StartTaskForTest(s, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := resumed.Wait(ctx); err != nil || result.Text != "done" {
		t.Fatalf("explicit resume: %+v, %v", result, err)
	}
	message = "accepted after resume"
	op, err := s.Submit(ctx, sdk.Operation{Message: &message})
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
	stopped, first, err := sdk.SpawnForTest(s, "worker", "cancel me", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitEntry("cancel me")
	first.Cancel()
	if _, err := first.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	_, occupying, err := sdk.SpawnForTest(s, "worker", "occupy", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitEntry("occupy")
	if task, err := sdk.StartTaskForTest(stopped, "rejected start"); task != nil || !errors.Is(err, sdk.ErrWorkCapacity) {
		t.Fatalf("capacity rejection: task=%v error=%v", task, err)
	}
	if stopped.Snapshot().Status != sdk.AgentStopped {
		t.Fatal("failed restart removed stopped state")
	}
	message := "rejected message"
	if handle, err := stopped.Submit(ctx, sdk.Operation{Message: &message}); handle != nil || !errors.Is(err, sdk.ErrAgentStopped) {
		t.Fatalf("stopped admission: handle=%v error=%v", handle, err)
	}
	occupying.Cancel()
	if _, err := occupying.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	resumed, err := sdk.StartTaskForTest(stopped, "resume")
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
