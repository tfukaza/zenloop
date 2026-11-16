package sdk_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestIdleConfigurationDoesNotRunModel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls.Add(1)
		if !strings.Contains(r.SystemPrompt(), "updated guidance") {
			t.Error("new prompt missing")
		}
		return completion("done"), nil
	})}})
	prompt := "updated guidance"
	h, err := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
	if err != nil {
		t.Fatal(err)
	}
	task, err := h.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if task != nil {
		t.Fatal("configuration created a task")
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 || len(s.Tasks()) != 0 || s.Parameters().SystemPrompt != prompt {
		t.Fatal("idle update invoked inference or did not apply")
	}
	next, err := sdk.StartTaskForTest(s, "start")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestIdleConfigurationBatchesAndMixedMessages(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(map[bool]string{false: "configuration_only", true: "with_message"}[mixed], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var calls atomic.Int32
			s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls.Add(1)
				if !strings.Contains(r.SystemPrompt(), "last prompt") {
					t.Error("queued configuration missing from request")
				}
				found := false
				for _, msg := range r.Messages().All() {
					found = found || msg.Text() == "work"
				}
				if !found {
					t.Error("queued message missing")
				}
				return completion("done"), nil
			})}}, sdk.SessionConfig{WorkingDir: t.TempDir(), QueueLimits: sdk.QueueLimits{BatchSize: 1}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			var handles []*sdk.OperationHandle
			err = s.EditContext(ctx, func(sdk.ContextEditContext) error {
				for _, prompt := range []string{"first prompt", "last prompt"} {
					h, e := s.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}})
					if e != nil {
						return e
					}
					handles = append(handles, h)
				}
				if mixed {
					text := "work"
					h, e := s.Submit(ctx, sdk.Operation{Message: &text, Urgency: messaging.Normal})
					if e != nil {
						return e
					}
					handles = append(handles, h)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for i, h := range handles {
				task, e := h.Wait(ctx)
				if e != nil {
					t.Fatal(e)
				}
				if !mixed && task != nil {
					t.Fatalf("configuration %d created task", i)
				}
				if mixed && i == len(handles)-1 {
					if task == nil {
						t.Fatal("message created no task")
					}
					if _, e = task.Wait(ctx); e != nil {
						t.Fatal(e)
					}
				}
			}
			if err = s.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			want := int32(0)
			if mixed {
				want = 1
			}
			if calls.Load() != want || len(s.Tasks()) != int(want) {
				t.Fatalf("calls=%d tasks=%d want=%d", calls.Load(), len(s.Tasks()), want)
			}
			if s.Parameters().SystemPrompt != "last prompt" {
				t.Fatal("configuration batches did not drain")
			}
		})
	}
}
