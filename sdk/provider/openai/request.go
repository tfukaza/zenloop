package openai

import (
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

type functionTool struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters,omitzero"`
	Strict      bool   `json:"strict"`
}

// input builds the shared generation/counting fields without SDK marshalers.
// Native assistant items remain raw; all other fields use ordinary JSON values.
func (m *Model) input(req model.Request) (map[string]any, error) {
	if err := providerutil.ValidateImages(m, req); err != nil {
		return nil, err
	}

	compatible := func(native model.Replay) bool {
		return native.Provider() == "openai" && native.Model() == m.name && native.Endpoint() == m.client.BaseURL
	}
	history, err := providerutil.PortableHistory(req.Messages(), compatible)
	if err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}

	input := make([]any, 0, req.Messages().Len())
	for _, msg := range history {
		switch msg.Role() {
		case model.User:
			content := any(msg.PreparedText())
			if providerutil.HasImages(msg.Content()) {
				content = providerutil.ImageParts(msg.Content(), "openai")
			}
			input = append(input, map[string]any{"role": "user", "content": content})
		case model.Assistant:
			if native := msg.Replay(); compatible(native) {
				for _, item := range native.Blocks().All() {
					input = append(input, item)
				}
			} else {
				if !msg.PreparedText().Empty() {
					input = append(input, map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": msg.PreparedText()}}})
				}
				for _, call := range msg.ToolCalls().All() {
					input = append(input, map[string]any{"type": "function_call", "call_id": providerutil.CallID(call), "name": call.Name(), "arguments": call.Arguments().String()})
				}
			}
		case model.Tool:
			for _, r := range msg.ToolResults().All() {
				text := any(r.PreparedEnvelope())
				if providerutil.HasImages(r.Content()) {
					text = providerutil.ToolImageParts(r, "openai")
				}
				input = append(input, map[string]any{"type": "function_call_output", "call_id": providerutil.ResultID(r), "output": text})
			}
		default:
			return nil, fmt.Errorf("openai: unsupported history role %q", msg.Role())
		}
	}
	fields := map[string]any{"model": m.name, "instructions": req.PreparedSystemPrompt(), "parallel_tool_calls": true}
	if len(input) > 0 {
		fields["input"] = input
	}
	if req.Tools().Len() > 0 {
		tools := make([]functionTool, req.Tools().Len())
		for i, d := range req.Tools().All() {
			tools[i] = functionTool{Type: "function", Name: d.Name(), Description: d.Description(), Parameters: providerutil.ToolParameters(d.Parameters(), m.strictTools), Strict: m.strictTools}
		}
		fields["tools"] = tools
	}
	return fields, nil
}

// ImageInputFormats reports image formats supported by this adapter.
func (m *Model) ImageInputFormats() []string {
	return []string{"image/png", "image/jpeg", "image/webp", "image/gif"}
}
