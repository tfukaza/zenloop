package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestAsyncRunRetentionAndWaitIsolation(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
		return completion(req.Messages().At(req.Messages().Len() - 1).Text()), nil
	})}})
	rootID := s.ID()
	r, err := sdk.StartTaskForTest(s, "first")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "provider entry") // Start returned before provider completion.
	if r.Status() != sdk.TaskRunning || r.AgentID() != rootID || r.SessionID() != s.ID() {
		t.Fatal("incorrect task identity/status")
	}
	roster := s.Agents()
	if len(roster) != 1 || roster[0].ID != rootID || roster[0].ActiveTaskID != r.ID() || roster[0].Status != sdk.AgentRunning || s.Closed() {
		t.Fatal("incorrect active roster")
	}
	roster[0].Name = "changed"
	if s.Name() == "changed" {
		t.Fatal("roster aliases config")
	}
	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = r.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait: %v", err)
	}
	if r.Status() != sdk.TaskRunning {
		t.Fatal("wait canceled work")
	}
	if _, err = sdk.StartTaskForTest(s, "rejected"); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("overlap: %v", err)
	}
	close(release)
	first, err := r.Wait(context.Background())
	if err != nil || first.Text != "first" {
		t.Fatalf("result: %+v %v", first, err)
	}
	if s.Snapshot().Status != sdk.AgentIdle || s.ID() != rootID {
		t.Fatal("root not retained idle")
	}
	next, err := sdk.StartTaskForTest(s, "follow-up")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if next.ID() == r.ID() || r.Status() != sdk.TaskCompleted || len(s.Tasks()) != 2 {
		t.Fatal("task identity/retention lost")
	}
	again, err := r.Wait(context.Background())
	if err != nil || !reflect.DeepEqual(again, first) {
		t.Fatal("old outcome changed")
	}
	history := s.History()
	if history.Len() != 4 || history.At(0).Role() != model.User || history.At(0).Text() != "first" || history.At(2).Text() != "follow-up" {
		t.Fatalf("history: %+v", history)
	}
	if err = s.Close(context.Background()); err != nil || !s.Closed() || len(s.Agents()) != 1 {
		t.Fatal("close discarded retained state")
	}
	if _, err = sdk.StartTaskForTest(s, "closed"); !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatalf("closed admission: %v", err)
	}
}

type promptBehavior struct {
	mode  atomic.Int32
	calls atomic.Int32
	t     *testing.T
}

func (b *promptBehavior) SystemPrompt(pc sdk.PromptContext) (string, error) {
	b.calls.Add(1)
	if pc.Agent.Session.ID == "" || pc.Agent.ID == "" || pc.TaskID == "" || pc.Agent.Name != "reviewer" || pc.Agent.Parameters.MaxModelCalls != 32 || pc.ModelCall != int(b.calls.Load()) {
		b.t.Error("missing callback context")
	}
	if pc.Messages.At(0).Role() != model.User {
		b.t.Error("start was not a user message")
	}
	// Mutating callback snapshots must not alter the provider request or transcript.
	edited := pc.Messages.At(0).Input()
	edited.Text = "mutated"
	if pc.Messages.Len() > 1 {
		callInput := pc.Messages.At(1).ToolCalls().At(0).Input()
		callInput.Arguments[0] = '['
	}
	if b.mode.Load() == 0 {
		return "inspect", nil
	}
	return "summarize", nil
}

var _ sdk.SystemPromptCallback = (&promptBehavior{}).SystemPrompt

func TestDynamicPromptCallbackAndSnapshots(t *testing.T) {
	behavior := &promptBehavior{t: t}
	var step atomic.Int32
	s := mustSession(t, sdk.Agent{
		Name:      "reviewer",
		Callbacks: sdk.AgentCallbacks{SystemPrompt: behavior.SystemPrompt},

		Tools: []tool.Tool{tooltest.Fixture{Spec: spec("change_mode"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			behavior.mode.Store(1)
			return tool.Text("changed"), nil
		}}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
			n := step.Add(1)
			if req.Messages().At(0).Text() != "review" {
				t.Error("callback modified request")
			}
			if n == 1 {
				if !strings.Contains(req.SystemPrompt(), "<system-prompt>\ninspect\n</system-prompt>") {
					t.Error("initial prompt")
				}
				return batch(call("1", "change_mode")), nil
			}
			if !strings.Contains(req.SystemPrompt(), "<system-prompt>\nsummarize\n</system-prompt>") || req.Messages().At(1).ToolCalls().At(0).Arguments().String() != "{}" {
				t.Error("updated prompt or snapshot isolation")
			}
			return completion("done"), nil
		})},
	})
	if _, err := runSession(s, context.Background(), "review"); err != nil {
		t.Fatal(err)
	}
	if behavior.calls.Load() != 2 || s.History().Len() != 4 {
		t.Fatal("callback count or accumulated prompt messages")
	}
}

func TestPromptErrorsAndCancellationPreventProviderCall(t *testing.T) {
	failure := errors.New("prompt failed")
	for _, cancelPrompt := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "cancel"}[cancelPrompt], func(t *testing.T) {
			entered := make(chan struct{})
			var providerCalls atomic.Int32
			s := mustSession(t, sdk.Agent{

				Callbacks: sdk.AgentCallbacks{SystemPrompt: func(ctx sdk.PromptContext) (string, error) {
					if cancelPrompt {
						close(entered)
						<-ctx.Done()
						return "ignored", nil
					}
					return "", failure
				}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
					providerCalls.Add(1)
					return completion("unexpected"), nil
				})},
			})
			r, err := sdk.StartTaskForTest(s, "task")
			if err != nil {
				t.Fatal(err)
			}
			want := failure
			if cancelPrompt {
				awaitSignal(t, entered, "provider entry")
				r.Cancel()
				want = context.Canceled
			}
			result, err := r.Wait(context.Background())
			if !errors.Is(err, want) || providerCalls.Load() != 0 || result.ModelCalls != 0 {
				t.Fatalf("prompt failure: %+v %v", result, err)
			}
			expectedStatus := sdk.AgentFailed
			if cancelPrompt {
				expectedStatus = sdk.AgentStopped
			}
			if s.History().Len() != 1 || s.Snapshot().Status != expectedStatus {
				t.Fatal("failed agent not retained")
			}
			if !cancelPrompt {
				if _, err = sdk.StartTaskForTest(s, "retry"); !errors.Is(err, sdk.ErrAgentFailed) {
					t.Fatal("unsafe failed transcript resumed")
				}
			}
		})
	}
}

func TestSessionShutdownWaitsForCleanup(t *testing.T) {
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		<-release
		return model.Response{}, ctx.Err()
	})}})
	r, err := sdk.StartTaskForTest(s, "task")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "provider entry")
	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err = s.Close(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("close wait: %v", err)
	}
	awaitSignal(t, canceled, "provider cleanup")
	select {
	case <-r.Done():
		t.Fatal("reported done before cleanup")
	default:
	}
	if _, err = sdk.StartTaskForTest(s, "late"); !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatal("shutdown admission")
	}
	close(release)
	if err = s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Wait(context.Background()); !errors.Is(err, context.Canceled) || r.Status() != sdk.TaskCanceled {
		t.Fatalf("cancel result/status: %v %s", err, r.Status())
	}
	if s.History().Len() != 1 {
		t.Fatal("shutdown erased history")
	}
}

func TestBackendContextAndOptionalCallbacks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		sections, err := promptSections(req.SystemPrompt())
		if err != nil || strings.TrimSpace(sections["system-prompt"]) != "" {
			t.Error("nil prompt callback supplied guidance")
		}
		close(entered)
		<-ctx.Done()
		return model.Response{}, ctx.Err()
	})}}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	r, err := sdk.StartTaskForTest(s, "task")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "provider entry")
	cancel()
	waitCtx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if _, err = r.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("backend cancellation: %v", err)
	}
	if !s.Closed() {
		t.Fatal("backend cancellation left admission open")
	}
	if _, err = sdk.NewSession(nil, nil, sdk.SessionConfig{}); err == nil {
		t.Fatal("nil context accepted")
	}
}

func TestConcurrentAdmissionAndInspection(t *testing.T) {
	release := make(chan struct{})
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		select {
		case <-release:
			return completion("done"), nil
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	})}})
	const callers = 16
	outcomes := make(chan error, callers)
	handles := make(chan *sdk.Task, callers)
	for range callers {
		go func() {
			r, err := sdk.StartTaskForTest(s, "message")
			if err == nil {
				handles <- r
			}
			// Exercise management concurrently with admission and background execution.
			_ = s.History()
			_ = s.Snapshot()
			_ = s.Tasks()
			_ = s.Agents()
			_ = s.Closed()
			outcomes <- err
		}()
	}
	accepted := 0
	for range callers {
		err := <-outcomes
		if err == nil {
			accepted++
		} else if !errors.Is(err, sdk.ErrBusy) {
			t.Error(err)
		}
	}
	if accepted != 1 || len(s.Tasks()) != 1 {
		t.Fatalf("accepted %d overlapping tasks", accepted)
	}
	close(release)
	r := <-handles
	if _, err := r.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.History().Len() != 2 {
		t.Fatal("rejected admissions changed history")
	}
}
