// Package responses contains the shared wire types for Responses adapters.
package responses

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

var Content = conversation.PartEncoder{TextType: "input_text", Image: func(mimeType, data string) map[string]any {
	return map[string]any{"type": "input_image", "image_url": "data:" + mimeType + ";base64," + data, "detail": "auto"}
}}

// ToolChoice selects auto, none, required, or a named function.
type ToolChoice struct {
	Type string `yaml:"type"`
	Name string `yaml:"name"`
}

func (c ToolChoice) MarshalJSON() ([]byte, error) {
	if c.Type == "function" {
		if c.Name == "" {
			return nil, fmt.Errorf("function tool choice requires a name")
		}
		return json.Marshal(map[string]string{"type": "function", "name": c.Name})
	}
	if c.Name != "" {
		return nil, fmt.Errorf("tool name requires function choice")
	}
	switch c.Type {
	case "auto", "none", "required":
		return json.Marshal(c.Type)
	default:
		return nil, fmt.Errorf("unsupported tool choice %q", c.Type)
	}
}

type FunctionTool struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters,omitzero"`
	Strict      bool   `json:"strict"`
	Deferred    bool   `json:"defer_loading,omitempty"`
}

type Item struct {
	Type        string                                 `json:"type"`
	Role        string                                 `json:"role"`
	Status      string                                 `json:"status"`
	CallID      string                                 `json:"call_id"`
	Name        string                                 `json:"name"`
	Arguments   json.RawMessage                        `json:"arguments"`
	Async       bool                                   `json:"async"`
	ServerLabel string                                 `json:"server_label"`
	Namespace   string                                 `json:"namespace"`
	Execution   string                                 `json:"execution"`
	Tools       []LoadedTool                           `json:"tools"`
	Content     []struct{ Type, Text, Refusal string } `json:"content"`
	Summary     []struct{ Text string }                `json:"summary"`
}

type LoadedTool struct {
	Type  string       `json:"type"`
	Name  string       `json:"name"`
	Tools []LoadedTool `json:"tools"`
}

// SetUsage projects Responses token usage into the SDK response.
func SetUsage(out *model.Response, fields map[string]json.RawMessage, provider, name string) {
	usage := wire.DecodeObject(fields["usage"])
	setTotal := func(key string, target *int64) {
		if count := wire.Counter(usage[key]); count != nil {
			*target = *count
		}
	}
	setTotal("input_tokens", &out.Usage.InputTokens)
	setTotal("output_tokens", &out.Usage.OutputTokens)
	setTotal("total_tokens", &out.Usage.TotalTokens)
	inputDetails := wire.DecodeObject(usage["input_tokens_details"])
	out.Usage.CachedInputTokens = wire.Counter(inputDetails["cached_tokens"])
	out.Usage.CacheWriteTokens = wire.Counter(inputDetails["cache_write_tokens"])
	out.Usage.ReasoningTokens = wire.Counter(wire.DecodeObject(usage["output_tokens_details"])["reasoning_tokens"])
	if count := wire.Counter(usage["input_tokens"]); count != nil && *count >= 0 {
		out.InputTokenCount = &model.TokenCount{Known: true, Tokens: *count, Provider: provider, Model: name, Source: model.TokenSourceReportedUsage, Accuracy: model.TokenAccuracyReported}
	}
}

// StopReason projects the envelope and visible output into the SDK stop reason.
func StopReason(fields map[string]json.RawMessage, provider string, partial, refused, hasCalls bool) (model.StopReason, error) {
	switch status := wire.String(fields["status"]); status {
	case "incomplete":
		if wire.String(wire.DecodeObject(fields["incomplete_details"])["reason"]) == "content_filter" {
			return model.Blocked, nil
		}
		return model.OutputLimit, nil
	case "completed":
		switch {
		case partial:
			return model.OutputLimit, nil
		case refused:
			return model.Refusal, nil
		case hasCalls:
			return model.ToolCalls, nil
		default:
			return model.Complete, nil
		}
	default:
		return "", fmt.Errorf("%s: unexpected response status %q: %s", provider, status, wire.String(wire.DecodeObject(fields["error"])["message"]))
	}
}

// SearchDeclaration uses the developer's description and argument schema.
func SearchDeclaration(d model.ToolDefinition, strict bool) map[string]any {
	return map[string]any{"type": "tool_search", "execution": "client", "description": d.Description(),
		"parameters": conversation.ToolParameters(d.Parameters(), strict)}
}

// SearchCall projects a client retrieval item onto the reserved SDK tool.
func SearchCall(item Item) (model.ToolCall, error) {
	if item.CallID == "" {
		return model.ToolCall{}, fmt.Errorf("client tool_search_call has no call_id")
	}
	args := item.Arguments
	if len(args) > 0 && args[0] == '"' {
		var text string
		if err := json.Unmarshal(args, &text); err != nil {
			return model.ToolCall{}, fmt.Errorf("decode tool_search_call arguments: %w", err)
		}
		args = json.RawMessage(text)
	}
	return model.NewToolCall(model.ToolCallInput{ID: item.CallID, Name: model.ToolSearchName, Arguments: args}), nil
}

// SearchOutput correlates the matched definitions with the original search.
func SearchOutput(callID string, tools []FunctionTool, failed bool) map[string]any {
	status := "completed"
	if failed {
		status = "incomplete"
	}
	return map[string]any{"type": "tool_search_output", "execution": "client", "call_id": callID, "status": status, "tools": tools}
}
