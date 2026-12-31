package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/internal/subagents"

	"github.com/tfukaza/zenloop/sdk/internal/agent"

	"github.com/tfukaza/zenloop/sdk/internal/providerbinding"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/internal/jsonsnapshot"
	"github.com/tfukaza/zenloop/sdk/internal/tools"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// agentConfiguration holds the baseline definition and the session's tool bindings and exposure state.
type agentConfiguration struct {
	path                 []string // Immutable declaration path, shared by forks.
	baseline             *preparedDefinition
	turnBase             *preparedDefinition
	turnPrepared         *preparedDefinition
	loadedTools          map[string]bool
	toolExposureVersions map[string]uint64
	toolSessionBindings  map[string]string
	pendingLoads         map[string]bool
}

// preparedDefinition holds immutable session-owned bindings. Edges preserve the
// source graph's cycles and shared nodes; no source definition pointers are retained.
type preparedDefinition struct {
	clients   *model.ClientSet
	docs      fs.FS
	resources *resource.FS

	policy, ceiling        capability.Policy
	capabilities, selected capability.Update
	catalogTools           []tool.Tool
	catalogDeferredTools   []DeferredTool
	catalogProviderMCP     []model.ProviderMCP
	providerMCP            []model.ProviderMCP
	mcpServers             []MCPServer
	mcpToolNames           map[string]bool
	toolNamespaces         []model.ToolNamespace
	namespaceOf            map[string]model.ToolNamespace
	suggestedNames         map[string]bool
	deferredNames          map[string]bool
	catalogSkills          []skill.Definition
	catalogSubagents       []*preparedDefinition
	catalogKey             string
	sourcePath             string
	sourceTarget           string
	hostInputs             []string
	checkpointBinding      json.RawMessage
	toolBinding            model.ToolSessionBinding
	name                   string
	description            string
	outputSchema           map[string]any
	parameters             agentctx.AgentParameters
	callbacks              AgentCallbacks
	tools                  *tool.Registry
	dynamicDescriptions    bool
	deferredFingerprints   map[string]string
	contextCatalog         map[string]RuntimeCatalogFact
	contextDirectories     []runtimeDirectory
	subagents              []*preparedDefinition
	skills                 []skill.Definition
}

// prepareDefinitions validates each reachable definition once. Registering a
// prepared node before traversing its edges allows cycles without creating agents.
func prepareDefinitions(ctx context.Context, root *Agent, ceiling capability.Policy) (*preparedDefinition, error) {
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
		setup.Policy = source.Policy.Clone()
		if err := setup.Policy.Validate(); err != nil {
			return nil, err
		}
		children := slices.Clone(setup.Subagents)
		prepared, err := prepareDefinition(setup, ceiling)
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
		selection, err := capability.Select(childNames, setup.Capabilities.Subagents, setup.Policy.Subagents, ceiling.Subagents)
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

func validateDiscovery(m model.Model, search tool.Tool, deferred, selected map[string]bool) error {
	mode := model.ToolHooksOf(m).Discovery
	if err := mode.Validate(); err != nil {
		return err
	}
	if model.HostedDeferredSearch(m) {
		if search != nil {
			return fmt.Errorf("provider discovery rejects a tool_search registration; remove it or select client or hybrid discovery")
		}
		return nil
	}
	if mode == model.ToolDiscoveryProvider {
		return fmt.Errorf("model does not support provider tool discovery")
	}
	hybrid := model.ToolLoadingCapabilitiesOf(m).HybridSearch
	if mode == model.ToolDiscoveryHybrid && !hybrid {
		return fmt.Errorf("model does not support hybrid tool discovery")
	}
	if search == nil {
		if hybrid {
			return fmt.Errorf("hybrid discovery requires an enabled direct tool_search registration")
		}
		if mode == model.ToolDiscoveryClient {
			return fmt.Errorf("client discovery requires an enabled direct tool_search registration")
		}
		for name := range deferred {
			if selected[name] {
				return fmt.Errorf("deferred tools require an enabled direct tool_search registration or provider discovery")
			}
		}
		return nil
	}
	if deferred[model.ToolSearchName] || !selected[model.ToolSearchName] {
		return fmt.Errorf("tool_search must be enabled and direct")
	}
	if tool.Execution(search).Mode != tool.ForegroundOnly {
		return fmt.Errorf("tool_search must run in the foreground")
	}
	return nil
}

func prepareDefinition(setup Agent, ceiling capability.Policy) (*preparedDefinition, error) {
	if err := setup.Callbacks.validate(); err != nil {
		return nil, err
	}
	cfg, err := agent.ResolveParameters(setup.Parameters)
	if err != nil {
		return nil, err
	}
	snapshotCatalog, err := skill.NewCatalog(setup.Skills)
	if err != nil {
		return nil, err
	}
	mcpServers := cloneMCPServers(setup.MCPServers)
	local, provider, mcpGroups, err := bindMCPAttachments(mcpServers)
	if err != nil {
		return nil, err
	}
	mcpNames := make(map[string]bool, len(local))
	setup.Tools = slices.Clone(setup.Tools)
	setup.DeferredTools = slices.Clone(setup.DeferredTools)
	for _, item := range local {
		mcpNames[item.Tool.Definition().Name] = true
		if item.direct {
			setup.Tools = append(setup.Tools, item.Tool)
		} else {
			setup.DeferredTools = append(setup.DeferredTools, DeferredTool{Tool: item.Tool})
		}
	}
	registeredTools, err := tool.NewRegistry(slices.Concat(setup.Tools, deferredImplementations(setup.DeferredTools)))
	if err != nil {
		return nil, err
	}
	namespaceOf, err := bindToolNamespaces(setup.ToolNamespaces, mcpServers, registeredTools, mcpNames, mcpGroups)
	if err != nil {
		return nil, err
	}

	deferredNames := make(map[string]bool, len(setup.DeferredTools))
	suggestedNames := make(map[string]bool)
	catalogDeferred := make([]DeferredTool, 0, len(setup.DeferredTools))
	for _, entry := range setup.DeferredTools {
		name := entry.Tool.Definition().Name
		switch entry.Mode {
		case "", DeferredToolHidden:
			entry.Mode = DeferredToolHidden
		case DeferredToolSuggested:
			suggestedNames[name] = true
		default:
			return nil, fmt.Errorf("deferred tool %q has unknown mode %q", name, entry.Mode)
		}
		deferredNames[name] = true
		entry.Tool, _ = registeredTools.Lookup(name)
		catalogDeferred = append(catalogDeferred, entry)
	}
	toolBinding, err := providerbinding.ValidateToolSession(cfg.Model)
	if err != nil {
		return nil, err
	}
	offered := builtinConditions{
		outputSchema:  setup.OutputSchema != nil,
		skills:        len(setup.Skills) > 0,
		deferredTools: len(deferredNames) > 0,
		subagents:     len(setup.Subagents) > 0,
	}
	if offered.deferredTools {
		if _, exists := registeredTools.Lookup(tools.LoadName); exists {
			return nil, fmt.Errorf("%s is reserved for deferred discovery", tools.LoadName)
		}
	}
	toolNames := registeredTools.Names()
	for _, builtin := range builtinTools {
		if builtin.present(offered) {
			toolNames = append(toolNames, builtin.name)
		}
	}
	// An explicit selection stays valid for a definition without skills.
	if _, overridden := setup.Capabilities.Tools[skill.LoadSkillName]; overridden && !offered.skills {
		toolNames = append(toolNames, skill.LoadSkillName)
	}
	for _, server := range provider {
		for _, name := range server.AllowedTools {
			toolNames = append(toolNames, providerbinding.MCPToolKey(server.Name, name))
		}
	}
	selectedTools, err := capability.Select(toolNames, setup.Capabilities.Tools, setup.Policy.Tools, ceiling.Tools)
	if err != nil {
		return nil, err
	}
	if mcpNames[model.ToolSearchName] {
		return nil, fmt.Errorf("tool_search must be registered directly by the agent")
	}
	search, _ := registeredTools.Lookup(model.ToolSearchName)
	if err := validateDiscovery(cfg.Model, search, deferredNames, selectedTools); err != nil {
		return nil, err
	}
	providerMCP, err := providerbinding.FilterMCP(provider, selectedTools, setup.Policy.Tools, ceiling.Tools)
	if err != nil {
		return nil, err
	}
	if err := providerbinding.ValidateMCP(cfg.Model, providerMCP); err != nil {
		return nil, err
	}
	skillNames := make([]string, 0, len(setup.Skills))
	for _, v := range setup.Skills {
		skillNames = append(skillNames, v.Name)
	}
	selectedSkills, err := capability.Select(skillNames, setup.Capabilities.Skills, setup.Policy.Skills, ceiling.Skills)
	if err != nil {
		return nil, err
	}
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
	if offered.outputSchema && !selectedTools[resultSubmissionToolDefinitionName] {
		return nil, fmt.Errorf("%s is required for output schema", resultSubmissionToolDefinitionName)
	}
	bound := boundBuiltinConditions(setup.OutputSchema, setup.Skills, deferredNames, selectedTools)
	sources := builtinSources{outputSchema: setup.OutputSchema, skills: catalog, discoveryAgent: setup.discoveryAgent}
	for _, builtin := range builtinTools {
		if builtin.bind == nil || !builtin.present(bound) || !selectedTools[builtin.name] {
			continue
		}
		t, err := builtin.bind(sources)
		if err != nil {
			return nil, err
		}
		tools = append(tools, t)
	}
	registry, err := tool.NewRegistry(tools)
	if err != nil {
		return nil, err
	}
	var outputSchema map[string]any
	if setup.OutputSchema != nil {
		t, _ := registry.Lookup(resultSubmissionToolDefinitionName)
		outputSchema = t.Definition().Parameters
	}
	if offered.subagents {
		if _, exists := registry.Lookup(subagents.SpawnName); exists {
			return nil, fmt.Errorf("%s is reserved when subagents are available", subagents.SpawnName)
		}
	}
	dynamicDescriptions := registry.HasDynamicDescriptions()

	if len(setup.CheckpointBinding) > 0 && !json.Valid(setup.CheckpointBinding) {
		return nil, fmt.Errorf("invalid checkpoint binding")
	}
	prepared := &preparedDefinition{
		checkpointBinding: slices.Clone(setup.CheckpointBinding), toolBinding: toolBinding,
		clients: setup.Clients, docs: setup.Docs,
		policy: setup.Policy.Clone(), ceiling: ceiling, capabilities: setup.Capabilities.Clone(), selected: capability.Update{Tools: selectedTools, Skills: selectedSkills}, catalogTools: slices.DeleteFunc(slices.Clone(allTools), func(t tool.Tool) bool { return mcpNames[t.Definition().Name] }), catalogSkills: allSkills,
		catalogKey: setup.CatalogKey,
		sourcePath: setup.SourcePath, sourceTarget: setup.SourceTarget, hostInputs: slices.Clone(setup.HostInputs),
		catalogDeferredTools: slices.DeleteFunc(catalogDeferred, func(t DeferredTool) bool { return mcpNames[t.Tool.Definition().Name] }), catalogProviderMCP: model.CloneProviderMCP(provider), providerMCP: providerMCP, mcpServers: mcpServers, mcpToolNames: mcpNames, toolNamespaces: model.CloneToolNamespaces(setup.ToolNamespaces), namespaceOf: namespaceOf, deferredNames: deferredNames, suggestedNames: suggestedNames,
		skills:              slices.Clone(setup.Skills),
		name:                setup.Name,
		description:         setup.Description,
		outputSchema:        outputSchema,
		parameters:          cfg,
		callbacks:           setup.Callbacks.clone(),
		tools:               registry,
		dynamicDescriptions: dynamicDescriptions,
	}
	prepared.contextCatalog, prepared.contextDirectories, prepared.deferredFingerprints = definitionCatalog(prepared)
	return prepared, nil
}

func snapshotToolList(r *tool.Registry, names map[string]bool) []tool.Tool {
	var out []tool.Tool
	for _, name := range r.Names() {
		if names == nil || names[name] {
			t, _ := r.Lookup(name)
			out = append(out, t)
		}
	}
	return out
}

func (a *Session) turnDefinition(d *preparedDefinition) (*preparedDefinition, error) {
	a.mu.Lock()
	if a.configuration.turnBase == d {
		prepared := a.configuration.turnPrepared
		a.mu.Unlock()
		return prepared, nil
	}
	a.mu.Unlock()
	recipe := d.catalogDefinition()
	recipe.discoveryAgent = a
	bound, err := a.bindAgentTools(recipe)
	bound = bound || len(d.deferredNames) > 0
	if err != nil {
		return nil, err
	}
	if len(d.subagents) == 0 && !bound {
		a.mu.Lock()
		a.configuration.turnBase, a.configuration.turnPrepared = d, d
		a.mu.Unlock()
		return d, nil
	}
	if len(d.subagents) > 0 && d.selected.Tools[subagents.SpawnName] {
		recipe.Tools = append(recipe.Tools, a.spawnTool(d))
	}
	if len(d.subagents) == 0 || !d.selected.Tools[subagents.SpawnName] {
		delete(recipe.Capabilities.Tools, subagents.SpawnName)
	}
	recipe.Subagents = nil
	next, err := prepareDefinition(*recipe, d.ceiling)
	if err != nil {
		return nil, err
	}
	next.resources = d.resources
	next.subagents = d.subagents
	next.catalogSubagents = d.catalogSubagents
	a.mu.Lock()
	a.configuration.turnBase = d
	a.configuration.turnPrepared = next
	a.mu.Unlock()
	return next, nil
}

func (d *preparedDefinition) definition() *Agent { return d.snapshotDefinition(false, false) }

func (d *preparedDefinition) catalogDefinition() *Agent {
	return d.snapshotDefinition(true, false)
}

func (d *preparedDefinition) snapshotDefinition(catalog, effectiveSelections bool) *Agent {
	seen := make(map[*preparedDefinition]*Agent)
	var visit func(*preparedDefinition) *Agent
	visit = func(p *preparedDefinition) *Agent {
		if v := seen[p]; v != nil {
			return v
		}
		v := p.rootDefinition()
		if effectiveSelections {
			v.Capabilities = p.selected.Clone()
		}
		children := p.subagents
		if catalog {
			v.Tools = slices.Clone(p.catalogTools)
			v.DeferredTools = slices.Clone(p.catalogDeferredTools)
			v.Skills = cloneSkills(p.catalogSkills)
			children = p.catalogSubagents
		} else {
			v.MCPServers = p.effectiveMCPServers(v.MCPServers)
			for i := range v.ToolNamespaces {
				group := &v.ToolNamespaces[i]
				group.Tools = slices.DeleteFunc(group.Tools, func(name string) bool { return !p.selected.Tools[name] })
			}
			v.ToolNamespaces = slices.DeleteFunc(v.ToolNamespaces, func(group model.ToolNamespace) bool { return len(group.Tools) == 0 })
		}
		seen[p] = v
		for _, child := range children {
			v.Subagents = append(v.Subagents, visit(child))
		}
		return v
	}
	return visit(d)
}

// rootDefinition snapshots this recipe without traversing its subagent graph.
func (d *preparedDefinition) rootDefinition() *Agent {
	v := &Agent{SourcePath: d.sourcePath, SourceTarget: d.sourceTarget, HostInputs: slices.Clone(d.hostInputs), Docs: d.docs, Clients: d.clients, Policy: d.policy.Clone(), Capabilities: d.capabilities.Clone(), CatalogKey: d.catalogKey, CheckpointBinding: slices.Clone(d.checkpointBinding), Name: d.name, Description: d.description, Parameters: d.parameters.Clone(), Callbacks: d.callbacks.clone(), Skills: cloneSkills(d.skills), OutputSchema: jsonsnapshot.Object(d.outputSchema)}
	v.MCPServers = cloneMCPServers(d.mcpServers)
	v.ToolNamespaces = model.CloneToolNamespaces(d.toolNamespaces)
	bound := boundBuiltinConditions(d.outputSchema, d.skills, d.deferredNames, d.selected.Tools)
	for _, name := range d.tools.Names() {
		if bound.supplies(name) || d.mcpToolNames[name] {
			continue
		}
		t, _ := d.tools.Lookup(name)
		if d.deferredNames[name] {
			mode := DeferredToolHidden
			if d.suggestedNames[name] {
				mode = DeferredToolSuggested
			}
			v.DeferredTools = append(v.DeferredTools, DeferredTool{Tool: t, Mode: mode})
		} else {
			v.Tools = append(v.Tools, t)
		}
	}
	return v
}

func cloneSkills(in []skill.Definition) []skill.Definition {
	out := slices.Clone(in)
	for i := range out {
		out[i].Scripts = slices.Clone(out[i].Scripts)
	}
	return out
}

// cloneDefinitionEdges copies the graph and remaps cycles to the new root.
func cloneDefinitionEdges(base, next *preparedDefinition) map[*preparedDefinition]*preparedDefinition {
	seen := map[*preparedDefinition]*preparedDefinition{base: next}
	var visit func(*preparedDefinition) *preparedDefinition
	visit = func(p *preparedDefinition) *preparedDefinition {
		if v := seen[p]; v != nil {
			return v
		}
		v := *p
		seen[p] = &v
		v.subagents = nil
		v.catalogSubagents = nil
		for _, c := range p.catalogSubagents {
			v.catalogSubagents = append(v.catalogSubagents, visit(c))
		}
		for _, c := range p.subagents {
			v.subagents = append(v.subagents, visit(c))
		}
		return &v
	}
	next.subagents = nil
	next.catalogSubagents = nil
	for _, child := range base.catalogSubagents {
		next.catalogSubagents = append(next.catalogSubagents, visit(child))
	}
	for _, child := range base.subagents {
		next.subagents = append(next.subagents, visit(child))
	}
	return seen
}
