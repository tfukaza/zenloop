package compaction

import (
	"fmt"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestEstimatePayloadByteLengths(t *testing.T) {
	for _, text := range []string{"plain", "quote\"\n\\中文", "\xff\n", ""} {
		for _, data := range [][]byte{nil, {}, []byte(`{"text":"line\n"}`), []byte(" {\"value\":1} "), []byte("broken\xff")} {
			req := model.NewRequest(model.RequestInput{SystemPrompt: text, Messages: []model.Message{
				model.NewMessage(model.MessageInput{Role: model.User, Text: text}),
				model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "c", Name: "echo", Data: data})}}),
			}})
			// Prompt framing, two message frames, result framing, and JSON null tools.
			size := len(text) + 128 + len("user") + len(text) + 32 + len("tool") + 32 + 2*len("c") + len("echo") + len(data) + 80 + len("null")
			if got := estimate(req); got.Tokens != int64((size+3)/4) {
				t.Fatalf("text=%q data=%q: got %d want %d", text, data, got.Tokens, (size+3)/4)
			}
		}
	}
}

var measuredLargeCount model.TokenCount

func BenchmarkLargePayloadCounting(b *testing.B) {
	for _, mib := range []int{4, 16} {
		text := strings.Repeat("line\n\"code\\中文", mib*(1<<20)/len("line\n\"code\\中文"))
		user := model.NewMessage(model.MessageInput{Role: model.User, Text: text})
		result := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: tool.Text(text)})}})
		for _, kind := range []string{"full_text", "full_tool", "hybrid_new_tool", "hybrid_prompt"} {
			messages := []model.Message{user}
			if kind == "full_tool" {
				messages = []model.Message{result}
			}
			prompt := ""
			if kind == "hybrid_prompt" {
				prompt = text
			}
			req := model.NewRequest(model.RequestInput{SystemPrompt: prompt, Messages: messages})
			m := &measuredModel{}
			old, _ := sdk.NewPreparedRequest(m, req)
			if _, err := old.TokenCount(b.Context()); err != nil {
				b.Fatal(err)
			}
			if kind == "hybrid_new_tool" {
				messages = append(messages, result)
			} else {
				messages = append(messages, model.NewMessage(model.MessageInput{Role: model.User, Text: "next"}))
			}
			current, _ := sdk.NewPreparedRequest(m, model.NewRequest(model.RequestInput{SystemPrompt: prompt, Messages: messages}))
			ctx := sdk.ContextManagementContext{Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: m}}, Request: current, Previous: &sdk.ModelObservation{Model: m, Request: old}}
			b.Run(fmt.Sprintf("%s/%dMiB", kind, mib), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if strings.HasPrefix(kind, "full_") {
						measuredLargeCount = estimate(req)
					} else {
						measuredLargeCount = hybrid(ctx)
					}
					if !measuredLargeCount.Known {
						b.Fatal("missing count")
					}
				}
			})
		}
	}
}
