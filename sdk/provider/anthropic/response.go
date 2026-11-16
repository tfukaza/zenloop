package anthropic

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

type responseContent struct {
	Type        string          `json:"type"`
	Text        string          `json:"text"`
	Thinking    string          `json:"thinking"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	ToolsetName string          `json:"toolset_name"`
	Input       json.RawMessage `json:"input"`
}

func (m *Model) response(body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return model.Response{}, fmt.Errorf("anthropic: decode response: %w", err)
	}
	if fields == nil {
		return model.Response{}, fmt.Errorf("anthropic: missing response")
	}
	var native []providerutil.ResponseBlock[responseContent]
	message := model.MessageInput{Role: model.Assistant}
	defer func() { out.Message = model.NewMessage(message) }()
	out = model.Response{Metadata: providerutil.MetadataFields(fields)}
	if content := fields["content"]; len(content) > 0 {
		if err := json.Unmarshal(content, &native); err != nil {
			return out, fmt.Errorf("anthropic: decode content: %w", err)
		}
	}
	blocks := make([]model.JSON, len(native))
	for i, raw := range native {
		blocks[i] = raw.Native
	}
	message.Replay = model.NewReplay("anthropic", m.name, m.client.BaseURL, blocks)
	usage := providerutil.DecodeObject(fields["usage"])
	input := providerutil.Counter(usage["input_tokens"])
	read := providerutil.Counter(usage["cache_read_input_tokens"])
	write := providerutil.Counter(usage["cache_creation_input_tokens"])
	output := providerutil.Counter(usage["output_tokens"])
	if input != nil {
		out.Usage.InputTokens = *input
	}
	if read != nil {
		out.Usage.InputTokens += *read
	}
	if write != nil {
		out.Usage.InputTokens += *write
	}
	if output != nil {
		out.Usage.OutputTokens = *output
	}
	out.Usage.TotalTokens = out.Usage.InputTokens + out.Usage.OutputTokens
	out.Usage.CachedInputTokens = read
	out.Usage.CacheWriteTokens = write
	if input != nil && *input >= 0 && validCacheCount(usage["cache_read_input_tokens"], read) && validCacheCount(usage["cache_creation_input_tokens"], write) && out.Usage.InputTokens >= 0 {
		out.InputTokenCount = &model.TokenCount{Known: true, Tokens: out.Usage.InputTokens, Provider: "anthropic", Model: m.name, Source: "reported_usage", Accuracy: "reported"}
	}
	var text strings.Builder
	for _, block := range native {
		projection := block.Projection
		if err := block.Err; err != nil {
			return out, fmt.Errorf("anthropic: decode content block: %w", err)
		}
		switch projection.Type {
		case "text":
			text.WriteString(projection.Text)
		case "tool_use":
			if projection.ToolsetName != "" {
				return out, fmt.Errorf("anthropic: toolsets are unsupported")
			}
			message.ToolCalls = append(message.ToolCalls, model.NewToolCall(model.ToolCallInput{ID: projection.ID, Name: projection.Name, Arguments: projection.Input}))
		case "thinking":
			if projection.Thinking != "" {
				message.Reasoning = append(message.Reasoning, projection.Thinking)
			}
		case "redacted_thinking":
		default:
			return out, fmt.Errorf("anthropic: unsupported content block %q", projection.Type)
		}
	}
	message.Text = text.String()
	stop := providerutil.String(fields["stop_reason"])
	switch stop {
	case "end_turn", "stop_sequence":
		out.StopReason = model.Complete
	case "tool_use":
		out.StopReason = model.ToolCalls
	case "max_tokens", "model_context_window_exceeded":
		out.StopReason = model.OutputLimit
	case "refusal":
		out.StopReason = model.Refusal
	default:
		return out, fmt.Errorf("anthropic: unsupported stop reason %q", stop)
	}
	return out, nil
}

func validCacheCount(raw json.RawMessage, count *int64) bool {
	return len(raw) == 0 || string(raw) == "null" || count != nil && *count >= 0
}
