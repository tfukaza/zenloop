package conversation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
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

func TestContextEditingPreservesOrderAndPartialChanges(t *testing.T) {
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("answer"), nil })}})
	var expired *sdk.ContextEditor
	failure := errors.New("application stopped editing")
	err := s.EditContext(context.Background(), func(ctx sdk.ContextEditContext) error {
		e := ctx.Editor
		expired = e
		a, err := e.AppendUser("first")
		if err != nil {
			return err
		}
		b, err := e.AppendUser("second")
		if err != nil {
			return err
		}
		c, err := e.InsertUserBefore(b, "middle")
		if err != nil {
			return err
		}
		if err = e.MoveBefore(b, a); err != nil {
			return err
		}
		if err = e.Remove(c); err != nil {
			return err
		}
		message, err := e.Get(a)
		if err != nil {
			return err
		}
		message.Message = model.NewMessage(model.MessageInput{Role: model.User, Text: "changed inspection snapshot"})
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("edit: %v", err)
	}
	w := s.ContextWindow()
	if w.Len() != 2 || w.At(0).Message.Text() != "second" || w.At(1).Message.Text() != "first" {
		t.Fatalf("partial changes/order: %+v", w)
	}
	if _, err = expired.AppendUser("escaped"); err == nil {
		t.Fatal("expired editor accepted mutation")
	}
	editable := w.Input()
	editable.Messages[0].Message = model.NewMessage(model.MessageInput{Role: model.User, Text: "snapshot mutation"})
	if s.History().At(0).Text() != "second" {
		t.Fatal("snapshot aliases working history")
	}
}

func TestContextEditReservesAgentAndShutdownJoinsCallback(t *testing.T) {
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return testkit.Completion("unexpected"), nil
	})}})
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	editDone := make(chan error, 1)
	go func() {
		editDone <- s.EditContext(context.Background(), func(ctx sdk.ContextEditContext) error {
			close(entered)
			<-ctx.Done()
			close(canceled)
			<-release
			return ctx.Err()
		})
	}()
	testkit.AwaitSignal(t, entered, "edit callback entry")
	if state := s.Snapshot().State; state != sdk.AgentEditingContext {
		t.Fatalf("state during edit = %s", state)
	}
	if err := s.Start("busy"); !errors.Is(err, sdk.ErrBusy) {
		t.Errorf("start during edit: %v", err)
	}
	if err := s.EditContext(context.Background(), func(sdk.ContextEditContext) error { return nil }); !errors.Is(err, sdk.ErrBusy) {
		t.Errorf("overlapping edit: %v", err)
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- s.Close(context.Background()) }()
	testkit.AwaitSignal(t, canceled, "edit callback cancellation")
	if state := s.Snapshot().State; state != sdk.AgentClosing {
		t.Fatalf("state during edit shutdown = %s", state)
	}
	closedEarly := false
	select {
	case err := <-closeDone:
		closedEarly = true
		t.Errorf("close returned before edit cleanup: %v", err)
	default:
	}
	close(release)
	if err := testkit.AwaitError(t, editDone, "edit completion"); !errors.Is(err, context.Canceled) {
		t.Errorf("edit cancellation: %v", err)
	}
	if !closedEarly {
		if err := testkit.AwaitError(t, closeDone, "session shutdown"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoppedSessionEditsContextBeforeExplicitResume(t *testing.T) {
	firstCall := make(chan struct{})
	m := testkit.NewScriptedModel(t, "edit stopped session", func(ctx context.Context, req model.Request) (model.Response, error) {
		close(firstCall)
		return testkit.BlocksUntilCanceled(ctx, req)
	}, testkit.Receiving(t, testkit.Replies("resumed"), "prepared while stopped"))
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}})
	if err := s.Start("initial"); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, firstCall, "first model call")
	s.Stop()
	if _, err := s.Wait(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped task: %v", err)
	}
	stopped := s.Snapshot()
	if stopped.State != sdk.AgentStopped || stopped.Task == nil || stopped.Task.Outcome == nil {
		t.Fatalf("stopped session: %+v", stopped)
	}
	if err := s.EditContext(t.Context(), func(edit sdk.ContextEditContext) error {
		if state := s.Snapshot().State; state != sdk.AgentEditingContext {
			t.Fatalf("state while editing stopped session = %s", state)
		}
		if err := s.Start("overlapping"); !errors.Is(err, sdk.ErrBusy) {
			t.Fatalf("start while editing: %v", err)
		}
		_, err := edit.Editor.AppendUser("prepared while stopped")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	edited := s.Snapshot()
	if edited.State != sdk.AgentStopped || !reflect.DeepEqual(edited.Task, stopped.Task) || m.Count() != 1 {
		t.Fatalf("edit changed the stopped session's assignment: %+v", edited)
	}
	if err := s.Start("resume"); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Wait(t.Context()); err != nil || result.Text != "resumed" {
		t.Fatalf("resumed session: %+v %v", result, err)
	}
	m.Settled()
}

func TestContextPreparationNoticesAreRequestLocal(t *testing.T) {
	var step int
	s := testkit.MustSession(t, sdk.Agent{

		Callbacks: sdk.AgentCallbacks{
			PrepareContext: func(mc sdk.ModelCallContext) (sdk.ContextPreparation, error) {
				if step != 0 {
					return sdk.ContextPreparation{}, nil
				}
				ids, err := mc.Editor.IDs()
				if err != nil {
					return sdk.ContextPreparation{}, err
				}
				err = mc.Editor.Remove(ids[0])
				return sdk.ContextPreparation{SystemNotices: []string{"first call only"}}, err
			},
			SystemPrompt: func(pc sdk.PromptContext) (string, error) { return pc.Messages.At(0).Text(), nil },
			BeforeModel: []sdk.BeforeModelCallback{func(mc sdk.ModelRequestContext) error {
				req := mc.Request.Request()
				if step == 0 {
					if req.Messages().Len() != 2 || req.Messages().At(0).Text() != "original task" || req.Messages().At(1).Text() != "[System notice]\nfirst call only" || !strings.Contains(req.SystemPrompt(), "<system-prompt>\noriginal task\n</system-prompt>") {
						t.Errorf("frozen request: %+v", req)
					}
				} else if req.Messages().Len() != 3 || req.Messages().At(2).Text() != "followup" {
					t.Errorf("notice leaked into frozen followup: %+v", req)
				}
				return nil
			}},
		}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
			step++
			if step == 1 {
				if req.Messages().Len() != 2 || req.Messages().At(0).Text() != "original task" || req.Messages().At(1).Text() != "[System notice]\nfirst call only" || !strings.Contains(req.SystemPrompt(), "<system-prompt>\noriginal task\n</system-prompt>") {
					t.Errorf("prepared request: %+v", req)
				}
			} else {
				if req.Messages().Len() != 3 || req.Messages().At(2).Text() != "followup" {
					t.Errorf("notice leaked into followup: %+v", req.Messages())
				}
			}
			return testkit.Completion("answer"), nil
		})},
	})
	if err := s.EditContext(context.Background(), func(ctx sdk.ContextEditContext) error {
		e := ctx.Editor
		_, err := e.AppendUser("discarded context")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"original task", "followup"} {
		if _, err := testkit.Run(s, context.Background(), prompt); err != nil {
			t.Fatal(err)
		}
	}
	if s.History().Len() != 4 {
		t.Fatalf("retained temporary notice: %+v", s.History())
	}
}

func TestContextAtomicUnitTraversalAndSelection(t *testing.T) {
	var step int
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		step++
		if step == 1 {
			return testkit.Batch(testkit.Call("one", "missing"), testkit.Call("two", "missing")), nil
		}
		return testkit.Completion("done"), nil
	})}})
	if _, err := testkit.Run(s, context.Background(), "task"); err != nil {
		t.Fatal(err)
	}
	w := s.ContextWindow()
	cursor := w.MessageCursor()
	for i := w.Len() - 1; i >= 0; i-- {
		m, ok := cursor.Prev()
		if !ok || m.ID != w.At(i).ID {
			t.Fatal("incorrect backward message traversal")
		}
	}
	if _, ok := cursor.Prev(); ok {
		t.Fatal("message traversal did not terminate")
	}
	units, err := w.UnitCursor()
	if err != nil {
		t.Fatal(err)
	}
	final, ok := units.Prev()
	if !ok || final.Messages().Len() != 1 || final.ID != w.At(3).ID {
		t.Fatal("final assistant unit")
	}
	batchUnit, ok := units.Prev()
	if !ok || batchUnit.Messages().Len() != 2 || batchUnit.ID != w.At(1).ID || batchUnit.Messages().At(1).Message.ToolResults().Len() != 2 {
		t.Fatalf("parallel batch split: %+v", batchUnit)
	}
	initial, ok := units.Prev()
	if !ok || initial.ID != w.At(0).ID {
		t.Fatal("initial user unit")
	}
	if _, ok = units.Prev(); ok {
		t.Fatal("unit traversal did not terminate")
	}
	if err = s.EditContext(context.Background(), func(ctx sdk.ContextEditContext) error {
		e := ctx.Editor
		return e.SelectUnits(batchUnit.ID, initial.ID)
	}); err != nil {
		t.Fatal(err)
	}
	selected := s.ContextWindow()
	if selected.Len() != 3 || selected.At(0).ID != batchUnit.ID || selected.At(1).ID != w.At(2).ID || selected.At(2).ID != initial.ID {
		t.Fatalf("unit selection order: %+v", selected)
	}
	results := selected.At(1).Message.ToolResults()
	if results.Len() != w.At(2).Message.ToolResults().Len() {
		t.Fatal("unit selection changed the tool result count")
	}
	for i, result := range results.All() {
		if !reflect.DeepEqual(result, w.At(2).Message.ToolResults().At(i)) {
			t.Fatal("unit selection changed a tool result")
		}
	}
}

func TestManageContextComposesOnceAndAccountsUsage(t *testing.T) {
	var order []string
	var escaped sdk.ContextManagementContext
	prompts := 0
	s := testkit.MustSession(t, sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
			order = append(order, "generate")
			if r.Messages().Len() != 3 || len(r.Input().Messages) != 2 || r.RequestOnlyMessages().Len() != 1 || r.Messages().At(0).Text() != "checkpoint" || r.Messages().At(1).Text() != "question" || !strings.Contains(r.RequestOnlyMessages().At(0).Text(), "notice") {
				return model.Response{}, errors.New("wrong final request")
			}
			out := testkit.Completion("done")
			out.Usage = model.Usage{InputTokens: 7, OutputTokens: 1, TotalTokens: 8}
			return out, nil
		})},
		Callbacks: sdk.AgentCallbacks{
			PrepareContext: func(c sdk.ModelCallContext) (sdk.ContextPreparation, error) {
				order = append(order, "prepare")
				return sdk.ContextPreparation{SystemNotices: []string{"notice"}}, nil
			},
			SystemPrompt: func(c sdk.PromptContext) (string, error) {
				prompts++
				order = append(order, "prompt")
				return "guidance", nil
			},
			ManageContext: func(c sdk.ContextManagementContext) error {
				escaped = c
				order = append(order, "manage")
				r := c.Request.Request()
				if !strings.Contains(r.SystemPrompt(), "guidance") || c.RequestOnlyMessages.Len() != 1 || c.Window.Len() != 1 {
					return errors.New("incomplete callback snapshot")
				}
				if err := c.RecordUsage(model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}); err != nil {
					return err
				}
				w := sdk.NewContextWindow(sdk.ContextWindowInput{Messages: append([]sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "checkpoint"})}}, c.Window.Input().Messages...)})
				return c.Editor.Replace(w)
			},
			BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error {
				order = append(order, "before")
				if c.Request.Request().Messages().At(0).Text() != "checkpoint" {
					return errors.New("before saw old request")
				}
				return nil
			}},
		},
	})
	result, err := testkit.Run(s, t.Context(), "question")
	if err != nil {
		t.Fatal(err)
	}
	if prompts != 1 || !reflect.DeepEqual(order, []string{"prepare", "prompt", "manage", "before", "generate"}) {
		t.Fatalf("order=%v prompts=%d", order, prompts)
	}
	if result.Usage.TotalTokens != 13 || result.ModelCalls != 1 {
		t.Fatalf("accounting: %+v", result)
	}
	for _, message := range s.History().All() {
		if strings.Contains(message.Text(), "notice") {
			t.Fatal("request-only notice persisted in history")
		}
	}
	if err := escaped.RecordUsage(model.Usage{TotalTokens: 99}); !errors.Is(err, sdk.ErrEditorExpired) {
		t.Fatalf("escaped recorder: %v", err)
	}
	if err := escaped.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{})); !errors.Is(err, sdk.ErrEditorExpired) {
		t.Fatalf("escaped editor: %v", err)
	}
}

func TestReplaceValidatesAtomicallyAndPreservesIDs(t *testing.T) {
	s, before, _ := contextWithToolExchange(t)
	bad := []sdk.ContextWindow{sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{before.At(2)}}), sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{before.At(0), before.At(0)}}), sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{{ID: "foreign", Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "bad"})}}})}
	for _, w := range bad {
		err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error { return c.Editor.Replace(w) })
		if err == nil || !reflect.DeepEqual(s.ContextWindow(), before) {
			t.Fatalf("non-atomic rejection: %v", err)
		}
	}
	replacement := sdk.NewContextWindow(sdk.ContextWindowInput{Messages: append([]sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "summary"})}}, before.Input().Messages[1:3]...)})
	if err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error { return c.Editor.Replace(replacement) }); err != nil {
		t.Fatal(err)
	}
	after := s.ContextWindow()
	if after.At(0).ID == "" || !reflect.DeepEqual(after.Input().Messages[1:], before.Input().Messages[1:3]) {
		t.Fatalf("wrong replacement: %+v", after)
	}
	editable := replacement.Input()
	child := editable.Messages[1].Message.ToolCalls().At(0).Input()
	child.Arguments[0] = '!'
	input := editable.Messages[1].Message.Input()
	input.ToolCalls[0] = model.NewToolCall(child)
	editable.Messages[1].Message = model.NewMessage(input)
	if !reflect.DeepEqual(s.ContextWindow(), after) {
		t.Fatal("replacement aliases caller")
	}
}

func TestManageContextSnapshotsAndFailedAuxiliaryAccounting(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "owned snapshots", true: "callback failure"}[fail], func(t *testing.T) {
			generations := 0
			failure := errors.New("policy failed")
			callbacks := 0
			s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				generations++
				if r.RequestOnlyMessages().Len() != 1 || r.Messages().At(0).Text() != "question" || !strings.Contains(r.RequestOnlyMessages().At(0).Text(), "notice") || strings.Contains(r.SystemPrompt(), "tampered") {
					return model.Response{}, errors.New("callback snapshot mutation escaped")
				}
				out := testkit.Completion("done")
				out.InputTokenCount = &model.TokenCount{Known: true, Tokens: 20}
				out.Usage.OutputTokens = 3
				return out, nil
			})}, Callbacks: sdk.AgentCallbacks{
				PrepareContext: func(sdk.ModelCallContext) (sdk.ContextPreparation, error) {
					return sdk.ContextPreparation{SystemNotices: []string{"notice"}}, nil
				},
				ManageContext: func(c sdk.ContextManagementContext) error {
					callbacks++
					r := c.Request.Request().Input()
					r.SystemPrompt = "tampered"
					r.Messages[0] = model.NewMessage(model.MessageInput{Role: model.User, Text: "tampered"})
					r.RequestOnlyMessages[0] = r.Messages[0]
					window := c.Window.Input()
					window.Messages[0].Message = r.Messages[0]
					c.RequestOnlyMessages = model.NewList(r.Messages[:1])
					if callbacks == 1 && c.Previous != nil {
						return errors.New("unexpected previous observation")
					}
					if callbacks > 1 && (c.Previous == nil || c.Previous.Request.CachedTokenCount().Tokens != 20 || c.Previous.OutputTokens != 3 || c.Previous.Model.ModelID() != c.Agent.Parameters.Model.ModelID() || c.Previous.Request.Request().Messages().At(0).Text() != "question") {
						return errors.New("wrong previous observation")
					}
					if c.Previous != nil {
						old := c.Previous.Request.Request().Input()
						old.Messages[0] = model.NewMessage(model.MessageInput{Role: model.User, Text: "tampered"})
						c.Previous.OutputTokens = -99
					}
					if fail {
						if err := c.RecordUsage(model.Usage{TotalTokens: 17}); err != nil {
							return err
						}
						return failure
					}
					return nil
				},
			}})
			result, err := testkit.Run(s, t.Context(), "question")
			if fail {
				if !errors.Is(err, failure) || generations != 0 || result.Usage.TotalTokens != 17 {
					t.Fatalf("failure accounting: %+v %v calls=%d", result, err, generations)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := testkit.Run(s, t.Context(), "followup"); err != nil {
				t.Fatal(err)
			}
			if callbacks != 2 || generations != 2 || s.History().At(0).Text() != "question" {
				t.Fatal("snapshot or lifecycle corruption")
			}
		})
	}
}

func TestManageContextUpdateInstallAndRemove(t *testing.T) {
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("done"), nil })}})
	calls := 0
	hook := sdk.ManageContextCallback(func(sdk.ContextManagementContext) error { calls++; return nil })
	for _, install := range []bool{true, false} {
		selected := hook
		if !install {
			selected = nil
		}
		op, err := s.Update(t.Context(), sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{ManageContext: &selected}})
		if err != nil {
			t.Fatal(err)
		}
		err = op.Wait(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := testkit.Run(s, t.Context(), "exercise context hook"); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("hook update not applied: %d", calls)
	}
}

func contextWithToolExchange(t *testing.T) (*sdk.Session, sdk.ContextWindow, []sdk.MessageID) {
	t.Helper()
	requests := 0
	s := testkit.MustSession(t, sdk.Agent{
		Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			return tool.Text("result"), nil
		}}}, Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
			requests++
			switch requests {
			case 1:
				if request.Messages().Len() != 1 || request.Messages().At(0).Text() != "task" {
					return model.Response{}, fmt.Errorf("unexpected initial request: %+v", request.Messages())
				}
				return testkit.Batch(testkit.Call("call", "echo")), nil
			case 2:
				if request.Messages().Len() != 3 || request.Messages().At(2).ToolResults().Len() != 1 || testkit.ResultText(request.Messages().At(2).ToolResults().At(0)) != "result" {
					return model.Response{}, fmt.Errorf("unexpected tool follow-up: %+v", request.Messages())
				}
				return testkit.Completion("done"), nil
			default:
				return model.Response{}, fmt.Errorf("unexpected request %d", requests)
			}
		})},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := testkit.Run(s, ctx, "task"); err != nil {
		t.Fatal(err)
	}
	window := s.ContextWindow()
	if requests != 2 || window.Len() != 4 {
		t.Fatalf("incomplete fixture: requests=%d window=%+v", requests, window)
	}
	ids := make([]sdk.MessageID, window.Len())
	for i, message := range window.All() {
		ids[i] = message.ID
	}
	return s, window, ids
}

func TestContextOperationsPreserveUnitsAndMessageIDs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*sdk.ContextEditor, []sdk.MessageID) error
		order []int
	}{
		{"move complete exchange", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.MoveUnitBefore(ids[1], ids[0]) }, []int{1, 2, 0, 3}},
		{"remove complete exchange", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.RemoveUnits(ids[1]) }, []int{0, 3}},
		{"move message to end", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.MoveToEnd(ids[0]) }, []int{1, 2, 3, 0}},
		{"clear window", func(e *sdk.ContextEditor, _ []sdk.MessageID) error { return e.Select() }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, before, ids := contextWithToolExchange(t)
			err := s.EditContext(t.Context(), func(ctx sdk.ContextEditContext) error { return tc.edit(ctx.Editor, ids) })
			if err != nil {
				t.Fatal(err)
			}
			want := make([]sdk.ContextMessage, len(tc.order))
			for i, original := range tc.order {
				want[i] = before.At(original)
			}
			if got := s.ContextWindow(); !reflect.DeepEqual(got.Input().Messages, want) {
				t.Fatalf("message identity, order, or payload changed: got %+v, want %+v", got, want)
			}
			if len(want) == 0 {
				if err := s.EditContext(t.Context(), func(ctx sdk.ContextEditContext) error { _, err := ctx.Editor.AppendUser("fresh"); return err }); err != nil {
					t.Fatal(err)
				}
				if got := s.History(); got.Len() != 1 || got.At(0).Role() != model.User || got.At(0).Text() != "fresh" {
					t.Fatalf("append after clearing: %+v", got)
				}
			}
		})
	}
}

func TestContextOperationsRejectInvalidIDsWithoutMutation(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*sdk.ContextEditor, []sdk.MessageID) error
	}{
		{"remove unknown message", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.Remove(ids[0], "missing") }},
		{"remove duplicate message", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.Remove(ids[0], ids[0]) }},
		{"select unknown message", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.Select(ids[0], "missing") }},
		{"select duplicate message", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.Select(ids[0], ids[0]) }},
		{"remove unknown unit", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.RemoveUnits(ids[1], "missing") }},
		{"select duplicate unit", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.SelectUnits(ids[1], ids[1]) }},
		{"move result as unit", func(e *sdk.ContextEditor, ids []sdk.MessageID) error { return e.MoveUnitBefore(ids[2], ids[0]) }},
		{"move to unknown unit", func(e *sdk.ContextEditor, ids []sdk.MessageID) error {
			return e.MoveUnitBefore(ids[1], "missing")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, before, ids := contextWithToolExchange(t)
			err := s.EditContext(t.Context(), func(ctx sdk.ContextEditContext) error { return tc.edit(ctx.Editor, ids) })
			var invalid *sdk.ContextEditError
			if !errors.As(err, &invalid) {
				t.Fatalf("invalid ID was not rejected: %v", err)
			}
			if after := s.ContextWindow(); !reflect.DeepEqual(after, before) {
				t.Fatalf("rejected operation changed window: got %+v, want %+v", after, before)
			}
		})
	}
}

func TestHistorySnapshotsOwnNestedMessageFields(t *testing.T) {
	for _, tc := range []struct {
		name     string
		snapshot func(*sdk.Session) []model.Message
	}{
		{"history", func(a *sdk.Session) []model.Message {
			values := []model.Message{}
			for _, m := range a.History().All() {
				values = append(values, m)
			}
			return values
		}},
		{"window", func(a *sdk.Session) []model.Message {
			window := a.ContextWindow()
			messages := make([]model.Message, window.Len())
			for i, entry := range window.All() {
				messages[i] = entry.Message
			}
			return messages
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, _, _ := contextWithToolExchange(t)
			snapshot := tc.snapshot(session)
			input := snapshot[0].Input()
			input.Text = "changed"
			callInput := snapshot[1].ToolCalls().At(0).Input()
			callInput.Name = "changed"
			callInput.Arguments[0] = '['
			resultInput := snapshot[2].ToolResults().At(0).Input()
			resultInput.Data[0] = 'x'

			after := session.ContextWindow()
			if after.At(0).Message.Text() != "task" || after.At(1).Message.ToolCalls().At(0).Name() != "echo" ||
				after.At(1).Message.ToolCalls().At(0).Arguments().String() != `{}` || testkit.ResultText(after.At(2).Message.ToolResults().At(0)) != "result" {
				t.Fatalf("inspection mutation changed retained history: %+v", after)
			}
		})
	}
}

type frozenHistoryModel struct {
	generate func(model.Request) (model.Response, error)
	count    func(context.Context, model.Request) (model.TokenCount, error)
}

func (*frozenHistoryModel) ModelID() string { return "frozen-history" }

func (m *frozenHistoryModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	return m.generate(r)
}

func (m *frozenHistoryModel) CountInputTokens(ctx context.Context, r model.Request) (model.TokenCount, error) {
	return m.count(ctx, r)
}

func TestInternalRequestHistoryRemainsFrozenAcrossEdits(t *testing.T) {
	native := model.NewReplay("provider", "model", "endpoint", []model.JSON{model.NewJSON([]byte(`{"signature":"opaque"}`))})
	original := []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "seed"}), model.NewMessage(model.MessageInput{Role: model.Assistant, Reasoning: []string{"summary"}, Replay: native,
		ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "original-call", Name: "echo", Arguments: json.RawMessage(`{"text":"original"}`)})}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "original-call", Name: "echo", Data: json.RawMessage(`{"text":"result"}`), Error: &model.ToolError{Message: "recoverable"}, Work: &work.Info{ID: "work", Status: work.Completed}})}}), model.NewMessage(model.MessageInput{Role: model.User, Text: "question"}),
	}
	var prepared *model.PreparedRequest
	var prompt string
	calls := 0
	m := &frozenHistoryModel{generate: func(r model.Request) (model.Response, error) {
		calls++
		want := original
		if calls == 2 {
			want = append(append([]model.Message(nil), original[1:]...), model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), model.NewMessage(model.MessageInput{Role: model.User, Text: "later"}), model.NewMessage(model.MessageInput{Role: model.User, Text: "next"}))
		}
		if calls > 2 || !reflect.DeepEqual(r.Messages(), model.NewList(want)) {
			return model.Response{}, fmt.Errorf("unexpected generation history: %+v", r.Messages())
		}
		prompt = r.SystemPrompt()
		return testkit.Completion("done"), nil
	}}
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Callbacks: sdk.AgentCallbacks{BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error {
		if prepared == nil {
			prepared = c.Request
		}
		return nil
	}}}})
	seed := sdk.ContextWindowInput{}
	for _, message := range original[:3] {
		seed.Messages = append(seed.Messages, sdk.ContextMessage{Message: message})
	}
	if err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error { return c.Editor.Replace(sdk.NewContextWindow(seed)) }); err != nil {
		t.Fatal(err)
	}
	if _, err := testkit.Run(s, t.Context(), "question"); err != nil {
		t.Fatal(err)
	}
	if prepared == nil {
		t.Fatal("missing prepared request")
	}
	assertOriginal := func(r model.Request) error {
		if r.SystemPrompt() != prompt || !reflect.DeepEqual(r.Messages(), model.NewList(original)) || !r.Messages().At(1).Replay().Equal(native) {
			return fmt.Errorf("frozen request changed: %+v", r)
		}
		return nil
	}
	mutate := func(messages []model.Message) {
		for i, m := range messages {
			input := m.Input()
			input.Text = "changed"
			if len(input.Reasoning) > 0 {
				input.Reasoning[0] = "changed"
			}
			for j, call := range input.ToolCalls {
				c := call.Input()
				c.Arguments[0] = '['
				input.ToolCalls[j] = model.NewToolCall(c)
			}
			for j, result := range input.ToolResults {
				r := result.Input()
				r.Data[0] = '['
				r.Error.Message = "changed"
				r.Work.Status = work.Failed
				input.ToolResults[j] = model.NewToolResult(r)
			}
			messages[i] = model.NewMessage(input)
		}
	}

	entered, release := make(chan struct{}), make(chan struct{})
	m.count = func(ctx context.Context, r model.Request) (model.TokenCount, error) {
		close(entered)
		if err := assertOriginal(r); err != nil {
			return model.TokenCount{}, err
		}
		select {
		case <-ctx.Done():
			return model.TokenCount{}, ctx.Err()
		case <-release:
		}
		for range 100 {
			if err := assertOriginal(r); err != nil {
				return model.TokenCount{}, err
			}
		}
		return model.TokenCount{Known: true, Tokens: 42}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan error, 1)
	go func() { _, err := prepared.TokenCount(ctx); done <- err }()
	joined := false
	t.Cleanup(func() {
		cancel()
		if !joined {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("count worker did not stop")
			}
		}
	})
	testkit.AwaitSignal(t, entered, "frozen token count")
	for _, edit := range []func(*sdk.ContextEditor) error{
		func(e *sdk.ContextEditor) error { _, err := e.AppendUser("later"); return err },
		func(e *sdk.ContextEditor) error {
			ids, err := e.IDs()
			if err != nil {
				return err
			}
			return e.MoveToEnd(ids[0])
		},
		func(e *sdk.ContextEditor) error {
			ids, err := e.IDs()
			if err != nil {
				return err
			}
			return e.Remove(ids[len(ids)-1])
		},
		func(e *sdk.ContextEditor) error {
			window, err := e.Window()
			if err != nil {
				return err
			}
			if err := e.Replace(window); err != nil {
				return err
			}
			for i := range window.All() {
				mutate([]model.Message{window.At(i).Message})
			}
			return nil
		},
	} {
		if err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error { return edit(c.Editor) }); err != nil {
			t.Fatal(err)
		}
		if err := assertOriginal(prepared.Request()); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	for range 100 {
		mutate(prepared.Request().Input().Messages)
		history := []model.Message{}
		for _, m := range s.History().All() {
			history = append(history, m)
		}
		mutate(history)
		window := s.ContextWindow()
		for _, entry := range window.All() {
			mutate([]model.Message{entry.Message})
		}
	}
	if err := testkit.AwaitError(t, done, "frozen request count"); err != nil {
		t.Fatal(err)
	}
	joined = true
	if prepared.CachedTokenCount().Tokens != 42 {
		t.Fatal("token measurement changed")
	}
	if err := assertOriginal(prepared.Request()); err != nil {
		t.Fatal(err)
	}
	if _, err := testkit.Run(s, t.Context(), "next"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("generations=%d", calls)
	}
}
