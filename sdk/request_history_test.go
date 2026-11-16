package sdk_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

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
	var prepared *sdk.PreparedRequest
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
		return completion("done"), nil
	}}
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Callbacks: sdk.AgentCallbacks{BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error {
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
	if _, err := runSession(s, t.Context(), "question"); err != nil {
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
	awaitSignal(t, entered, "frozen token count")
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
	if err := awaitError(t, done, "frozen request count"); err != nil {
		t.Fatal(err)
	}
	joined = true
	if prepared.CachedTokenCount().Tokens != 42 {
		t.Fatal("token measurement changed")
	}
	if err := assertOriginal(prepared.Request()); err != nil {
		t.Fatal(err)
	}
	if _, err := runSession(s, t.Context(), "next"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("generations=%d", calls)
	}
}
