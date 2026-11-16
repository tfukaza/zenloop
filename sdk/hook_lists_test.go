package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestHookListsOrderAndObserverIsolation(t *testing.T) {
	var order []string
	var eventOrder []int
	metadataEvents := 0
	callbacks := sdk.AgentCallbacks{
		BeforeTask: []sdk.BeforeTaskCallback{
			func(c sdk.TaskContext) error {
				order = append(order, "task-before-1")
				c.Agent.Name = "mutated"
				return nil
			},
			func(c sdk.TaskContext) error {
				order = append(order, "task-before-2")
				if c.Agent.Name != "original" {
					t.Error("task observer shared agent")
				}
				return nil
			},
		},
		AfterModel: []sdk.AfterModelCallback{
			func(c sdk.ModelResultContext) {
				order = append(order, "model-after-1")
				*c.Response.Usage.ReasoningTokens = 99
				c.Response.Metadata.PromptCacheDiagnostics[0] = '!'
				c.Agent.Session.WorkingDir = "mutated"
			},
			func(c sdk.ModelResultContext) {
				order = append(order, "model-after-2")
				if *c.Response.Usage.ReasoningTokens != 7 || string(c.Response.Metadata.PromptCacheDiagnostics) != `{}` || c.Agent.Session.WorkingDir == "mutated" {
					t.Error("model observers shared payload")
				}
			},
		},
		AfterTask: []sdk.AfterTaskCallback{
			func(c sdk.TaskResultContext) {
				order = append(order, "task-after-1")
				*c.Result.Usage.ReasoningTokens = 88
				c.Agent.Name = "mutated"
			},
			func(c sdk.TaskResultContext) {
				order = append(order, "task-after-2")
				if *c.Result.Usage.ReasoningTokens != 7 || c.Agent.Name != "original" {
					t.Error("task observers shared payload")
				}
			},
		},
		OnEvent: []sdk.EventCallback{
			func(c sdk.EventContext) {
				if c.Event.Kind == sdk.TaskStart {
					eventOrder = append(eventOrder, 1)
				}
				c.Agent.Name = "mutated"
				if len(c.Event.Metadata.PromptCacheDiagnostics) > 0 {
					c.Event.Metadata.PromptCacheDiagnostics[0] = '!'
				}
				if c.Event.Usage.ReasoningTokens != nil {
					*c.Event.Usage.ReasoningTokens = 77
				}
			},
			func(c sdk.EventContext) {
				if c.Event.Kind == sdk.TaskStart {
					eventOrder = append(eventOrder, 2)
				}
				if len(c.Event.Metadata.PromptCacheDiagnostics) > 0 {
					metadataEvents++
				}
				if c.Agent.Name != "original" {
					t.Error("event observers shared agent")
				}
				if len(c.Event.Metadata.PromptCacheDiagnostics) > 0 && string(c.Event.Metadata.PromptCacheDiagnostics) != `{}` {
					t.Error("event observers shared metadata")
				}
				if c.Event.Usage.ReasoningTokens != nil && *c.Event.Usage.ReasoningTokens != 7 {
					t.Error("event observers shared usage")
				}
			},
		},
	}
	s := mustSession(t, sdk.Agent{Name: "original", Callbacks: callbacks, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		order = append(order, "model")
		r := completion("done")
		r.Usage.ReasoningTokens = new(int64(7))
		r.Metadata.PromptCacheDiagnostics = json.RawMessage(`{}`)
		return r, nil
	})}})
	task, err := sdk.StartTaskForTest(s, "go")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "done" || *result.Usage.ReasoningTokens != 7 {
		t.Fatalf("result mutated: %+v", result)
	}
	if !reflect.DeepEqual(eventOrder, []int{1, 2}) || metadataEvents == 0 {
		t.Fatalf("event observers: order=%v metadata=%d", eventOrder, metadataEvents)
	}
	want := []string{"task-before-1", "task-before-2", "model", "model-after-1", "model-after-2", "task-after-1", "task-after-2"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order=%v, want %v", order, want)
	}
}

func TestHookListsToolGateAndSnapshots(t *testing.T) {
	denied := errors.New("denied")
	for _, reject := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "reject"}[reject], func(t *testing.T) {
			var order []string
			calls := 0
			s := mustSession(t, sdk.Agent{Name: "original", Tools: []tool.Tool{tooltest.Fixture{Spec: spec("noop"), Fn: func(_ tool.Context, args json.RawMessage) (json.RawMessage, error) {
				order = append(order, "execute")
				if string(args) != `{}` {
					t.Error("before hook changed actual arguments")
				}
				return tool.Text("original"), nil
			}}}, Callbacks: sdk.AgentCallbacks{
				BeforeTool: []sdk.BeforeToolCallback{
					func(c sdk.ToolCallContext) error {
						order = append(order, "before-1")
						c.Arguments[0] = '!'
						c.Agent.Name = "mutated"
						return nil
					},
					func(c sdk.ToolCallContext) error {
						order = append(order, "before-2")
						if string(c.Arguments) != `{}` || c.Agent.Name != "original" {
							t.Error("before hooks shared payload")
						}
						if reject {
							return denied
						}
						return nil
					},
					func(sdk.ToolCallContext) error { order = append(order, "before-3"); return nil },
				},
				AfterTool: []sdk.AfterToolCallback{
					func(c sdk.ToolResultContext) {
						order = append(order, "after-1")
						c.Arguments[0] = '!'
						if len(c.Result) > 0 {
							c.Result[0] = '!'
						}
						c.Agent.Name = "mutated"
					},
					func(c sdk.ToolResultContext) {
						order = append(order, "after-2")
						if string(c.Arguments) != `{}` || c.Agent.Name != "original" || c.Invoked == reject || errors.Is(c.Err, denied) != reject {
							t.Errorf("incorrect outcome: %+v", c)
						}
						if !reject && string(c.Result) != string(tool.Text("original")) {
							t.Error("after hooks shared result")
						}
					},
				},
			}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 1 {
					return batch(call("one", "noop")), nil
				}
				if calls != 2 {
					t.Error("unexpected model call")
				}
				got := r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0)
				if got.HasError() != reject {
					t.Errorf("tool result error=%v", got.HasError())
				}
				return completion("done"), nil
			})}})
			task, err := sdk.StartTaskForTest(s, "go")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = task.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := []string{"before-1", "before-2", "before-3", "execute", "after-1", "after-2"}
			if reject {
				want = []string{"before-1", "before-2", "after-1", "after-2"}
			}
			if !reflect.DeepEqual(order, want) {
				t.Fatalf("order=%v, want %v", order, want)
			}
		})
	}
}

func TestHookListsOwnershipAndReplacement(t *testing.T) {
	var observed []string
	old := []sdk.AfterTaskCallback{func(sdk.TaskResultContext) { observed = append(observed, "old") }}
	s := mustSession(t, sdk.Agent{Callbacks: sdk.AgentCallbacks{AfterTask: old}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}})
	old[0] = func(sdk.TaskResultContext) { t.Error("source slice retained") }
	snapshot := s.Definition()
	snapshot.Callbacks.AfterTask[0] = func(sdk.TaskResultContext) { t.Error("definition slice exposed") }
	run := func() {
		t.Helper()
		task, err := sdk.StartTaskForTest(s, "go")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = task.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	update := func(p sdk.AgentCallbacksUpdate) {
		t.Helper()
		op, err := s.Update(t.Context(), sdk.AgentUpdate{Callbacks: p})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	run()
	update(sdk.AgentCallbacksUpdate{})
	run()
	next := []sdk.AfterTaskCallback{func(sdk.TaskResultContext) { observed = append(observed, "new-1") }, func(sdk.TaskResultContext) { observed = append(observed, "new-2") }}
	update(sdk.AgentCallbacksUpdate{AfterTask: &next})
	next[0] = func(sdk.TaskResultContext) { t.Error("update slice retained") }
	run()
	empty := []sdk.AfterTaskCallback{}
	update(sdk.AgentCallbacksUpdate{AfterTask: &empty})
	run()
	want := []string{"old", "old", "new-1", "new-2"}
	if !reflect.DeepEqual(observed, want) {
		t.Fatalf("observed=%v, want %v", observed, want)
	}
}

func TestHookListsRejectNilEntries(t *testing.T) {
	cases := []struct {
		name      string
		callbacks sdk.AgentCallbacks
	}{
		{name: "before-task", callbacks: sdk.AgentCallbacks{BeforeTask: []sdk.BeforeTaskCallback{nil}}},
		{name: "after-task", callbacks: sdk.AgentCallbacks{AfterTask: []sdk.AfterTaskCallback{nil}}},
		{name: "before-model", callbacks: sdk.AgentCallbacks{BeforeModel: []sdk.BeforeModelCallback{nil}}},
		{name: "after-model", callbacks: sdk.AgentCallbacks{AfterModel: []sdk.AfterModelCallback{nil}}},
		{name: "before-tool", callbacks: sdk.AgentCallbacks{BeforeTool: []sdk.BeforeToolCallback{nil}}},
		{name: "after-tool", callbacks: sdk.AgentCallbacks{AfterTool: []sdk.AfterToolCallback{nil}}},
		{name: "before-delivery", callbacks: sdk.AgentCallbacks{BeforeDelivery: []sdk.BeforeDeliveryCallback{nil}}},
		{name: "after-delivery", callbacks: sdk.AgentCallbacks{AfterDelivery: []sdk.AfterDeliveryCallback{nil}}},
		{name: "event", callbacks: sdk.AgentCallbacks{OnEvent: []sdk.EventCallback{nil}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })
			for _, nested := range []bool{false, true} {
				root := sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Callbacks: tc.callbacks}
				if nested {
					root.Callbacks = sdk.AgentCallbacks{}
					root.Subagents = []*sdk.Agent{{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: m}, Callbacks: tc.callbacks}}
				}
				s, err := sdk.NewSession(t.Context(), &root, sdk.SessionConfig{})
				if err == nil {
					_ = s.Close(context.Background())
					t.Errorf("nil entry accepted (nested=%v)", nested)
				}
			}
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}})
			c := tc.callbacks
			p := sdk.AgentCallbacksUpdate{}
			switch tc.name {
			case "before-task":
				p.BeforeTask = &c.BeforeTask
			case "after-task":
				p.AfterTask = &c.AfterTask
			case "before-model":
				p.BeforeModel = &c.BeforeModel
			case "after-model":
				p.AfterModel = &c.AfterModel
			case "before-tool":
				p.BeforeTool = &c.BeforeTool
			case "after-tool":
				p.AfterTool = &c.AfterTool
			case "before-delivery":
				p.BeforeDelivery = &c.BeforeDelivery
			case "after-delivery":
				p.AfterDelivery = &c.AfterDelivery
			case "event":
				p.OnEvent = &c.OnEvent
			}
			op, err := s.Update(t.Context(), sdk.AgentUpdate{Callbacks: p})
			if err == nil {
				_, err = op.Wait(t.Context())
			}
			if err == nil {
				t.Error("nil update entry accepted")
			}
			task, err := sdk.StartTaskForTest(s, "still valid")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = task.Wait(t.Context()); err != nil {
				t.Fatalf("invalid update damaged agent: %v", err)
			}
		})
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
			ctx := deliveryContext(t)
			broker := lifecycleBroker(t)
			sender := deliverySender(t, broker)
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
			s := newDeliverySession(t, &sdk.Agent{Name: "recipient", Callbacks: callbacks}, sdk.SessionConfig{Messaging: broker, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: true}})
			receipt := publishDelivery(t, sender, s, "original", messaging.Normal)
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
			} else if history.Len() != 1 || history.At(0).Text() != deliveryText(receipt, sender, "original") {
				t.Fatalf("delivered history mutated: %+v", history)
			}
		})
	}
}
