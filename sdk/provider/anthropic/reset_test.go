package anthropic_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
)

func TestResetRejectsManualToolContinuationAndEmptyAssistant(t *testing.T) {
	thinking := json.RawMessage(`{"type":"thinking","thinking":"","signature":"secret"}`)
	text := json.RawMessage(`{"type":"text","text":"visible","future":9007199254740993}`)
	bind := func(t *testing.T, options anthropic.Options) *anthropic.Model {
		t.Helper()
		m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test")}, anthropic.ModelConfig{Model: "model", Options: options})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, mode := range []string{"enabled", "adaptive", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			options := anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: mode}}
			if mode == "enabled" {
				budget := int64(1024)
				options.Thinking.BudgetTokens = &budget
			}
			m := bind(t, options)
			messages := []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "visible", Replay: model.NewReplay("anthropic", "model", "endpoint", []model.JSON{model.NewJSON(thinking), model.NewJSON(text)})}), model.NewMessage(model.MessageInput{Role: model.Tool})}
			before := slices.Clone(messages)
			reset, err := m.ResetContext(t.Context(), messages)
			if mode == "enabled" {
				if !errors.Is(err, model.ErrToolExposureResetUnsafe) {
					t.Fatalf("manual tool continuation reset: %v", err)
				}
				withNotice := append(messages,
					model.NewMessage(model.MessageInput{Role: model.Developer, Text: "Runtime update"}),
					model.NewMessage(model.MessageInput{Role: model.User, Text: "Additional details"}))
				if _, err := m.ResetContext(t.Context(), withNotice); !errors.Is(err, model.ErrToolExposureResetUnsafe) {
					t.Fatalf("runtime note bypassed manual continuation guard: %v", err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(before, messages) || reset[0].Replay().Blocks().Len() != 1 || !reset[0].Replay().Blocks().At(0).Equal(model.NewJSON(text)) {
				t.Fatalf("reset: %+v %v", reset, err)
			}
		})
	}
	m := bind(t, anthropic.Options{})
	if _, err := m.ResetContext(t.Context(), []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, Replay: model.NewReplay("anthropic", "model", "endpoint", []model.JSON{model.NewJSON(thinking)})})}); err == nil {
		t.Fatal("empty native assistant accepted")
	}
}
