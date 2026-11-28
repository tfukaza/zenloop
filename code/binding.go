package code

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// graphBinder constructs selected file recipes once, preserving shared edges and cycles.
// Only bindRoot receives the host's root model override.
type graphBinder struct {
	modelRunDocument Config
	config           Bindings
	agents           map[string]fileAgent
	skills           map[string]skill.Definition
	selected         map[string]*sdk.Agent
}

func newGraphBinder(cfg Bindings, document Config, agents map[string]fileAgent, skills map[string]skill.Definition) *graphBinder {
	return &graphBinder{config: cfg, modelRunDocument: document, agents: agents, skills: skills, selected: make(map[string]*sdk.Agent)}
}

func (b *graphBinder) bindRoot(ctx context.Context, settings AgentConfig) (*sdk.Agent, error) {
	root, err := b.bindDefinition(ctx, fileAgent{path: "root", root: true, settings: settings}, b.config.Model)
	if err != nil {
		return nil, err
	}
	root.Subagents, err = b.bindSubagents(ctx, slices.Sorted(maps.Keys(b.agents)))
	return root, err
}

func (b *graphBinder) bindSubagents(ctx context.Context, names []string) ([]*sdk.Agent, error) {
	var children []*sdk.Agent
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		child, err := b.bindNamed(ctx, name)
		if err != nil {
			return nil, err
		}
		children = append(children, child)
	}
	return children, nil
}

func (b *graphBinder) bindNamed(ctx context.Context, name string) (*sdk.Agent, error) {
	if child, ok := b.selected[name]; ok {
		return child, nil
	}
	entry, ok := b.agents[name]
	if !ok {
		return nil, fmt.Errorf("unknown file subagent %q", name)
	}
	child, err := b.bindDefinition(ctx, entry, nil)
	if err != nil {
		return nil, err
	}
	child.CatalogKey, err = catalogKey(entry.settings)
	if err != nil {
		return nil, err
	}
	b.selected[name] = child
	child.Subagents, err = b.bindSubagents(ctx, slices.Sorted(maps.Keys(b.agents)))
	return child, err
}

func (b *graphBinder) bindDefinition(ctx context.Context, entry fileAgent, client model.Model) (*sdk.Agent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	settings := entry.settings
	if err := validateReferences(settings, b.agents, b.skills); err != nil {
		return nil, fmt.Errorf("%s: %w", entry.path, err)
	}
	if client == nil {
		if strings.TrimSpace(settings.Model.ID) == "" {
			return nil, fmt.Errorf("%s: model.id is required for agent %q", entry.path, settings.Name)
		}
		var err error
		if b.config.ResolveModel != nil {
			client, err = b.config.ResolveModel(ctx, settings.Model)
		} else {
			client, err = SelectModel(ctx, settings.Model, b.config.Clients)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: model for agent %q: %w", entry.path, settings.Name, err)
		}
		if client == nil {
			return nil, fmt.Errorf("%s: resolve model callback returned nil for agent %q", entry.path, settings.Name)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sourcePath := b.modelRunDocument.AgentSources[settings.Name]
	if entry.root {
		sourcePath = b.modelRunDocument.RootSource
	}
	definition := &sdk.Agent{
		SourcePath:   sourcePath,
		SourceTarget: b.modelRunDocument.SourceTargets[sourcePath],
		HostInputs:   slices.Clone(b.modelRunDocument.HostInputs),
		Clients:      b.config.Clients,
		Docs:         b.config.Docs,
		OutputSchema: settings.OutputSchema,
		Policy:       settings.Policy, Capabilities: settings.Capabilities,
		Name:        settings.Name,
		Description: settings.Description,
		Parameters: agentctx.AgentParameters{
			Images: settings.Images, Model: client, SystemPrompt: settings.SystemPrompt,
			MaxModelCalls: settings.Limits.MaxModelCalls, MaxConcurrentTools: settings.Limits.MaxConcurrentTools,
			ModelTimeout: settings.Limits.ModelTimeout, ToolTimeout: settings.Limits.ToolTimeout,
			SubagentLifetime: ParseLifetime(settings.SubagentLifetime),
			DeleteOnTaskEnd:  settings.DeleteOnTaskEnd,
		},
	}
	manage, err := BindCompaction(ctx, b.config, settings.Compaction, settings.Model.InputContextWindowTokens)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", entry.path, err)
	}
	definition.Callbacks.ManageContext = manage
	if settings.Images && !settings.toolsExplicit && !slices.Contains(settings.Tools, "view_image") {
		settings.Tools = append(slices.Clone(settings.Tools), "view_image")
	}
	toolNames := ToolNames()
	for _, t := range b.config.Tools {
		if !slices.Contains(toolNames, t.Definition().Name) {
			toolNames = append(toolNames, t.Definition().Name)
		}
	}
	for _, name := range append(slices.Clone(settings.Tools), settings.DeferredTools...) {
		if isDiscoveryTool(name) {
			continue
		}
		if _, err := BuildTool(name, b.config); err != nil {
			return nil, err
		}
	}
	if definition.Capabilities.Tools == nil {
		definition.Capabilities.Tools = make(map[string]bool)
	}
	for _, name := range settings.Tools {
		if isDiscoveryTool(name) {
			if _, set := definition.Capabilities.Tools[name]; !set {
				definition.Capabilities.Tools[name] = capabilityAllowed(name, settings.Policy.Tools, b.config.sessionPolicy.Tools)
			}
		}
	}
	_, imageExplicit := settings.Capabilities.Tools["view_image"]
	for _, name := range toolNames {
		if name == "execute_code" && b.config.Sandbox == nil && !slices.ContainsFunc(b.config.Tools, func(t tool.Tool) bool { return t.Definition().Name == name }) && !slices.Contains(settings.Tools, name) && !slices.Contains(settings.DeferredTools, name) {
			continue
		}
		if _, set := definition.Capabilities.Tools[name]; !set {
			definition.Capabilities.Tools[name] = (slices.Contains(settings.Tools, name) || slices.Contains(settings.DeferredTools, name)) && capabilityAllowed(name, settings.Policy.Tools, b.config.sessionPolicy.Tools)
		}
		selected, err := BuildTool(name, b.config)
		if err != nil {
			return nil, fmt.Errorf("%s: tool %q: %w", entry.path, name, err)
		}
		if name == "view_image" && !settings.toolsExplicit && !imageExplicit {
			selected = defaultViewImage{selected}
		}
		if policy, ok := settings.Execution[name]; ok {
			selected, err = tool.WithExecution(selected, tool.ExecutionOptions{Mode: executionModes[policy.Mode], Lifetime: ParseLifetime(policy.Lifetime), Timeout: policy.Timeout})
			if err != nil {
				return nil, fmt.Errorf("%s: tool %q: %w", entry.path, name, err)
			}
		}
		if slices.Contains(settings.DeferredTools, name) {
			definition.DeferredTools = append(definition.DeferredTools, selected)
		} else {
			definition.Tools = append(definition.Tools, selected)
		}
	}
	if err := b.bindModelRunTools(definition, entry); err != nil {
		return nil, err
	}
	skillNames := slices.Sorted(maps.Keys(b.skills))
	selections, err := selectSkills(settings.Skills, settings.Capabilities.Skills)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", entry.path, err)
	}
	for name := range selections {
		if _, known := b.skills[name]; !known {
			return nil, fmt.Errorf("%s: unknown skill %q", entry.path, name)
		}
	}
	for _, name := range skillNames {
		allowed := capabilityAllowed(name, settings.Policy.Skills, b.config.sessionPolicy.Skills)
		if !allowed && settings.Capabilities.Skills[name] {
			return nil, fmt.Errorf("%s: skill %q is forbidden", entry.path, name)
		}
		selections[name] = selections[name] && allowed
		definition.Skills = append(definition.Skills, b.skills[name])
	}
	definition.Capabilities.Skills = selections
	if definition.Capabilities.Subagents == nil {
		definition.Capabilities.Subagents = make(map[string]bool)
	}
	for name := range b.agents {
		if _, set := definition.Capabilities.Subagents[name]; !set {
			definition.Capabilities.Subagents[name] = slices.Contains(settings.Subagents, name) && capabilityAllowed(name, settings.Policy.Subagents, b.config.sessionPolicy.Subagents)
		}
	}
	return definition, nil
}

func ParseLifetime(value string) work.Lifetime {
	if value == "task" {
		return work.TaskLifetime
	}
	return work.SessionLifetime
}

func capabilityAllowed(name string, rules ...sdk.NameRules) bool {
	for _, rule := range rules {
		if slices.Contains(rule.Deny, name) || rule.Allow != nil && !slices.Contains(*rule.Allow, name) {
			return false
		}
	}
	return true
}
