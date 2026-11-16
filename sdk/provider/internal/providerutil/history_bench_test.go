package providerutil_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

func BenchmarkHistoryCorrelation(b *testing.B) {
	for _, mode := range []string{"raw-native", "readable-native", "mixed"} {
		b.Run(mode, func(b *testing.B) {
			native := model.NewReplay("test", "model", "endpoint", nil)
			history := make([]model.Message, 0, 256)
			for i := range 128 {
				call := model.NewToolCall(model.ToolCallInput{ID: fmt.Sprintf("native-%d", i), Name: "echo", Arguments: json.RawMessage(`{}`)})
				if mode != "raw-native" {
					call = call.WithIdentity(fmt.Sprintf("echo-calm-blue-otter-%d", i+1), call.ID())
				}
				assistant := model.NewMessage(model.MessageInput{Role: model.Assistant, Replay: native, ToolCalls: []model.ToolCall{call}})
				if mode == "mixed" && i%2 == 0 {
					{
						input := assistant.Input()
						input.Replay = model.Replay{}
						assistant = model.NewMessage(input)
					}
				}
				history = append(history, assistant, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: call.ID(), Name: "echo", Data: json.RawMessage(`{}`)})}}))
			}
			compatible := func(data model.Replay) bool { return data.Equal(native) }
			frozen := model.NewList(history)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := providerutil.PortableHistory(frozen, compatible); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
