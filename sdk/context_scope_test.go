package sdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/tfukaza/zenloop/sdk/internal/transcript"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/identity"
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
				a.conversation.history.appendMessage(model.NewMessage(model.MessageInput{Role: model.User, Text: "retained"}))
			}
			a.conversation.history.appendMessage(model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call", Name: "tool"})}}))
			resultID = a.conversation.history.appendMessage(model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "tool"})}}))
			a.conversation.transcript = transcript.New("", writer)
			if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				if mode == "idle edit" {
					finished <- a.EditContext(ctx, func(ctx ContextEditContext) error { return edit(ctx.Editor) })
					return
				}
				run, err := session.StartRunForTest(UserMessage{Text: "next task"})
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

func TestReplaceWritesOneMutationBeforeChangingHistory(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "write failure"}[fail], func(t *testing.T) {
			s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			a := s
			if err := a.EditContext(t.Context(), func(c ContextEditContext) error { _, err := c.Editor.AppendUser("original archived"); return err }); err != nil {
				t.Fatal(err)
			}
			if fail {
				if err := replaceTranscriptWriter(a, closedTranscriptWriter{}); err != nil {
					t.Fatal(err)
				}
			}
			err = a.EditContext(t.Context(), func(c ContextEditContext) error {
				return c.Editor.Replace(NewContextWindow(ContextWindowInput{Messages: []ContextMessage{{Kind: "application.checkpoint", Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "checkpoint"})}}}))
			})
			if fail {
				if history := a.History(); err == nil || history.Len() != 1 || history.At(0).Text() != "checkpoint" {
					t.Fatalf("flush failure lost accepted replacement: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(a.conversation.transcript.Path())
			if err != nil {
				t.Fatal(err)
			}
			replacements := 0
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				var record transcriptRecord
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatal(err)
				}
				if record.Kind == "replace" {
					replacements++
					if len(record.Messages) != 1 || record.Messages[0].ID == "" || record.Messages[0].Kind != "application.checkpoint" {
						t.Fatalf("incomplete replacement record: %+v", record)
					}
				}
			}
			if replacements != 1 || !strings.Contains(string(raw), "original archived") {
				t.Fatal("missing original or duplicate mutation")
			}
		})
	}
}

func TestDeletionReleasesObservedRequest(t *testing.T) {
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	a := s
	task, err := s.StartRunForTest(UserMessage{Text: "retained input"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.conversation.observation == nil {
		t.Fatal("missing observation")
	}
	if err := a.Delete(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.conversation.observation != nil {
		t.Fatal("deleted agent retained model request")
	}
}

func TestContextValidationContracts(t *testing.T) {
	call := model.NewToolCall(model.ToolCallInput{ID: "call", Name: "echo", Arguments: json.RawMessage(`{}`)})
	assistant := model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call}})
	result := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: json.RawMessage("{\"text\":\"original\"}")})}})
	for _, tc := range []struct {
		name     string
		messages []model.Message
		valid    bool
	}{
		{"empty", nil, true},
		{"ordinary text", []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "task"}), model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "answer"})}, true},
		{"complete tool exchange", []model.Message{assistant, result}, true},
		{"unknown role", []model.Message{model.NewMessage(model.MessageInput{Role: "system", Text: "unsupported"})}, false},
		{"user tool calls", []model.Message{model.NewMessage(model.MessageInput{Role: model.User, ToolCalls: []model.ToolCall{call}})}, false},
		{"user tool results", []model.Message{model.NewMessage(model.MessageInput{Role: model.User, ToolResults: result.Input().ToolResults})}, false},
		{"assistant tool results", []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolResults: result.Input().ToolResults})}, false},
		{"missing results", []model.Message{assistant}, false},
		{"orphan results", []model.Message{result}, false},
		{"missing call identity", []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{Name: "echo"})}}), result}, false},
		{"missing call name", []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call"})}}), result}, false},
		{"duplicate call identity", []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call, call}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{result.ToolResults().At(0), result.ToolResults().At(0)}})}, false},
		{"missing result entry", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.Tool})}, false},
		{"wrong result identity", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "other", Name: "echo"})}})}, false},
		{"wrong result name", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "other"})}})}, false},
		{"result contains calls", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.Tool, ToolCalls: []model.ToolCall{call}, ToolResults: result.Input().ToolResults})}, false},
		{"interrupted exchange", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.User, Text: "interrupted"}), result}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var list messageList
			for _, message := range tc.messages {
				list.appendMessage(message)
			}
			if err := list.validate(); (err == nil) != tc.valid {
				t.Fatalf("list validity = %v, expected valid=%t", err, tc.valid)
			}
			if _, err := list.snapshot().UnitCursor(); (err == nil) != tc.valid {
				t.Fatalf("cursor validity = %v, expected valid=%t", err, tc.valid)
			}
		})
	}
}

func BenchmarkContextReplacement(b *testing.B) {
	for _, recording := range []bool{false, true} {
		b.Run(fmt.Sprint(recording), func(b *testing.B) {
			var list messageList
			for _, m := range benchmarkRequest(1000).Messages().All() {
				list.appendMessage(m)
			}
			window := list.snapshot()
			editor := newContextEditor(&list, func(f func() error) error { return f() })
			if recording {
				editor.record = func(contextMutation) error { return nil }
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := editor.Replace(window); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// appendMessage adds a message under a fresh identity for list-level tests.
func (l *messageList) appendMessage(m model.Message) MessageID {
	id := MessageID(identity.Opaque())
	l.appendEntry(ContextMessage{ID: id, Message: m})
	return id
}
