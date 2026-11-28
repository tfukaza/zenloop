package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func payloadRound(tb testing.TB, dir, text string, prepareDuringCall, inspect bool) {
	tb.Helper()
	native := model.NewReplay("fake", "fake", "local", []model.JSON{model.NewJSON([]byte(`{ "future":9007199254740993 }`))})
	input := model.MessageInput{Role: model.Assistant, Text: text, Reasoning: []string{"reason"}, Replay: native, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "native-call", Name: "echo", Arguments: []byte(`{}`)})}}
	var prepared model.Message
	if !prepareDuringCall {
		prepared = model.NewMessage(input)
	}
	calls := 0
	m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		switch calls {
		case 1:
			if r.Messages().Len() != 1 || r.Messages().At(0).Text() != "work" {
				return model.Response{}, errors.New("unexpected initial request")
			}
			message := prepared
			if prepareDuringCall {
				message = model.NewMessage(input)
			}
			return model.Response{Message: message, StopReason: model.ToolCalls}, nil
		case 2:
			if r.Messages().Len() != 3 {
				return model.Response{}, errors.New("wrong round history")
			}
			got := r.Messages().At(1)
			call := got.ToolCalls().At(0)
			result := r.Messages().At(2).ToolResults().At(0)
			if call.ID() == "native-call" || call.ProviderID() != "native-call" || result.CallID() != call.ID() || result.HasError() || !got.Replay().Equal(native) || got.Reasoning().At(0) != "reason" {
				return model.Response{}, errors.New("normalization changed payload or correlation")
			}
			if inspect && got.Text() != text {
				return model.Response{}, errors.New("normalization changed text")
			}
			return completion("done"), nil
		default:
			return model.Response{}, errors.New("extra model request")
		}
	})
	executable := tooltest.Fixture{Spec: spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}
	s, err := sdk.NewSession(tb.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{executable}}, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		tb.Fatal(err)
	}
	defer func() {
		if err := s.Close(context.Background()); err != nil {
			tb.Error(err)
		}
	}()
	task, err := sdk.StartTaskForTest(s, "work")
	if err != nil {
		tb.Fatal(err)
	}
	out, err := task.Wait(tb.Context())
	if err != nil || out.Text != "done" || calls != 2 {
		tb.Fatalf("round failed: %v calls=%d", err, calls)
	}
}

func TestToolIdentityPreservesEscapedPayload(t *testing.T) {
	for _, text := range []string{"before\n\"\\中文", "\xff\n"} {
		payloadRound(t, t.TempDir(), text, false, true)
	}
}

// Includes message preparation, complete session/tool round, and session close.
func BenchmarkLargePayloadRound(b *testing.B) {
	for _, mib := range []int{4, 16} {
		text := strings.Repeat("source\n\"code\\中文", mib*(1<<20)/len("source\n\"code\\中文"))
		b.Run(fmt.Sprintf("%dMiB", mib), func(b *testing.B) {
			dir := b.TempDir()
			payloadRound(b, dir, text, true, true)
			b.ReportAllocs()
			for b.Loop() {
				payloadRound(b, dir, text, true, false)
			}
		})
	}
}
