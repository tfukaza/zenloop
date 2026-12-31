package yaml

import (
	"reflect"
	"testing"
	"time"

	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/workflow"
)

const fullAgentDocument = `version: 1
kind: Agent
name: reviewer
description: Reviews code
images: true
resume_on_child_reply: false
policy:
  tools: {allow: [read], deny: [bash]}
  skills: {allow: [review], deny: [deploy]}
  subagents: {allow: [helper], deny: [admin]}
capabilities:
  tools: {bash: false}
  skills: {review: true}
  subagents: {helper: true}
output_schema: {type: object}
run_end: delete
model:
  discovery: provider
  reasoning_effort: high
  effort: medium
  thinking_level: low
  options: {seed: 7}
  client: openai
  id: primary
  max_output_tokens: 2048
  input_context_window_tokens: 100000
system_prompt: Review carefully.
system_prompt_sections: [identity]
tool_namespaces:
  - name: catalog
    description: Search the catalog
    tools: [search]
mcp_servers: [{name: issue_tracker, exposure: direct, allowed_tools: [find]}]
deferred_tools: [{name: search, mode: suggested}, {name: glob, mode: hidden}]
tools: [read]
skills: [review]
subagents: [helper]
limits:
  max_model_calls: 8
  max_concurrent_tools: 2
  model_timeout: 90s
  tool_timeout: 30s
execution:
  bash: {mode: model-choice, lifetime: run, timeout: 15m}
subagent_lifetime: run
compaction:
  images: true
  enabled: true
  input_window_tokens: 64000
  target_tokens: 32000
  keep_recent_messages: 4
  summary_tokens: 2000
  max_summary_calls: 3
  summary_input_window_tokens: 48000
  timeout: 45s
  prompt: Summarize.
  model:
    discovery: client
    reasoning_effort: minimal
    effort: low
    thinking_level: high
    options: {seed: 9}
    client: anthropic
    id: summarizer
    max_output_tokens: 1024
    input_context_window_tokens: 50000
`

const fullTeamDocument = `version: 1
kind: Team
name: review
description: Review team
lead: lead
roles:
  - name: lead
    agent: agent:reviewer
    instruction: Summarize the review.
`

const fullWorkflowDocument = `version: 1
kind: Workflow
name: build
description: Build flow
inputs:
  patch:
  mode: fast
steps:
  - name: implement
    invoke:
      definition: agent:implementer
      instruction: Implement the change.
      inputs: {patch: inputs.patch}
      reuse: author
  - name: checks
    sequence:
      - name: lint
        invoke: {definition: agent:linter}
  - name: reviews
    parallel:
      - name: tests
        invoke: {definition: agent:tester}
  - name: gate
    if:
      condition:
        all:
          - {value: steps.implement.text, equals: done}
          - any:
              - {value: inputs.mode, equals: fast}
      then:
        - name: ship
          invoke: {definition: agent:shipper}
      else:
        - name: hold
          invoke: {definition: agent:holder}
  - name: polish
    repeat:
      limit: 2
      until: {value: steps.fix.text, equals: clean}
      steps:
        - name: fix
          invoke: {definition: agent:fixer}
output:
  report: steps.implement.text
`

// TestDefinitionSchemaKeys pins every key a definition file may use. The SDK
// declares the keys as struct tags and has no decoder of its own to test them.
func TestDefinitionSchemaKeys(t *testing.T) {
	invoke := func(definition string) *workflow.Invoke { return &workflow.Invoke{Definition: definition} }
	wantAgent := agentrecipe.AgentConfigUpdate{
		Images:             new(true),
		ResumeOnChildReply: new(false),
		Policy: &capability.Policy{
			Tools:     capability.Rules{Allow: &[]string{"read"}, Deny: []string{"bash"}},
			Skills:    capability.Rules{Allow: &[]string{"review"}, Deny: []string{"deploy"}},
			Subagents: capability.Rules{Allow: &[]string{"helper"}, Deny: []string{"admin"}},
		},
		Capabilities: capability.Update{
			Tools:     map[string]bool{"bash": false},
			Skills:    map[string]bool{"review": true},
			Subagents: map[string]bool{"helper": true},
		},
		OutputSchema: &map[string]any{"type": "object"},
		RunEnd:       new(agentctx.RunEndDelete),
		Name:         new("reviewer"),
		Description:  new("Reviews code"),
		Model: agentrecipe.ModelOverrides{
			Discovery: new(model.ToolDiscoveryProvider), ReasoningEffort: new("high"), Effort: new("medium"), ThinkingLevel: new("low"),
			Options: map[string]any{"seed": 7}, Client: new("openai"), ID: new("primary"),
			MaxOutputTokens: new(2048), InputContextWindowTokens: new(int64(100000)),
		},
		SystemPrompt:         new("Review carefully."),
		SystemPromptSections: &[]string{"identity"},
		ToolNamespaces:       &[]model.ToolNamespace{{Name: "catalog", Description: "Search the catalog", Tools: []string{"search"}}},
		MCPServers:           &[]agentrecipe.MCPServer{{Name: "issue_tracker", Exposure: "direct", AllowedTools: new([]string{"find"})}},
		DeferredTools:        &[]agentrecipe.DeferredTool{{Name: "search", Mode: "suggested"}, {Name: "glob", Mode: "hidden"}},
		Tools:                &[]string{"read"},
		Skills:               &[]string{"review"},
		Subagents:            &[]string{"helper"},
		Limits: agentrecipe.LimitsOverrides{
			MaxModelCalls: new(8), MaxConcurrentTools: new(2),
			ModelTimeout: new(90 * time.Second), ToolTimeout: new(30 * time.Second),
		},
		Execution: map[string]agentrecipe.ExecutionOverrides{
			"bash": {Mode: new("model-choice"), Lifetime: new("run"), Timeout: new(15 * time.Minute)},
		},
		SubagentLifetime: new("run"),
		Compaction: agentrecipe.CompactionOverrides{
			Images: new(true), Enabled: new(true), InputWindowTokens: new(int64(64000)), TargetTokens: new(int64(32000)),
			KeepRecentMessages: new(4), SummaryTokens: new(int64(2000)), MaxSummaryCalls: new(3),
			SummaryInputWindowTokens: new(int64(48000)), Timeout: new(45 * time.Second), Prompt: new("Summarize."),
			Model: agentrecipe.ModelOverrides{
				Discovery: new(model.ToolDiscoveryClient), ReasoningEffort: new("minimal"), Effort: new("low"), ThinkingLevel: new("high"),
				Options: map[string]any{"seed": 9}, Client: new("anthropic"), ID: new("summarizer"),
				MaxOutputTokens: new(1024), InputContextWindowTokens: new(int64(50000)),
			},
		},
	}
	wantTeam := workflow.Team{
		Name: "review", Description: "Review team", Lead: "lead",
		Roles: []workflow.TeamRole{{Name: "lead", Agent: "agent:reviewer", Instruction: "Summarize the review."}},
	}
	wantWorkflow := workflow.Workflow{
		Name: "build", Description: "Build flow",
		Inputs: map[string]any{"patch": nil, "mode": "fast"},
		Steps: []workflow.Step{
			{Name: "implement", Invoke: &workflow.Invoke{
				Definition: "agent:implementer", Instruction: "Implement the change.",
				Inputs: map[string]string{"patch": "inputs.patch"}, Reuse: "author",
			}},
			{Name: "checks", Sequence: []workflow.Step{{Name: "lint", Invoke: invoke("agent:linter")}}},
			{Name: "reviews", Parallel: []workflow.Step{{Name: "tests", Invoke: invoke("agent:tester")}}},
			{Name: "gate", If: &workflow.If{
				Condition: workflow.Condition{All: []workflow.Condition{
					{Value: "steps.implement.text", Equals: "done"},
					{Any: []workflow.Condition{{Value: "inputs.mode", Equals: "fast"}}},
				}},
				Then: []workflow.Step{{Name: "ship", Invoke: invoke("agent:shipper")}},
				Else: []workflow.Step{{Name: "hold", Invoke: invoke("agent:holder")}},
			}},
			{Name: "polish", Repeat: &workflow.Repeat{
				Limit: 2,
				Steps: []workflow.Step{{Name: "fix", Invoke: invoke("agent:fixer")}},
				Until: workflow.Condition{Value: "steps.fix.text", Equals: "clean"},
			}},
		},
		Output: map[string]string{"report": "steps.implement.text"},
	}
	requireEveryFieldSet(t, wantAgent, wantTeam, wantWorkflow)

	parse := func(text string) *definitionFile {
		t.Helper()
		file, err := parseDefinition(text, ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	if got := *parse(fullAgentDocument).agent; !reflect.DeepEqual(got, wantAgent) {
		t.Errorf("agent = %#v", got)
	}
	if got := *parse(fullTeamDocument).team; !reflect.DeepEqual(got, wantTeam) {
		t.Errorf("team = %#v", got)
	}
	if got := *parse(fullWorkflowDocument).flow; !reflect.DeepEqual(got, wantWorkflow) {
		t.Errorf("workflow = %#v", got)
	}
}

// requireEveryFieldSet fails for each field that is zero in every instance of
// its struct type reachable from values. A field added to the schema therefore
// fails until an expected value sets it. Fields tagged yaml:"-" are exempt.
func requireEveryFieldSet(t *testing.T, values ...any) {
	t.Helper()
	set := map[reflect.Type][]bool{}
	var visit func(reflect.Value)
	visit = func(value reflect.Value) {
		switch value.Kind() {
		case reflect.Pointer, reflect.Interface:
			if !value.IsNil() {
				visit(value.Elem())
			}
		case reflect.Slice, reflect.Array:
			for i := range value.Len() {
				visit(value.Index(i))
			}
		case reflect.Map:
			for entries := value.MapRange(); entries.Next(); {
				visit(entries.Value())
			}
		case reflect.Struct:
			typ := value.Type()
			if set[typ] == nil {
				set[typ] = make([]bool, typ.NumField())
			}
			for i := range typ.NumField() {
				if !value.Field(i).IsZero() {
					set[typ][i] = true
				}
				visit(value.Field(i))
			}
		}
	}
	for _, value := range values {
		visit(reflect.ValueOf(value))
	}
	for typ, fields := range set {
		for i, seen := range fields {
			if field := typ.Field(i); !seen && field.Tag.Get("yaml") != "-" {
				t.Errorf("no expected value sets %s.%s", typ, field.Name)
			}
		}
	}
}
