package chatcompletions

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

// Assistant is the part of a generated message that both adapters read.
type Assistant struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// Choice is one generated completion. T is the adapter's projection of the
// assistant message. Error is a routed upstream failure, left to the adapter.
type Choice[T any] struct {
	Index        *int                  `json:"index"`
	Message      wire.ResponseBlock[T] `json:"message"`
	FinishReason string                `json:"finish_reason"`
	Error        json.RawMessage       `json:"error"`
}

// SingleChoice decodes the choices of a response to a one-completion request.
func SingleChoice[T any](providerID string, raw json.RawMessage) (Choice[T], error) {
	var choices []Choice[T]
	if err := json.Unmarshal(raw, &choices); err != nil {
		return Choice[T]{}, fmt.Errorf("%s: decode choices: %w", providerID, err)
	}
	if len(choices) != 1 || choices[0].Index == nil || *choices[0].Index != 0 {
		return Choice[T]{}, fmt.Errorf("%s: expected exactly one choice at index zero", providerID)
	}
	return choices[0], nil
}

// Decoded returns the assistant projection. The native message stays available
// for replay when the projection could not be decoded.
func (c Choice[T]) Decoded(providerID string) (T, error) {
	if err := c.Message.Err; err != nil {
		var none T
		return none, fmt.Errorf("%s: decode assistant message: %w", providerID, err)
	}
	return c.Message.Projection, nil
}

// Response starts the model response for this choice from the envelope's
// diagnostics and usage. Its native stop reason is the choice's finish reason.
func (c Choice[T]) Response(envelope map[string]json.RawMessage, providerID, modelID string) model.Response {
	out := model.Response{Metadata: wire.Metadata(envelope)}
	out.Metadata.StopReason = c.FinishReason
	readUsage(envelope["usage"], providerID, modelID, &out)
	return out
}

// ProjectInto adds the assistant's text and function calls to message. Calls
// read before a failure remain in message.
func (a Assistant) ProjectInto(providerID string, message *model.MessageInput) error {
	if a.Role != "assistant" {
		return fmt.Errorf("%s: unexpected generated role %q", providerID, a.Role)
	}
	if len(a.Content) > 0 && !bytes.Equal(a.Content, []byte("null")) {
		if err := json.Unmarshal(a.Content, &message.Text); err != nil {
			return fmt.Errorf("%s: non-text output is unsupported", providerID)
		}
	}
	for _, call := range a.ToolCalls {
		if call.Type != "function" {
			return fmt.Errorf("%s: unsupported tool call %q", providerID, call.Type)
		}
		message.ToolCalls = append(message.ToolCalls, model.NewToolCall(model.ToolCallInput{ID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments)}))
	}
	return nil
}

// StopReason maps a finish reason. A stop that carries function calls requests them.
func StopReason(providerID, finishReason string, toolCalls int) (model.StopReason, error) {
	switch finishReason {
	case "stop":
		if toolCalls > 0 {
			return model.ToolCalls, nil
		}
		return model.Complete, nil
	case "tool_calls":
		if toolCalls == 0 {
			return "", fmt.Errorf("%s: tool_calls finish reason without calls", providerID)
		}
		return model.ToolCalls, nil
	case "length":
		return model.OutputLimit, nil
	case "content_filter":
		return model.Blocked, nil
	default:
		return "", fmt.Errorf("%s: unexpected finish reason %q", providerID, finishReason)
	}
}
