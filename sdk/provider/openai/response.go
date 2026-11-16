package openai

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

type responseItem struct {
	Type      string                                 `json:"type"`
	Role      string                                 `json:"role"`
	Status    string                                 `json:"status"`
	CallID    string                                 `json:"call_id"`
	Name      string                                 `json:"name"`
	Arguments string                                 `json:"arguments"`
	Async     bool                                   `json:"async"`
	Namespace string                                 `json:"namespace"`
	Content   []struct{ Type, Text, Refusal string } `json:"content"`
	Summary   []struct{ Text string }                `json:"summary"`
}

func (m *Model) response(body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return model.Response{}, fmt.Errorf("openai: decode response: %w", err)
	}
	if fields == nil {
		return model.Response{}, fmt.Errorf("openai: missing response")
	}
	var native []providerutil.ResponseBlock[responseItem]
	message := model.MessageInput{Role: model.Assistant}
	defer func() { out.Message = model.NewMessage(message) }()
	out = model.Response{Metadata: providerutil.MetadataFields(fields)}
	if raw := fields["output"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &native); err != nil {
			return out, fmt.Errorf("openai: decode output: %w", err)
		}
	}
	blocks := make([]model.JSON, len(native))
	for i, raw := range native {
		blocks[i] = raw.Native
	}
	message.Replay = model.NewReplay("openai", m.name, m.client.BaseURL, blocks)
	usage := providerutil.DecodeObject(fields["usage"])
	setTotal := func(key string, target *int64) {
		if count := providerutil.Counter(usage[key]); count != nil {
			*target = *count
		}
	}
	setTotal("input_tokens", &out.Usage.InputTokens)
	setTotal("output_tokens", &out.Usage.OutputTokens)
	setTotal("total_tokens", &out.Usage.TotalTokens)
	inputDetails := providerutil.DecodeObject(usage["input_tokens_details"])
	out.Usage.CachedInputTokens = providerutil.Counter(inputDetails["cached_tokens"])
	out.Usage.CacheWriteTokens = providerutil.Counter(inputDetails["cache_write_tokens"])
	out.Usage.ReasoningTokens = providerutil.Counter(providerutil.DecodeObject(usage["output_tokens_details"])["reasoning_tokens"])
	if count := providerutil.Counter(usage["input_tokens"]); count != nil && *count >= 0 {
		out.InputTokenCount = &model.TokenCount{Known: true, Tokens: *count, Provider: "openai", Model: m.name, Source: "reported_usage", Accuracy: "reported"}
	}
	var text strings.Builder
	refused, partial := false, false
	for _, raw := range native {
		item := raw.Projection
		if err := raw.Err; err != nil {
			return out, fmt.Errorf("openai: decode output item: %w", err)
		}
		if item.Status != "" && item.Status != "completed" {
			partial = true
		}
		switch item.Type {
		case "message":
			if item.Role != "assistant" {
				return out, fmt.Errorf("openai: unexpected generated role %q", item.Role)
			}
			for _, block := range item.Content {
				switch block.Type {
				case "output_text":
					text.WriteString(block.Text)
				case "refusal":
					refused = true
					text.WriteString(block.Refusal)
				default:
					return out, fmt.Errorf("openai: unsupported message content %q", block.Type)
				}
			}
		case "function_call":
			if item.Async || item.Namespace != "" {
				return out, fmt.Errorf("openai: asynchronous or namespaced function calls are unsupported")
			}
			message.ToolCalls = append(message.ToolCalls, model.NewToolCall(model.ToolCallInput{ID: item.CallID, Name: item.Name, Arguments: json.RawMessage(item.Arguments)}))
		case "reasoning":
			for _, summary := range item.Summary {
				message.Reasoning = append(message.Reasoning, summary.Text)
			}
		default:
			return out, fmt.Errorf("openai: unsupported output item %q", item.Type)
		}
	}
	message.Text = text.String()
	switch status := providerutil.String(fields["status"]); status {
	case "incomplete":
		if providerutil.String(providerutil.DecodeObject(fields["incomplete_details"])["reason"]) == "content_filter" {
			out.StopReason = model.Blocked
		} else {
			out.StopReason = model.OutputLimit
		}
	case "completed":
		switch {
		case partial:
			out.StopReason = model.OutputLimit
		case refused:
			out.StopReason = model.Refusal
		case len(message.ToolCalls) > 0:
			out.StopReason = model.ToolCalls
		default:
			out.StopReason = model.Complete
		}
	default:
		return out, fmt.Errorf("openai: unexpected response status %q: %s", status, providerutil.String(providerutil.DecodeObject(fields["error"])["message"]))
	}
	return out, nil
}
