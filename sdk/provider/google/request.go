package google

import (
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type functionTool struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters,omitzero"`
}

func (m *Model) input(req model.Request) (map[string]any, error) {
	if err := providerutil.ValidateImages(m, req); err != nil {
		return nil, err
	}

	compatible := func(native model.Replay) bool {
		return native.Provider() == "google" && native.Model() == m.name && native.Endpoint() == m.client.BaseURL
	}
	messages, err := providerutil.PortableHistory(req.Messages(), compatible)
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}

	var history []any
	for _, msg := range messages {
		switch msg.Role() {
		case model.User:
			content := []any{map[string]any{"type": "text", "text": msg.PreparedText()}}
			if providerutil.HasImages(msg.Content()) {
				content = providerutil.ImageParts(msg.Content(), "google")
			}
			history = append(history, map[string]any{"type": "user_input", "content": content})
		case model.Assistant:
			if native := msg.Replay(); compatible(native) {
				for _, step := range native.Blocks().All() {
					history = append(history, step)
				}
			} else {
				if !msg.PreparedText().Empty() {
					history = append(history, map[string]any{"type": "model_output", "content": []any{map[string]any{"type": "text", "text": msg.PreparedText()}}})
				}
				for _, call := range msg.ToolCalls().All() {
					history = append(history, map[string]any{"type": "function_call", "id": providerutil.CallID(call), "name": call.Name(), "arguments": call.Arguments()})
				}
			}
		case model.Tool:
			for _, result := range msg.ToolResults().All() {
				content := []any{map[string]any{"type": "text", "text": result.PreparedEnvelope()}}
				if providerutil.HasImages(result.Content()) {
					content = providerutil.ToolImageParts(result, "google")
				}
				history = append(history, map[string]any{"type": "function_result", "call_id": providerutil.ResultID(result), "name": result.Name(), "is_error": result.HasError(), "result": content})
			}
		default:
			return nil, fmt.Errorf("google: unsupported history role %q", msg.Role())
		}
	}
	fields := map[string]any{"model": m.name, "input": history, "system_instruction": req.PreparedSystemPrompt(), "store": false, "stream": false}
	if req.Tools().Len() > 0 {
		tools := make([]functionTool, req.Tools().Len())
		for i, definition := range req.Tools().All() {
			tools[i] = functionTool{Type: "function", Name: definition.Name(), Description: definition.Description(), Parameters: providerutil.ToolParameters(definition.Parameters(), false)}
		}
		fields["tools"] = tools
	}
	return fields, nil
}

// ImageInputFormats reports image formats supported by this adapter.
func (m *Model) ImageInputFormats() []string {
	return []string{"image/png", "image/jpeg", "image/webp"}
}
