// Package conversation validates complete conversation message units.
package conversation

import (
	"fmt"

	"github.com/tfukaza/zenloop/sdk/internal/execution"
	"github.com/tfukaza/zenloop/sdk/model"
)

// ValidateUnit checks a plain message or a complete assistant/tool batch.
func ValidateUnit(id string, message model.Message, next *model.Message, invalidResponse error) (int, error) {
	switch message.Role() {
	case model.User, model.Developer:
		if message.ToolCalls().Len() > 0 || message.ToolResults().Len() > 0 {
			return 0, fmt.Errorf("user message contains tool data")
		}
	case model.Assistant:
		if message.ToolResults().Len() > 0 {
			return 0, fmt.Errorf("assistant message contains tool results")
		}
		if message.ToolCalls().Len() == 0 {
			return 1, nil
		}
		if err := execution.ValidateCalls(message.ToolCalls(), invalidResponse); err != nil {
			return 0, fmt.Errorf("%v", err)
		}
		if next == nil {
			return 0, fmt.Errorf("missing results for %q", id)
		}
		r := *next
		if r.Role() != model.Tool || r.ToolResults().Len() != message.ToolCalls().Len() || r.ToolCalls().Len() > 0 {
			return 0, fmt.Errorf("incomplete tool batch for %q", id)
		}
		for i, call := range message.ToolCalls().All() {
			result := r.ToolResults().At(i)
			if result.CallID() != call.ID() || result.Name() != call.Name() {
				return 0, fmt.Errorf("mismatched tool result for %q", call.ID())
			}
		}
		return 2, nil
	case model.Tool:
		return 0, fmt.Errorf("orphan tool result %q", id)
	default:
		return 0, fmt.Errorf("unsupported message role %q", message.Role())
	}
	return 1, nil
}
