package sdk

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

type scopeValidationModel struct{ calls atomic.Int32 }

func (*scopeValidationModel) ModelID() string { return "test" }

func (m *scopeValidationModel) Generate(context.Context, model.Request) (model.Response, error) {
	m.calls.Add(1)
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "unexpected"}), StopReason: model.Complete}, nil
}

func TestContextScopeValidatesAfterPendingMutation(t *testing.T) {
	for _, mode := range []string{"idle edit", "prepare context"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			buffered := bufio.NewReader(reader)
			callbackReturning := make(chan struct{})
			mutationDone := make(chan error, 1)
			var resultID MessageID
			edit := func(editor *ContextEditor) error {
				defer close(callbackReturning)

				ids, err := editor.IDs()
				if err != nil {
					return err
				}
				selected := make([]MessageID, 0, len(ids)-1)
				for _, id := range ids {
					if id != resultID {
						selected = append(selected, id)
					}
				}
				go func() { mutationDone <- editor.Select(selected...) }()
				_, err = buffered.ReadByte()
				return err
			}
			m := &scopeValidationModel{}
			setup := Agent{Parameters: agentctx.AgentParameters{Model: m}}
			if mode == "prepare context" {
				setup.Callbacks.PrepareContext = func(ctx ModelCallContext) (ContextPreparation, error) {
					return ContextPreparation{}, edit(ctx.Editor)
				}
			}
			session, err := NewSession(ctx, &setup, SessionConfig{})
			if err != nil {
				_ = reader.Close()
				_ = writer.Close()
				t.Fatal(err)
			}
			t.Cleanup(func() {
				cancel()
				_ = reader.Close()
				_ = writer.Close()
				waitCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				_ = session.Close(waitCtx)
			})
			a := session
			// Enough real IDs keep the selection record blocked in the pipe until drained.
			for range 8192 {
				a.history.appendMessage(model.NewMessage(model.MessageInput{Role: model.User, Text: "retained"}))
			}
			a.history.appendMessage(model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call", Name: "tool"})}}))
			resultID = a.history.appendMessage(model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "tool"})}}))
			a.transcript = &transcriptLog{file: writer}
			if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				if mode == "idle edit" {
					finished <- a.EditContext(ctx, func(ctx ContextEditContext) error { return edit(ctx.Editor) })
					return
				}
				run, err := StartTaskForTest(session, "next task")
				if err == nil {
					_, err = run.Wait(ctx)
				}
				finished <- err
			}()
			select {
			case <-callbackReturning:
			case <-ctx.Done():
				t.Fatal("callback did not begin its pending mutation")
			}
			drained := make(chan error, 1)
			go func() { _, err := io.Copy(io.Discard, buffered); drained <- err }()
			select {
			case err := <-finished:
				var invalid *ContextEditError
				if !errors.As(err, &invalid) {
					t.Errorf("scope did not validate its final mutation: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("scope did not join pending mutation")
			}
			select {
			case err := <-mutationDone:
				if err != nil {
					t.Errorf("admitted mutation failed: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("pending mutation did not finish")
			}
			if m.calls.Load() != 0 {
				t.Errorf("invalid context reached model %d times", m.calls.Load())
			}
			if err := session.Close(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-drained:
				if err != nil {
					t.Errorf("draining transcript: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("transcript drain did not finish")
			}
		})
	}
}

func TestExpiredEditorReleasesOwnerAndContext(t *testing.T) {
	for _, logging := range []bool{false, true} {
		name, dir := "without transcript", ""
		if logging {
			name, dir = "with transcript", t.TempDir()
		}
		t.Run(name, func(t *testing.T) {
			editor, agent, value := expiredEditorReferences(t, dir)
			for range 3 {
				runtime.GC()
				if agent.Value() == nil && value.Value() == nil {
					break
				}
			}
			if agent.Value() != nil {
				t.Error("expired editor retains its agent")
			}
			if value.Value() != nil {
				t.Error("expired editor retains its context values")
			}
			if _, err := editor.IDs(); !errors.Is(err, ErrEditorExpired) {
				t.Fatalf("expired editor: %v", err)
			}
			runtime.KeepAlive(editor)
		})
	}
}

// expiredEditorReferences isolates strong references in a finished stack frame.
// Both weak targets exceed tiny-allocation sizes for the GC ownership check.
func expiredEditorReferences(t *testing.T, transcriptDir string) (*ContextEditor, weak.Pointer[Session], weak.Pointer[[1024]byte]) {
	t.Helper()
	session, err := NewSession(context.Background(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: transcriptDir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := session.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	type valueKey struct{}
	payload := new([1024]byte)
	ctx := context.WithValue(context.Background(), valueKey{}, payload)
	var editor *ContextEditor
	if err := session.EditContext(ctx, func(ctx ContextEditContext) error {
		editor = ctx.Editor
		_, err := editor.AppendUser("retained while editing")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return editor, weak.Make(session), weak.Make(payload)
}
