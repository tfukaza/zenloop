package providerutil

import (
	"context"
	"slices"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ResetHistory discards native replay and readable reasoning at an explicit
// prefix reset. Provider adapters serialize the remaining portable conversation.
func ResetHistory(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := slices.Clone(messages)
	for i, message := range out {
		calls := make([]model.ToolCall, message.ToolCalls().Len())
		for j, call := range message.ToolCalls().All() {
			calls[j] = call.WithIdentity(call.ID(), "")
		}
		results := make([]model.ToolResult, message.ToolResults().Len())
		for j, result := range message.ToolResults().All() {
			results[j] = result.WithCorrelation("", result.Name())
		}
		out[i] = message.WithReplay(model.Replay{}).WithoutReasoning().WithToolCalls(calls).WithToolResults(results)
	}
	return out, nil
}
