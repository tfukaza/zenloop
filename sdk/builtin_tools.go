package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/subagents"
	"github.com/tfukaza/zenloop/sdk/internal/tools"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .

// builtinConditions are the definition properties that decide which SDK tools
// exist. prepareDefinition evaluates them over the registered capabilities to
// offer tool names for selection, then over the selected ones to bind tools.
type builtinConditions struct {
	outputSchema  bool
	skills        bool
	deferredTools bool
	subagents     bool
}

// boundBuiltinConditions describes the selected capabilities that SDK tools are
// bound for. Subagents are absent because turnDefinition binds spawn_agent per turn.
func boundBuiltinConditions(outputSchema map[string]any, skills []skill.Definition, deferredNames, selectedTools map[string]bool) builtinConditions {
	bound := builtinConditions{outputSchema: outputSchema != nil, skills: len(skills) > 0}
	for name := range deferredNames {
		bound.deferredTools = bound.deferredTools || selectedTools[name]
	}
	return bound
}

type builtinSources struct {
	outputSchema   map[string]any
	skills         *skill.Catalog
	discoveryAgent *Session
}

// builtinTool is a tool the SDK supplies itself. A nil bind marks a tool that
// turnDefinition binds to the running agent as a registered tool.
type builtinTool struct {
	name    string
	present func(builtinConditions) bool
	bind    func(builtinSources) (tool.Tool, error)
}

// builtinTools is the single list of SDK-supplied tools and the rule for each
// one's presence. prepareDefinition offers and binds a tool while its rule holds;
// rootDefinition strips it from recipe snapshots under the same rule. Bound tools
// follow the registered tools in this order.
var builtinTools = []builtinTool{
	{
		name:    resultSubmissionToolDefinitionName,
		present: func(c builtinConditions) bool { return c.outputSchema },
		bind:    func(s builtinSources) (tool.Tool, error) { return resultSubmissionTool(s.outputSchema) },
	},
	{
		name:    skill.LoadSkillName,
		present: func(c builtinConditions) bool { return c.skills },
		bind:    func(s builtinSources) (tool.Tool, error) { return s.skills.LoadTool(), nil },
	},
	{
		name:    tools.SearchName,
		present: func(c builtinConditions) bool { return c.deferredTools },
		bind: func(s builtinSources) (tool.Tool, error) {
			return discoveryTool{kind: tools.SearchName, agent: s.discoveryAgent}, nil
		},
	},
	{
		name:    tools.LoadName,
		present: func(c builtinConditions) bool { return c.deferredTools },
		bind: func(s builtinSources) (tool.Tool, error) {
			return discoveryTool{kind: tools.LoadName, agent: s.discoveryAgent}, nil
		},
	},
	{
		name:    subagents.SpawnName,
		present: func(c builtinConditions) bool { return c.subagents },
	},
}

func (c builtinConditions) supplies(name string) bool {
	for _, builtin := range builtinTools {
		if builtin.name == name {
			return builtin.present(c)
		}
	}
	return false
}

// AgentTool binds a trusted tool to the invoking runtime agent before a turn.
// BindAgent must return an independent binding without mutating the shared recipe.
// The SDK retains the registered schema and execution policy. Such tools can use
// Session.Submit but must not wait for operations queued on their own active agent.
type AgentTool interface {
	tool.Tool
	BindAgent(*Session) tool.Tool
}

func findAgentTool(t tool.Tool) (AgentTool, bool) {
	t = tool.Implementation(t)
	binder, ok := t.(AgentTool)
	return binder, ok
}

func (a *Session) bindAgentTools(recipe *Agent) (bool, error) {
	changed := false
	for _, slot := range recipe.toolSlots() {
		original := *slot
		binder, ok := findAgentTool(original)
		if !ok {
			continue
		}
		bound, err := tool.Rebind(original, binder.BindAgent(a))
		if err != nil {
			return false, err
		}
		*slot = bound
		changed = true
	}
	return changed, nil
}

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
func (a *Session) submitResult(ctx context.Context, calls model.List[model.ToolCall], definition *preparedDefinition, taskID string, result *SessionResult, emit func(diagnosticEvent)) (*SessionResult, error) {
	defer a.beginActivity(AgentActivityCallingTools)()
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
