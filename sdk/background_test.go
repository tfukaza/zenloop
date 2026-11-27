package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestBackgroundToolCompletesAndResumesIdleAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	var calls atomic.Int32
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("slow"), Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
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
	m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return batch(model.NewToolCall(model.ToolCallInput{ID: "launch", Name: "slow", Arguments: json.RawMessage(`{"background":true}`)})), nil
		case 2:
			if r.Messages().Len() != 4 || !strings.Contains(r.Messages().At(3).Text(), "<background-work>") {
				t.Errorf("missing active reminder: %+v", r.Messages())
			}
			return completion("launched"), nil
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
			return completion("done"), nil
		default:
			t.Error("extra inference")
			return completion("unexpected"), nil
		}
	})
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{wrapped}})
	subscription, err := s.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Close()
	task, err := sdk.StartTaskForTest(s, "go")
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
	awaitSignal(t, subscription.Changed, "background history notification")
	retained := s.Background()
	handle, ok := s.Work(retained[0].ID)
	if !ok || handle.ID() != retained[0].ID || handle.Snapshot().Status != work.Completed {
		t.Fatal("retained background lookup failed")
	}
	if calls.Load() != 3 || len(s.Tasks()) != 2 || len(s.Background()) != 1 || s.Background()[0].Status != work.Completed {
		t.Fatalf("calls=%d tasks=%d work=%+v", calls.Load(), len(s.Tasks()), s.Background())
	}
}

func TestSpawnRetainsChildAndDeliversResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	child := &sdk.Agent{Name: "reviewer", Description: "Review code", Parameters: agentctx.AgentParameters{Model: modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if r.Messages().Len() != 1 || r.Messages().At(0).Text() != "review task" {
			t.Errorf("child history %+v", r.Messages())
		}
		close(entered)
		select {
		case <-release:
			return completion("review findings"), nil
		case <-c.Done():
			return model.Response{}, c.Err()
		}
	})}}
	var rootCalls atomic.Int32
	s := mustSession(t, sdk.Agent{Name: "parent", Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		rootCalls.Add(1)
		if r.Messages().Len() != 1 || !strings.Contains(r.Messages().At(0).Text(), "review findings") {
			t.Errorf("parent result %+v", r.Messages())
		}
		return completion("ack"), nil
	})}, Subagents: []*sdk.Agent{child}})
	a, task, err := sdk.SpawnForTest(s, "reviewer", "review task", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "child model")
	if len(s.Agents()) != 2 || a.Snapshot().ParentID != s.ID() || a.ID() == s.ID() {
		t.Fatal("roster identity")
	}
	lookup, ok := s.Agent(a.ID())
	if !ok || lookup != a {
		t.Fatal("lookup")
	}
	if len(s.Background()) != 1 || s.Background()[0].ID != task.ID() || len(a.Background()) != 0 {
		t.Fatal("direct scope")
	}
	close(release)
	if _, err = task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if rootCalls.Load() != 1 || a.History().Len() != 2 || len(s.Agents()) != 2 {
		t.Fatal("child history/result not retained")
	}
}

func TestBackgroundCapacityAndWaitCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		close(entered)
		select {
		case <-release:
			return tool.Text("ok"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("ack"), nil })}, Tools: []tool.Tool{wrapped}})
	if err = s.SetWorkLimits(sdk.WorkLimits{MaxBackgroundTools: 1}); err != nil {
		t.Fatal(err)
	}
	handle, err := s.StartTool("hold", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "held tool")
	if _, err = s.StartTool("hold", json.RawMessage(`{}`)); !errors.Is(err, sdk.ErrWorkCapacity) {
		t.Fatalf("capacity %v", err)
	}
	wait, stop := context.WithCancel(ctx)
	stop()
	if _, err = handle.Wait(wait); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if handle.Status() != work.Running {
		t.Fatal("wait canceled work")
	}
	close(release)
	if value, err := handle.Wait(ctx); err != nil || string(value.Data) != `{"text":"ok"}` {
		t.Fatalf("result %v %v", value, err)
	}
	first, err := handle.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first.Data[0] = 'x'
	second, err := handle.Wait(ctx)
	if err != nil || string(second.Data) != `{"text":"ok"}` {
		t.Fatal("Wait returned shared result bytes")
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}
