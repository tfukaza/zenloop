package sdk_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestContextEditingPreservesOrderAndPartialChanges(t *testing.T) {
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("answer"), nil })}})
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
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("unexpected"), nil })}})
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
	awaitSignal(t, entered, "edit callback entry")
	if _, err := sdk.StartTaskForTest(s, "busy"); !errors.Is(err, sdk.ErrBusy) {
		t.Errorf("start during edit: %v", err)
	}
	if err := s.EditContext(context.Background(), func(sdk.ContextEditContext) error { return nil }); !errors.Is(err, sdk.ErrBusy) {
		t.Errorf("overlapping edit: %v", err)
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- s.Close(context.Background()) }()
	awaitSignal(t, canceled, "edit callback cancellation")
	closedEarly := false
	select {
	case err := <-closeDone:
		closedEarly = true
		t.Errorf("close returned before edit cleanup: %v", err)
	default:
	}
	close(release)
	if err := awaitError(t, editDone, "edit completion"); !errors.Is(err, context.Canceled) {
		t.Errorf("edit cancellation: %v", err)
	}
	if !closedEarly {
		if err := awaitError(t, closeDone, "session shutdown"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestContextPreparationNoticesAreRequestLocal(t *testing.T) {
	var step int
	s := mustSession(t, sdk.Agent{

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
		}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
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
			return completion("answer"), nil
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
		r, err := sdk.StartTaskForTest(s, prompt)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if s.History().Len() != 4 {
		t.Fatalf("retained temporary notice: %+v", s.History())
	}
}

func TestIncompleteToolUnitCanBeRepairedBeforeStart(t *testing.T) {
	var step int
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		step++
		if step == 1 {
			return batch(call("call", "missing")), nil
		}
		return completion("done"), nil
	})}})
	r, err := sdk.StartTaskForTest(s, "task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	w := s.ContextWindow()
	if w.Len() != 4 {
		t.Fatalf("tool transcript: %+v", w)
	}
	callID, resultID := w.At(1).ID, w.At(2).ID
	err = s.EditContext(context.Background(), func(ctx sdk.ContextEditContext) error { e := ctx.Editor; return e.Remove(resultID) })
	if err == nil {
		t.Fatal("orphaned tool call accepted")
	}
	tasks := len(s.Tasks())
	if _, err = sdk.StartTaskForTest(s, "rejected"); err == nil {
		t.Fatal("invalid window admitted run")
	}
	if len(s.Tasks()) != tasks {
		t.Fatal("invalid window allocated run")
	}
	if err = s.EditContext(context.Background(), func(ctx sdk.ContextEditContext) error { e := ctx.Editor; return e.Remove(callID) }); err != nil {
		t.Fatal(err)
	}
	r, err = sdk.StartTaskForTest(s, "repaired")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestContextAtomicUnitTraversalAndSelection(t *testing.T) {
	var step int
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		step++
		if step == 1 {
			return batch(call("one", "missing"), call("two", "missing")), nil
		}
		return completion("done"), nil
	})}})
	r, err := sdk.StartTaskForTest(s, "task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Wait(context.Background()); err != nil {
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

func awaitSignal(t *testing.T, signal <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}
func awaitError(t *testing.T, result <-chan error, label string) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
		return nil
	}
}
