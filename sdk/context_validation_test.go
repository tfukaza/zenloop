package sdk

import (
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestContextValidationContracts(t *testing.T) {
	call := model.NewToolCall(model.ToolCallInput{ID: "call", Name: "echo", Arguments: json.RawMessage(`{}`)})
	assistant := model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call}})
	result := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: json.RawMessage("{\"text\":\"original\"}")})}})
	for _, tc := range []struct {
		name     string
		messages []model.Message
		valid    bool
	}{
		{"empty", nil, true},
		{"ordinary text", []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "task"}), model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "answer"})}, true},
		{"complete tool exchange", []model.Message{assistant, result}, true},
		{"unknown role", []model.Message{model.NewMessage(model.MessageInput{Role: "system", Text: "unsupported"})}, false},
		{"user tool calls", []model.Message{model.NewMessage(model.MessageInput{Role: model.User, ToolCalls: []model.ToolCall{call}})}, false},
		{"user tool results", []model.Message{model.NewMessage(model.MessageInput{Role: model.User, ToolResults: result.Input().ToolResults})}, false},
		{"assistant tool results", []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolResults: result.Input().ToolResults})}, false},
		{"missing results", []model.Message{assistant}, false},
		{"orphan results", []model.Message{result}, false},
		{"missing call identity", []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{Name: "echo"})}}), result}, false},
		{"missing call name", []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call"})}}), result}, false},
		{"duplicate call identity", []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call, call}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{result.ToolResults().At(0), result.ToolResults().At(0)}})}, false},
		{"missing result entry", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.Tool})}, false},
		{"wrong result identity", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "other", Name: "echo"})}})}, false},
		{"wrong result name", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "other"})}})}, false},
		{"result contains calls", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.Tool, ToolCalls: []model.ToolCall{call}, ToolResults: result.Input().ToolResults})}, false},
		{"interrupted exchange", []model.Message{assistant, model.NewMessage(model.MessageInput{Role: model.User, Text: "interrupted"}), result}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var list messageList
			for _, message := range tc.messages {
				list.appendMessage(message)
			}
			if err := list.validate(); (err == nil) != tc.valid {
				t.Fatalf("list validity = %v, expected valid=%t", err, tc.valid)
			}
			if _, err := list.snapshot().UnitCursor(); (err == nil) != tc.valid {
				t.Fatalf("cursor validity = %v, expected valid=%t", err, tc.valid)
			}
		})
	}
}
