package anthropic

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

type functionTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  any             `json:"input_schema"`
	Strict       bool            `json:"strict,omitempty"`
	CacheControl json.RawMessage `json:"cache_control,omitempty"`
}

// input builds generation and counting input without intermediate JSON encoding.
func (m *Model) input(req model.Request) (map[string]any, int, error) {
	if err := providerutil.ValidateImages(m, req); err != nil {
		return nil, 0, err
	}

	compatible := func(native model.Replay) bool {
		return native.Provider() == "anthropic" && native.Model() == m.name && native.Endpoint() == m.client.BaseURL
	}
	history, err := providerutil.PortableHistory(req.Messages(), compatible)
	if err != nil {
		return nil, 0, fmt.Errorf("anthropic: %w", err)
	}

	fields := map[string]any{"model": m.name}
	if !req.PreparedSystemPrompt().Empty() {
		fields["system"] = []any{map[string]any{"type": "text", "text": req.PreparedSystemPrompt()}}
	}
	messages := make([]any, 0, req.Messages().Len())
	persistentBoundary := req.Messages().Len() - req.RequestOnlyMessages().Len()
	persistentMessages := 0
	for i, msg := range history {
		switch msg.Role() {
		case model.User:
			content := []any{map[string]any{"type": "text", "text": msg.PreparedText()}}
			if providerutil.HasImages(msg.Content()) {
				content = providerutil.ImageParts(msg.Content(), "anthropic")
			}
			messages = append(messages, map[string]any{"role": "user", "content": content})
		case model.Assistant:
			if native := msg.Replay(); compatible(native) {
				blocks := make([]any, 0, native.Blocks().Len())
				for _, block := range native.Blocks().All() {
					blocks = append(blocks, block)
				}
				messages = append(messages, map[string]any{"role": "assistant", "content": blocks})
			} else {
				var blocks []any
				if !msg.PreparedText().Empty() {
					blocks = append(blocks, map[string]any{"type": "text", "text": msg.PreparedText()})
				}
				for _, call := range msg.ToolCalls().All() {
					blocks = append(blocks, map[string]any{"type": "tool_use", "id": providerutil.CallID(call), "name": call.Name(), "input": call.Arguments()})
				}
				if len(blocks) > 0 {
					messages = append(messages, map[string]any{"role": "assistant", "content": blocks})
				}
			}
		case model.Tool:
			blocks := make([]any, 0, msg.ToolResults().Len())
			for _, r := range msg.ToolResults().All() {
				content := []any{map[string]any{"type": "text", "text": r.PreparedEnvelope()}}
				if providerutil.HasImages(r.Content()) {
					content = providerutil.ToolImageParts(r, "anthropic")
				}
				blocks = append(blocks, map[string]any{"type": "tool_result", "tool_use_id": providerutil.ResultID(r), "content": content, "is_error": r.HasError()})
			}
			messages = append(messages, map[string]any{"role": "user", "content": blocks})
		default:
			return nil, 0, fmt.Errorf("anthropic: unsupported history role %q", msg.Role())
		}
		if i < persistentBoundary {
			persistentMessages = len(messages)
		}
	}
	if len(messages) > 0 {
		fields["messages"] = messages
	}
	if req.Tools().Len() > 0 {
		tools := make([]functionTool, req.Tools().Len())
		for i, d := range req.Tools().All() {
			tools[i] = functionTool{Name: d.Name(), Description: d.Description(), InputSchema: providerutil.ToolParameters(d.Parameters(), m.strictTools), Strict: m.strictTools}
		}
		fields["tools"] = tools
	}
	return fields, persistentMessages, nil
}

// ImageInputFormats reports image formats supported by this adapter.
func (m *Model) ImageInputFormats() []string {
	return []string{"image/png", "image/jpeg", "image/webp", "image/gif"}
}
