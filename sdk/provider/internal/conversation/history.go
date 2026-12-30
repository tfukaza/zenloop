// Package conversation holds the vendor-neutral rules that adapters share for
// a selected model and its requests: token limits, portable history, tool
// declarations, and image content.
package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/tfukaza/zenloop/sdk/model"
)

// PortableHistory builds request-only correlation and projects foreign assistant
// messages into portable content. Native replay and public IDs remain unchanged;
// ProviderID holds transport correlation in the returned calls and results.
func PortableHistory(messages model.List[model.Message], compatible func(model.Replay) bool) ([]model.Message, error) {
	project, hasForeign := false, false
	for _, msg := range messages.All() {
		project = project || msg.Role() == model.Developer
		if msg.Role() == model.Assistant && !compatible(msg.Replay()) {
			project, hasForeign = true, true
		}
		for _, call := range msg.ToolCalls().All() {
			project = project || call.ProviderID() != ""
		}
		for _, result := range msg.ToolResults().All() {
			project = project || result.ProviderID() != ""
		}
	}
	if !project {
		out := make([]model.Message, messages.Len())
		for i, msg := range messages.All() {
			out[i] = msg
		}
		return out, nil
	}
	var used map[string]bool
	if hasForeign {
		used = make(map[string]bool)
		for _, msg := range messages.All() {
			if msg.Role() == model.Assistant && compatible(msg.Replay()) {
				for _, call := range msg.ToolCalls().All() {
					used[CallID(call)] = true
				}
			}
		}
	}
	type pendingCall struct{ id, name string }
	var pending map[string]pendingCall
	out := make([]model.Message, messages.Len())
	for i, msg := range messages.All() {
		out[i] = msg
		switch msg.Role() {
		case model.Assistant:
			if len(pending) != 0 {
				return nil, fmt.Errorf("history conversion: unanswered tool call")
			}
			foreign := !compatible(msg.Replay())
			var calls []model.ToolCall
			if foreign {
				msg = msg.WithReplay(model.Replay{}).WithoutReasoning()
				calls = make([]model.ToolCall, msg.ToolCalls().Len())
			}
			if pending == nil && msg.ToolCalls().Len() > 0 {
				pending = make(map[string]pendingCall, msg.ToolCalls().Len())
			}
			for j, call := range msg.ToolCalls().All() {
				if call.ID() == "" || call.Name() == "" {
					return nil, fmt.Errorf("history conversion: invalid tool call")
				}
				if _, exists := pending[call.ID()]; exists {
					return nil, fmt.Errorf("history conversion: duplicate tool call %q", call.ID())
				}
				id := CallID(call)
				if foreign {
					args := bytes.TrimSpace([]byte(call.Arguments().String()))
					if len(args) == 0 || args[0] != '{' || !json.Valid(args) {
						return nil, fmt.Errorf("history conversion: invalid tool call")
					}
					base := fmt.Sprintf("zl_%d_%d", i, j)
					id = base
					for suffix := 1; used[id]; suffix++ {
						id = fmt.Sprintf("%s_%d", base, suffix)
					}
					used[id] = true
					calls[j] = call.WithIdentity(call.ID(), id)
				}
				pending[call.ID()] = pendingCall{id: id, name: call.Name()}
			}
			if foreign {
				msg = msg.WithToolCalls(calls)
			}
			out[i] = msg
		case model.Tool:
			results := make([]model.ToolResult, msg.ToolResults().Len())
			for j, result := range msg.ToolResults().All() {
				call, ok := pending[result.CallID()]
				if !ok || result.Name() != "" && result.Name() != call.name {
					return nil, fmt.Errorf("history conversion: unmatched tool result %q", result.CallID())
				}
				delete(pending, result.CallID())
				results[j] = result.WithCorrelation(call.id, call.name)
			}
			out[i] = msg.WithToolResults(results)
		case model.User, model.Developer:
			if len(pending) != 0 {
				return nil, fmt.Errorf("history conversion: unanswered tool call")
			}
		}
	}
	if len(pending) != 0 {
		return nil, fmt.Errorf("history conversion: unanswered tool call")
	}
	return out, nil
}

// CallID returns provider correlation, or the raw ID before SDK normalization.
func CallID(call model.ToolCall) string {
	if call.ProviderID() != "" {
		return call.ProviderID()
	}
	return call.ID()
}

// ResultID returns request-only correlation without changing public envelopes.
func ResultID(result model.ToolResult) string {
	if result.ProviderID() != "" {
		return result.ProviderID()
	}
	return result.CallID()
}

// ResetHistory discards native replay and readable reasoning at an explicit
// prefix reset. Provider adapters serialize the remaining portable conversation.
func ResetHistory(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := slices.Clone(messages)
	for i, message := range out {
		calls := make([]model.ToolCall, message.ToolCalls().Len())
		for j, call := range message.ToolCalls().All() {
			calls[j] = call.WithIdentity(call.ID(), "")
		}
		results := make([]model.ToolResult, message.ToolResults().Len())
		for j, result := range message.ToolResults().All() {
			results[j] = result.WithCorrelation("", result.Name())
		}
		out[i] = message.WithReplay(model.Replay{}).WithoutReasoning().WithToolCalls(calls).WithToolResults(results)
	}
	return out, nil
}
