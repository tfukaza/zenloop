package sdk

import (
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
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
		name:    searchToolsName,
		present: func(c builtinConditions) bool { return c.deferredTools },
		bind: func(s builtinSources) (tool.Tool, error) {
			return discoveryTool{kind: searchToolsName, agent: s.discoveryAgent}, nil
		},
	},
	{
		name:    loadToolsName,
		present: func(c builtinConditions) bool { return c.deferredTools },
		bind: func(s builtinSources) (tool.Tool, error) {
			return discoveryTool{kind: loadToolsName, agent: s.discoveryAgent}, nil
		},
	},
	{
		name:    spawnAgentToolName,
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
