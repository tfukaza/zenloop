package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/work"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestBackgroundCapacityAndWaitCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("ack"), nil })}, Tools: []tool.Tool{wrapped}})
	if err = s.SetWorkLimits(sdk.WorkLimits{MaxBackgroundTools: 1}); err != nil {
		t.Fatal(err)
	}
	handle, err := s.StartTool("hold", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "held tool")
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

func TestShrinkingBackgroundLimitsDoesNotPreemptWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	entered := make(chan struct{}, 2)
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("hold"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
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
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("ack"), nil })}, Tools: []tool.Tool{wrapped}})
	handles := make([]*sdk.ToolRun, 0, 2)
	for range 2 {
		h, err := s.StartTool("hold", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, h)
		testkit.AwaitSignal(t, entered, "tool entry")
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
