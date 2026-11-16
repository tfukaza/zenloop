package google

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

type responseStep struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Content   []textContent   `json:"content"`
	Summary   []textContent   `json:"summary"`
	Error     json.RawMessage `json:"error"`
}

func (m *Model) response(body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return model.Response{}, fmt.Errorf("google: decode response: %w", err)
	}
	if fields == nil {
		return model.Response{}, fmt.Errorf("google: missing interaction")
	}
	message := model.MessageInput{Role: model.Assistant}
	defer func() { out.Message = model.NewMessage(message) }()
	out = model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant}), Metadata: providerutil.MetadataFields(fields)}
	usage := providerutil.DecodeObject(fields["usage"])
	m.applyUsage(&out, usage)
	var steps []providerutil.ResponseBlock[responseStep]
	if raw := fields["steps"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &steps); err != nil {
			return out, fmt.Errorf("google: decode steps: %w", err)
		}
	}
	blocks := make([]model.JSON, len(steps))
	for i, raw := range steps {
		blocks[i] = raw.Native
	}
	message.Replay = model.NewReplay("google", m.name, m.client.BaseURL, blocks)
	var text strings.Builder
	blocked := false
	for _, native := range steps {
		step := native.Projection
		if err := native.Err; err != nil {
			return out, fmt.Errorf("google: decode step: %w", err)
		}
		switch step.Type {
		case "function_call":
			if len(step.Arguments) == 0 {
				step.Arguments = json.RawMessage("null")
			}
			arguments := bytes.TrimSpace(step.Arguments)
			if arguments[0] != '{' && !bytes.Equal(arguments, []byte("null")) {
				return out, fmt.Errorf("google: function arguments must be an object")
			}
			message.ToolCalls = append(message.ToolCalls, model.NewToolCall(model.ToolCallInput{ID: step.ID, Name: step.Name, Arguments: step.Arguments}))
		case "model_output":
			if len(step.Error) > 0 && string(step.Error) != "null" {
				blocked = true
			}
			for _, content := range step.Content {
				if content.Type != "text" {
					return out, fmt.Errorf("google: non-text output is unsupported")
				}
				text.WriteString(content.Text)
			}
		case "thought":
			for _, summary := range step.Summary {
				if summary.Type == "text" {
					message.Reasoning = append(message.Reasoning, summary.Text)
				}
			}
		default:
			return out, fmt.Errorf("google: unsupported generated step %q", step.Type)
		}
	}
	message.Text = text.String()
	status := providerutil.String(fields["status"])
	switch status {
	case "incomplete", "budget_exceeded", "requires_continuation":
		out.StopReason = model.OutputLimit
	case "completed", "requires_action":
		switch {
		case blocked:
			out.StopReason = model.Blocked
		case len(message.ToolCalls) > 0:
			out.StopReason = model.ToolCalls
		case status == "requires_action":
			return out, fmt.Errorf("google: requires_action without function calls")
		default:
			out.StopReason = model.Complete
		}
	default:
		return out, fmt.Errorf("google: unexpected interaction status %q", status)
	}
	return out, nil
}

func (m *Model) applyUsage(out *model.Response, usage map[string]json.RawMessage) {
	out.Usage.CachedInputTokens = providerutil.Counter(usage["total_cached_tokens"])
	out.Usage.ReasoningTokens = providerutil.Counter(usage["total_thought_tokens"])
	if input := providerutil.Counter(usage["total_input_tokens"]); input != nil {
		out.Usage.InputTokens = *input
		if *input >= 0 {
			out.InputTokenCount = &model.TokenCount{Known: true, Tokens: *input, Provider: "google", Model: m.name, Source: "reported_usage", Accuracy: "reported"}
		}
	}
	if output := providerutil.Counter(usage["total_output_tokens"]); output != nil {
		out.Usage.OutputTokens = *output
	}
	if total := providerutil.Counter(usage["total_tokens"]); total != nil {
		out.Usage.TotalTokens = *total
	} else {
		out.Usage.TotalTokens = out.Usage.InputTokens + out.Usage.OutputTokens
		if out.Usage.ReasoningTokens != nil {
			out.Usage.TotalTokens += *out.Usage.ReasoningTokens
		}
	}
}
