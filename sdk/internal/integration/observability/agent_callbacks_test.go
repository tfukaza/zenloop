package observability_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/work"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestRegisteredToolGateRejectsBackgroundExecution(t *testing.T) {
	denied := errors.New("background tool requires approval")
	var outcome tool.CallResultContext
	definition := testkit.Spec("gated")
	definition.Callbacks = tool.Callbacks{
		BeforeCall: []tool.BeforeCallCallback{func(tool.CallContext) error { return denied }},
		AfterCall:  []tool.AfterCallCallback{func(c tool.CallResultContext) { outcome = c }},
	}
	wrapped, err := tool.WithExecution(tooltest.Fixture{Spec: definition, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		t.Error("background tool executed after rejection")
		return tool.Text("unexpected"), nil
	}}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	s := testkit.MustSession(t, sdk.Agent{
		Tools: []tool.Tool{wrapped},
		Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
			return testkit.Completion("done"), nil
		})},
	})
	run, err := s.StartTool("gated", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Wait(t.Context()); !errors.Is(err, denied) {
		t.Fatalf("background tool result: %v", err)
	}
	if outcome.Invoked || !errors.Is(outcome.Err, denied) || outcome.WorkID != run.ID() {
		t.Fatalf("background callback outcome: %+v", outcome)
	}
}

func TestAfterToolFreezesFailureBeforeLateCancellation(t *testing.T) {
	failure := errors.New("tool failure")
	entered, release := make(chan struct{}), make(chan struct{})
	implementation, err := tool.WithExecution(tooltest.Fixture{Spec: testkit.Spec("fail"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("partial"), failure }}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("observed"), nil
	})}, Tools: []tool.Tool{implementation}, Callbacks: sdk.AgentCallbacks{AfterTool: []tool.AfterCallCallback{func(c tool.CallResultContext) {
		if !errors.Is(c.Err, failure) {
			t.Errorf("observed=%v", c.Err)
		}
		close(entered)
		<-release
	}}}})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	handle, err := s.StartTool("fail", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "after tool")
	handle.Cancel()
	select {
	case <-handle.Done():
		t.Fatal("done before callback")
	default:
	}
	close(release)
	_, err = handle.Wait(t.Context())
	if !errors.Is(err, failure) || handle.Status() != work.Failed {
		t.Fatalf("error=%v status=%s", err, handle.Status())
	}
}

func TestHookListsDeliveryGateAndObserverIsolation(t *testing.T) {
	denied := errors.New("delivery denied")
	for _, reject := range []bool{false, true} {
		name := "success"
		if reject {
			name = "reject"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testkit.DeliveryContext(t)
			broker := testkit.LifecycleBroker(t)
			sender := testkit.DeliverySender(t, broker)
			var order []string
			checkSnapshot := func(c sdk.DeliveryContext) {
				t.Helper()
				if len(c.Messages) != 1 || c.Messages[0].Body != "original" || c.Agent.Name != "recipient" || c.Agent.Session.WorkingDir == "mutated" {
					t.Errorf("delivery callbacks shared payload: %+v", c)
				}
			}
			callbacks := sdk.AgentCallbacks{
				BeforeDelivery: []sdk.BeforeDeliveryCallback{
					func(c sdk.DeliveryContext) error {
						order = append(order, "before-1")
						c.Messages[0].Body = "mutated"
						c.Agent.Name = "mutated"
						c.Agent.Session.WorkingDir = "mutated"
						return nil
					},
					func(c sdk.DeliveryContext) error {
						order = append(order, "before-2")
						checkSnapshot(c)
						if reject {
							return denied
						}
						return nil
					},
					func(sdk.DeliveryContext) error { order = append(order, "before-3"); return nil },
				},
				AfterDelivery: []sdk.AfterDeliveryCallback{
					func(c sdk.DeliveryResultContext) {
						order = append(order, "after-1")
						checkSnapshot(c.DeliveryContext)
						c.Messages[0].Body = "mutated"
						c.Agent.Name = "mutated"
						c.Agent.Session.WorkingDir = "mutated"
					},
					func(c sdk.DeliveryResultContext) {
						order = append(order, "after-2")
						checkSnapshot(c.DeliveryContext)
						wantDisposition, wantSaved := sdk.DeliveryDelivered, 1
						if reject {
							wantDisposition, wantSaved = sdk.DeliveryFailed, 0
						}
						if c.Disposition != wantDisposition || c.SavedMessages != wantSaved || errors.Is(c.Err, denied) != reject {
							t.Errorf("incorrect delivery outcome: %+v", c)
						}
					},
				},
			}
			s := testkit.NewDeliverySession(t, &sdk.Agent{Name: "recipient", Callbacks: callbacks}, sdk.SessionConfig{Messaging: broker, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true}})
			receipt := testkit.PublishDelivery(t, sender, s, "original", messaging.Normal)
			saved, err := s.DeliverPending(ctx)
			wantSaved, wantPending := 1, 0
			wantOrder := []string{"before-1", "before-2", "before-3", "after-1", "after-2"}
			if reject {
				wantSaved, wantPending = 0, 1
				wantOrder = []string{"before-1", "before-2", "after-1", "after-2"}
			}
			if saved != wantSaved || errors.Is(err, denied) != reject {
				t.Fatalf("saved=%d err=%v", saved, err)
			}
			if !reflect.DeepEqual(order, wantOrder) {
				t.Fatalf("order=%v, want %v", order, wantOrder)
			}
			pending, err := s.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024})
			if err != nil || len(pending) != wantPending {
				t.Fatalf("pending=%+v err=%v", pending, err)
			}
			history := s.History()
			if reject {
				if history.Len() != 0 || pending[0].Body != "original" {
					t.Fatal("rejected delivery changed history or pending message")
				}
			} else if history.Len() != 1 || history.At(0).Text() != testkit.DeliveryText(receipt, sender, "original") {
				t.Fatalf("delivered history mutated: %+v", history)
			}
		})
	}
}
