package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/resource"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// preparedDefinition holds immutable session-owned bindings. Edges preserve the
// source graph's cycles and shared nodes; no source definition pointers are retained.
type preparedDefinition struct {
	clients   *model.ClientSet
	docs      fs.FS
	resources *resource.FS

	policy, ceiling        CapabilityPolicy
	capabilities, selected CapabilityUpdate
	catalogTools           []tool.Tool
	catalogDeferredTools   []tool.Tool
	deferredNames          map[string]bool
	promptCatalog          *skill.Catalog
	catalogSkills          []skill.Definition
	catalogSubagents       []*preparedDefinition
	catalogKey             string
	sourcePath             string
	sourceTarget           string
	hostInputs             []string
	checkpointBinding      json.RawMessage
	name                   string
	description            string
	outputSchema           map[string]any
	parameters             agentctx.AgentParameters
	callbacks              AgentCallbacks
	tools                  *tool.Registry
	dynamicDescriptions    bool
	metaPrompt             func(tool.DescriptionContext) (string, []model.ToolDefinition, error)
	subagents              []*preparedDefinition
	skills                 []skill.Definition
}

// prepareDefinitions validates each reachable definition once. Registering a
// prepared node before traversing its edges allows cycles without creating agents.
func prepareDefinitions(ctx context.Context, root *Agent) (*preparedDefinition, error) {
	return prepareDefinitionsWithPolicy(ctx, root, CapabilityPolicy{})
}

func prepareDefinitionsWithPolicy(ctx context.Context, root *Agent, ceiling CapabilityPolicy) (*preparedDefinition, error) {
	type graphKey struct {
		source  *Agent
		clients *model.ClientSet
	}
	seen := make(map[graphKey]*preparedDefinition)
	var visit func(*Agent, *model.ClientSet) (*preparedDefinition, error)
	visit = func(source *Agent, inherited *model.ClientSet) (*preparedDefinition, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		clients := source.Clients
		if clients == nil {
			clients = inherited
		}
		key := graphKey{source, clients}
		if prepared, ok := seen[key]; ok {
			return prepared, nil
		}
		setup := *source
		setup.Clients = clients
		setup.Policy = source.Policy.clone()
		if err := setup.Policy.validate(); err != nil {
			return nil, err
		}
		children := slices.Clone(setup.Subagents)
		prepared, err := prepareDefinitionWithPolicy(setup, ceiling)
		if err != nil {
			return nil, fmt.Errorf("agent %q: %w", setup.Name, err)
		}
		seen[key] = prepared
		prepared.catalogSubagents = make([]*preparedDefinition, 0, len(children))
		childNames := make([]string, 0, len(children))
		for _, c := range children {
			if c != nil {
				childNames = append(childNames, c.Name)
			}
		}
		selection, err := selectCapabilities(childNames, setup.Capabilities.Subagents, setup.Policy.Subagents, ceiling.Subagents)
		if err != nil {
			return nil, err
		}
		prepared.selected.Subagents = selection
		names := make(map[string]bool, len(children))
		for i, child := range children {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if child == nil {
				return nil, fmt.Errorf("agent %q: subagent %d is nil", setup.Name, i)
			}
			if strings.TrimSpace(child.Name) == "" {
				return nil, fmt.Errorf("agent %q: subagent %d has a blank name", setup.Name, i)
			}
			if strings.TrimSpace(child.Description) == "" {
				return nil, fmt.Errorf("agent %q: subagent %q has a blank description", setup.Name, child.Name)
			}
			if names[child.Name] {
				return nil, fmt.Errorf("agent %q: duplicate subagent %q", setup.Name, child.Name)
			}
			names[child.Name] = true
			next, err := visit(child, clients)
			if err != nil {
				return nil, err
			}
			prepared.catalogSubagents = append(prepared.catalogSubagents, next)
			if selection[child.Name] {
				prepared.subagents = append(prepared.subagents, next)
			}
		}
		return prepared, ctx.Err()
	}
	return visit(root, nil)
}

func prepareDefinition(setup Agent) (*preparedDefinition, error) {
	return prepareDefinitionWithPolicy(setup, CapabilityPolicy{})
}

func prepareDefinitionWithPolicy(setup Agent, ceiling CapabilityPolicy) (*preparedDefinition, error) {
	if err := setup.Callbacks.validate(); err != nil {
		return nil, err
	}
	cfg, err := resolveParameters(setup.Parameters)
	if err != nil {
		return nil, err
	}
	if _, err := skill.NewCatalog(setup.Skills); err != nil {
		return nil, err
	}
	registeredTools, err := tool.NewRegistry(append(slices.Clone(setup.Tools), setup.DeferredTools...))
	if err != nil {
		return nil, err
	}
	deferredNames := make(map[string]bool, len(setup.DeferredTools))
	for _, t := range setup.DeferredTools {
		deferredNames[t.Definition().Name] = true
	}
	toolNames := registeredTools.Names()
	if len(deferredNames) > 0 {
		for _, name := range []string{"search_tools", "load_tools"} {
			if _, exists := registeredTools.Lookup(name); exists {
				return nil, fmt.Errorf("%s is reserved for deferred discovery", name)
			}
			toolNames = append(toolNames, name)
		}
	}
	_, loadSkillOverridden := setup.Capabilities.Tools[skill.LoadSkillName]
	if len(setup.Skills) > 0 || loadSkillOverridden {
		toolNames = append(toolNames, skill.LoadSkillName)
	}
	if len(setup.Subagents) > 0 {
		toolNames = append(toolNames, "spawn_agent")
	}
	if setup.OutputSchema != nil {
		toolNames = append(toolNames, "submit_result")
	}
	selectedTools, err := selectCapabilities(toolNames, setup.Capabilities.Tools, setup.Policy.Tools, ceiling.Tools)
	if err != nil {
		return nil, err
	}
	skillNames := make([]string, 0, len(setup.Skills))
	for _, v := range setup.Skills {
		skillNames = append(skillNames, v.Name)
	}
	selectedSkills, err := selectCapabilities(skillNames, setup.Capabilities.Skills, setup.Policy.Skills, ceiling.Skills)
	if err != nil {
		return nil, err
	}
	snapshotCatalog, _ := skill.NewCatalog(setup.Skills)
	allSkills := snapshotCatalog.Skills()
	setup.Skills = nil
	for _, v := range allSkills {
		if selectedSkills[v.Name] {
			setup.Skills = append(setup.Skills, v)
		}
	}
	if len(setup.Skills) == 0 {
		if _, registered := registeredTools.Lookup(skill.LoadSkillName); !registered && selectedTools[skill.LoadSkillName] {
			selectedTools[skill.LoadSkillName] = false
		}
	}
	catalog, err := skill.NewCatalog(setup.Skills)
	if err != nil {
		return nil, err
	}
	hasScripts := slices.ContainsFunc(setup.Skills, func(s skill.Definition) bool { return len(s.Scripts) > 0 })
	var tools []tool.Tool
	var allTools []tool.Tool
	for _, name := range registeredTools.Names() {
		t, _ := registeredTools.Lookup(name)
		if !deferredNames[name] {
			allTools = append(allTools, t)
		}
		switch tool.Implementation(t).(type) {
		case skill.Dispatcher, *skill.Dispatcher:
			if !hasScripts {
				selectedTools[name] = false
				continue
			}
			t = skill.Dispatcher{Catalog: catalog}
		}
		if selectedTools[name] {
			tools = append(tools, t)
		}
	}
	if setup.OutputSchema != nil {
		if !selectedTools["submit_result"] {
			return nil, fmt.Errorf("submit_result is required for output schema")
		}
		submission, err := resultSubmissionTool(setup.OutputSchema)
		if err != nil {
			return nil, err
		}
		tools = append(tools, submission)
	}
	if len(setup.Skills) > 0 && selectedTools[skill.LoadSkillName] {
		tools = append(tools, catalog.LoadTool())
	}
	for _, name := range []string{"search_tools", "load_tools"} {
		if len(deferredNames) > 0 && selectedTools[name] {
			accessible := false
			for n := range deferredNames {
				accessible = accessible || selectedTools[n]
			}
			if accessible {
				tools = append(tools, discoveryTool{kind: name, agent: setup.discoveryAgent})
			}
		}
	}
	registry, err := tool.NewRegistry(tools)
	if err != nil {
		return nil, err
	}
	var outputSchema map[string]any
	if setup.OutputSchema != nil {
		t, _ := registry.Lookup(submitResultName)
		outputSchema = t.Definition().Parameters
	}
	if len(setup.Subagents) > 0 {
		if _, exists := registry.Lookup("spawn_agent"); exists {
			return nil, fmt.Errorf("spawn_agent is reserved when subagents are available")
		}
	}
	dynamicDescriptions := registry.HasDynamicDescriptions()
	var staticPrompt string
	if !dynamicDescriptions {
		definitions, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: context.Background()})
		if err != nil {
			return nil, err
		}
		staticPrompt, err = renderCapabilities(definitions, catalog)
		if err != nil {
			return nil, err
		}
	}
	metaPrompt := func(ctx tool.DescriptionContext) (string, []model.ToolDefinition, error) {
		definitions, err := registry.ResolveDefinitions(ctx)
		if err != nil {
			return "", nil, err
		}
		prompt := staticPrompt
		if dynamicDescriptions {
			prompt, err = renderCapabilities(definitions, catalog)
		}
		if outputSchema != nil {
			prompt += "\n<result-submission>\nText is commentary. To finish, call submit_result alone with the final result object. Do not combine it with other tool calls. Submission proposes completion; further work or feedback may require a fresh submission.\n</result-submission>"
		}
		return prompt, definitions, err
	}
	if len(setup.CheckpointBinding) > 0 && !json.Valid(setup.CheckpointBinding) {
		return nil, fmt.Errorf("invalid checkpoint binding")
	}
	return &preparedDefinition{
		checkpointBinding: slices.Clone(setup.CheckpointBinding),
		clients:           setup.Clients, docs: setup.Docs,
		policy: setup.Policy.clone(), ceiling: ceiling, capabilities: setup.Capabilities.clone(), selected: CapabilityUpdate{Tools: selectedTools, Skills: selectedSkills}, catalogTools: allTools, catalogSkills: allSkills,
		catalogKey: setup.CatalogKey,
		sourcePath: setup.SourcePath, sourceTarget: setup.SourceTarget, hostInputs: slices.Clone(setup.HostInputs),
		catalogDeferredTools: snapshotToolList(registeredTools, deferredNames), deferredNames: deferredNames, promptCatalog: catalog,
		skills:              slices.Clone(setup.Skills),
		name:                setup.Name,
		description:         setup.Description,
		outputSchema:        outputSchema,
		parameters:          cfg,
		callbacks:           setup.Callbacks.clone(),
		tools:               registry,
		metaPrompt:          metaPrompt,
		dynamicDescriptions: dynamicDescriptions,
	}, nil
}

func resolveParameters(parameters agentctx.AgentParameters) (agentctx.AgentParameters, error) {
	cfg := parameters
	if cfg.SubagentLifetime < work.SessionLifetime || cfg.SubagentLifetime > work.TaskLifetime {
		return cfg, fmt.Errorf("invalid subagent lifetime")
	}
	if cfg.Model == nil {
		return cfg, fmt.Errorf("model is required")
	}
	if cfg.Images {
		if capable, ok := cfg.Model.(model.ImageInput); ok && len(capable.ImageInputFormats()) == 0 {
			return cfg, fmt.Errorf("model adapter does not support image input")
		}
	}
	if cfg.MaxModelCalls == 0 {
		cfg.MaxModelCalls = 32
	}
	if cfg.MaxConcurrentTools == 0 {
		cfg.MaxConcurrentTools = 4
	}
	if cfg.ModelTimeout == 0 {
		cfg.ModelTimeout = 120 * time.Second
	}
	if cfg.ToolTimeout == 0 {
		cfg.ToolTimeout = 60 * time.Second
	}
	if cfg.MaxModelCalls < 1 || cfg.MaxConcurrentTools < 1 || cfg.ModelTimeout < 0 || cfg.ToolTimeout < 0 {
		return cfg, fmt.Errorf("limits and timeouts must be positive")
	}
	return cfg, nil
}
