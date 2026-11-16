package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func contextWithToolExchange(t *testing.T) (*sdk.Session, sdk.ContextWindow, []sdk.MessageID) {
	t.Helper()
	requests := 0
	s := mustSession(t, sdk.Agent{
		Tools: []tool.Tool{tooltest.Fixture{Spec: spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			return tool.Text("result"), nil
		}}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
			requests++
			switch requests {
			case 1:
				if request.Messages().Len() != 1 || request.Messages().At(0).Text() != "task" {
					return model.Response{}, fmt.Errorf("unexpected initial request: %+v", request.Messages())
				}
				return batch(call("call", "echo")), nil
			case 2:
				if request.Messages().Len() != 3 || request.Messages().At(2).ToolResults().Len() != 1 || resultText(request.Messages().At(2).ToolResults().At(0)) != "result" {
					return model.Response{}, fmt.Errorf("unexpected tool follow-up: %+v", request.Messages())
				}
				return completion("done"), nil
			default:
				return model.Response{}, fmt.Errorf("unexpected request %d", requests)
			}
		})},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := runSession(s, ctx, "task"); err != nil {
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
				after.At(1).Message.ToolCalls().At(0).Arguments().String() != `{}` || resultText(after.At(2).Message.ToolResults().At(0)) != "result" {
				t.Fatalf("inspection mutation changed retained history: %+v", after)
			}
		})
	}
}
