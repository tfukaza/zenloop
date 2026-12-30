// Package chatcompletions encodes and decodes the Chat Completions wire format
// shared by Inception and OpenRouter.
package chatcompletions

import (
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
)

var nativeContent = conversation.PartEncoder{TextType: "text", Image: func(mimeType, data string) map[string]any {
	return map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:" + mimeType + ";base64," + data}}
}}

type functionDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters,omitzero"`
	Strict      bool   `json:"strict"`
}

type functionTool struct {
	Type     string             `json:"type"`
	Function functionDefinition `json:"function"`
}

// Request projects history and tool declarations into Chat Completions format.
// The adapter validates image inputs and decides which native replay is compatible.
func Request(req model.Request, compatible func(model.Replay) bool, providerID, modelID string, maxTokens int, strictTools bool) (map[string]any, error) {
	history, err := conversation.PortableHistory(req.Messages(), compatible)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", providerID, err)
	}
	messages := make([]any, 0, len(history)+1)
	if !req.PreparedSystemPrompt().Empty() {
		messages = append(messages, map[string]any{"role": "system", "content": req.PreparedSystemPrompt()})
	}
	for _, msg := range history {
		switch msg.Role() {
		case model.User, model.Developer:
			content := any(msg.PreparedText())
			if parts := msg.Content(); conversation.HasImages(parts) {
				content = nativeContent.Parts(parts)
			}
			messages = append(messages, map[string]any{"role": "user", "content": content})
		case model.Assistant:
			if native := msg.Replay(); compatible(native) {
				if native.Blocks().Len() != 1 {
					return nil, fmt.Errorf("%s: retained replay requires one assistant message", providerID)
				}
				messages = append(messages, native.Blocks().At(0))
			} else {
				assistant := map[string]any{"role": "assistant", "content": msg.PreparedText()}
				if msg.ToolCalls().Len() > 0 {
					calls := make([]any, 0, msg.ToolCalls().Len())
					for _, call := range msg.ToolCalls().All() {
						calls = append(calls, map[string]any{"id": conversation.CallID(call), "type": "function", "function": map[string]string{"name": call.Name(), "arguments": call.Arguments().String()}})
					}
					assistant["tool_calls"] = calls
				}
				if !msg.PreparedText().Empty() || msg.ToolCalls().Len() > 0 {
					messages = append(messages, assistant)
				}
			}
		case model.Tool:
			for _, result := range msg.ToolResults().All() {
				text := any(result.PreparedEnvelope())
				if conversation.HasImages(result.Content()) {
					text = nativeContent.ToolResultParts(result)
				}
				messages = append(messages, map[string]any{"role": "tool", "content": text, "tool_call_id": conversation.ResultID(result)})
			}
		default:
			return nil, fmt.Errorf("%s: unsupported history role %q", providerID, msg.Role())
		}
	}
	fields := map[string]any{"model": modelID, "messages": messages, "max_completion_tokens": maxTokens, "stream": false}
	if req.Tools().Len() > 0 {
		tools := make([]functionTool, req.Tools().Len())
		for i, definition := range req.Tools().All() {
			tools[i] = functionTool{Type: "function", Function: functionDefinition{
				Name: definition.Name(), Description: definition.Description(), Parameters: conversation.ToolParameters(definition.Parameters(), strictTools), Strict: strictTools,
			}}
		}
		fields["tools"] = tools
	}
	return fields, nil
}
