package compaction

import (
	"fmt"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func benchmarkWindow(rounds int) sdk.ContextWindow {
	var w []sdk.ContextMessage
	for i := range rounds {
		id := fmt.Sprint(i)
		w = append(w,
			sdk.ContextMessage{ID: sdk.MessageID("u" + id), Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})},
			sdk.ContextMessage{ID: sdk.MessageID("c" + id), Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: []byte(`{}`)})}})},
			sdk.ContextMessage{ID: sdk.MessageID("r" + id), Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Name: "echo", Data: []byte(`"` + strings.Repeat("x", 4096) + `"`)})}})},
		)
	}
	return sdk.NewContextWindow(sdk.ContextWindowInput{Messages: w})
}

func BenchmarkRetention(b *testing.B) {
	for _, n := range []int{100, 1000} {
		w := benchmarkWindow(n)
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := retention(w, 10); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkHybridMeasurement(b *testing.B) {
	for _, n := range []int{100, 1000} {
		m := &measuredModel{}
		w := benchmarkWindow(n)
		req := model.NewRequest(model.RequestInput{Messages: windowMessages(w)})
		old, err := sdk.NewPreparedRequest(m, req)
		if err != nil {
			b.Fatal(err)
		}
		if _, err = old.TokenCount(b.Context()); err != nil {
			b.Fatal(err)
		}
		input := req.Input()
		input.Messages = append(input.Messages, model.NewMessage(model.MessageInput{Role: model.User, Text: "next"}))
		req = model.NewRequest(input)
		current, err := sdk.NewPreparedRequest(m, req)
		if err != nil {
			b.Fatal(err)
		}
		ctx := sdk.ContextManagementContext{Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: m}}, Request: current, Previous: &sdk.ModelObservation{Model: m, Request: old}}
		c := &Compactor{config: Config{InputWindowTokens: 100000000}}
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := c.measure(ctx, current, true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestRetentionZeroProtectsNewestUserAndFinalBatch(t *testing.T) {
	w := benchmarkWindow(2)
	w = sdk.NewContextWindow(sdk.ContextWindowInput{Messages: append([]sdk.ContextMessage{{ID: "checkpoint", Kind: checkpointKind, Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "old checkpoint"})}}, w.Input().Messages...)})
	kept, protected, err := retention(w, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []sdk.MessageID{"u1", "c1", "r1"}
	if len(kept) != len(want) {
		t.Fatalf("kept %v", kept)
	}
	for i, id := range want {
		if kept[i].ID != id || !protected[id] {
			t.Fatalf("missing protected %s", id)
		}
	}
}
