package compaction

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// BenchmarkNoopCompaction holds message count fixed while payload bytes grow.
// Construction and the initial reported token count are outside the timed loop.
func BenchmarkNoopCompaction(b *testing.B) {
	for _, mib := range []int{1, 4, 16} {
		b.Run(fmt.Sprintf("MiB=%d", mib), func(b *testing.B) {
			m := &measuredModel{}
			session, err := sdk.NewSession(b.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := session.Close(context.Background()); err != nil {
					b.Error(err)
				}
			})
			entries := make([]sdk.ContextMessage, 0, 48)
			for i := range 16 {
				id := fmt.Sprintf("call-%d", i)
				entries = append(entries,
					sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})},
					sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: []byte(`{}`)})}})},
					sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Name: "echo", Data: tool.Text(strings.Repeat("x", mib*(1<<20)/16))})}})},
				)
			}
			err = session.EditContext(b.Context(), func(c sdk.ContextEditContext) error {
				return c.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: entries}))
			})
			if err != nil {
				b.Fatal(err)
			}
			window := session.ContextWindow()
			request, err := sdk.NewPreparedRequest(m, model.NewRequest(model.RequestInput{Messages: windowMessages(window)}))
			if err != nil {
				b.Fatal(err)
			}
			if _, err := request.TokenCount(b.Context()); err != nil {
				b.Fatal(err)
			}
			policy, err := New(Config{InputWindowTokens: 1 << 30})
			if err != nil {
				b.Fatal(err)
			}
			observation := &sdk.ModelObservation{Model: m, Request: request}
			b.ReportAllocs()
			for b.Loop() {
				err = session.EditContext(b.Context(), func(c sdk.ContextEditContext) error {
					return policy.Compact(sdk.ContextManagementContext{Context: c.Context, Agent: c.Agent, Request: request, Window: window, Editor: c.Editor, Previous: observation})
				})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
