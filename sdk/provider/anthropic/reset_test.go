package anthropic

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestResetRejectsManualToolContinuationAndEmptyAssistant(t *testing.T) {
	thinking := json.RawMessage(`{"type":"thinking","thinking":"","signature":"secret"}`)
	text := json.RawMessage(`{"type":"text","text":"visible","future":9007199254740993}`)
	for _, mode := range []string{"enabled", "adaptive", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			m := &Model{options: map[string]json.RawMessage{"thinking": json.RawMessage(`{"type":"` + mode + `"}`)}}
			messages := []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "visible", Replay: model.NewReplay("anthropic", "model", "endpoint", []model.JSON{model.NewJSON(thinking), model.NewJSON(text)})}), model.NewMessage(model.MessageInput{Role: model.Tool})}
			before := slices.Clone(messages)
			reset, err := m.ResetContext(t.Context(), messages)
			if mode == "enabled" {
				if err == nil {
					t.Fatal("reset manual tool continuation")
				}
				return
			}
			if err != nil || !reflect.DeepEqual(before, messages) || reset[0].Replay().Blocks().Len() != 1 || !reset[0].Replay().Blocks().At(0).Equal(model.NewJSON(text)) {
				t.Fatalf("reset: %+v %v", reset, err)
			}
		})
	}
	m := &Model{}
	if _, err := m.ResetContext(t.Context(), []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, Replay: model.NewReplay("anthropic", "model", "endpoint", []model.JSON{model.NewJSON(thinking)})})}); err == nil {
		t.Fatal("empty native assistant accepted")
	}
}
