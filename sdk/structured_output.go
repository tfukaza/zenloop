package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

func resultSubmissionTool(schema map[string]any) (tool.Tool, error) {
	schemaJSON, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("output schema: %w", err)
	}
	const guidance = "Propose the final result and finish the task if completion is allowed. Call this tool alone, after completing other work. Arguments must match the result schema."
	description := guidance + "\nExpected result schema:\n" + string(schemaJSON)
	return resultSubmissionToolDefinition{schema: schema, description: description, guidance: guidance}, nil
}

func hasSubmission(calls model.List[model.ToolCall]) bool {
	for _, call := range calls.All() {
		if call.Name() == resultSubmissionToolDefinitionName {
			return true
		}
	}
	return false
}

// submitResult records complete tool pairs before returning a valid proposal.
// It does not publish the answer or bypass the task's completion checks.
func (a *Session) submitResult(ctx context.Context, calls model.List[model.ToolCall], definition *preparedDefinition, taskID string, result *TaskResult, emit func(diagnosticEvent)) (*TaskResult, error) {
	executor := toolExecutor{agent: a, definition: definition, registry: definition.tools, limit: 1, timeout: definition.parameters.ToolTimeout, taskID: taskID, emit: emit}
	var results []model.ToolResult
	if calls.Len() != 1 {
		results = rejectSubmissionBatch(calls, emit)
		result.ToolCalls += calls.Len()
	} else {
		var count int
		results, count = executor.execute(ctx, calls)
		result.ToolCalls += count
	}
	if err := a.appendMessage(model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: results})); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if calls.Len() != 1 || results[0].HasError() {
		return nil, nil
	}
	var output bytes.Buffer
	if err := json.Compact(&output, []byte(calls.At(0).Arguments().String())); err != nil {
		return nil, fmt.Errorf("%s: %w", resultSubmissionToolDefinitionName, err)
	}
	candidate := *result
	candidate.Output = output.Bytes()
	candidate.Text = output.String()
	candidate.StopReason = model.Complete
	return &candidate, nil
}

func rejectSubmissionBatch(calls model.List[model.ToolCall], emit func(diagnosticEvent)) []model.ToolResult {
	err := fmt.Errorf("%s must be the only tool call in a response; retry the operations separately", resultSubmissionToolDefinitionName)
	results := make([]model.ToolResult, calls.Len())
	for i, call := range calls.All() {
		started := time.Now()
		emit(diagnosticEvent{Kind: tracing.EventToolStart, CallID: call.ID(), ToolName: call.Name()})
		results[i] = model.NewToolResult(model.ToolResultInput{CallID: call.ID(), Name: call.Name(), Error: &model.ToolError{Message: err.Error()}})
		emit(diagnosticEvent{Kind: tracing.EventToolEnd, CallID: call.ID(), ToolName: call.Name(), Duration: time.Since(started), Err: err})
	}
	return results
}

const (
	resultSubmissionToolDefinitionName        = "submit_result"
	resultSubmissionToolDefinitionDescription = "Receive a structured completion proposal."
)

type resultSubmissionToolDefinition struct {
	schema                map[string]any
	description, guidance string
}

func (t resultSubmissionToolDefinition) Run(tool.Context, json.RawMessage) (tool.TextResult, error) {
	return tool.TextResult{Text: "Result proposal received. Completion remains subject to task checks."}, nil
}

func (t resultSubmissionToolDefinition) ConfigureDefinition(d *tool.Definition) {
	d.Parameters = t.schema
	d.Description = t.guidance
}

func (t resultSubmissionToolDefinition) Describe(tool.DescriptionContext) (string, error) {
	return t.description, nil
}
