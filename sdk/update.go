package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/jsonsnapshot"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// AgentUpdate patches configuration. Nil pointers preserve fields; supplied lists
// replace selections. Parameters and Callbacks merge individually.
type AgentUpdate struct {
	// CheckpointBinding replaces the host recipe when a patch is applied.
	CheckpointBinding json.RawMessage
	SourcePath        *string
	SourceTarget      *string
	HostInputs        *[]string
	// PreserveSubagentSelections retains live selections for surviving catalog names.
	// Explicit Capabilities entries take precedence.
	PreserveSubagentSelections bool
	// ReplaceSkillSelections disables registered skills omitted from Capabilities.Skills.
	ReplaceSkillSelections bool
	Docs                   *fs.FS
	Execution              map[string]ToolExecutionUpdate
	Capabilities           CapabilityUpdate
	Policy                 *CapabilityPolicy
	Name                   *string
	Description            *string
	// OutputSchema preserves the schema when omitted and clears it when pointing
	// to a nil map. A nonnil map replaces the complete schema.
	OutputSchema  *map[string]any
	Parameters    AgentParametersUpdate
	Callbacks     AgentCallbacksUpdate
	Tools         *[]tool.Tool
	DeferredTools *[]tool.Tool
	Skills        *[]skill.Definition
	Subagents     *[]*Agent
}

// AgentParametersUpdate supplies optional execution settings. Zero values use
// the same defaults as initial configuration; a supplied nil model is invalid.
type AgentParametersUpdate struct {
	Images             *bool
	DeleteOnTaskEnd    *bool
	SubagentLifetime   *work.Lifetime
	Model              *model.Model
	SystemPrompt       *string
	MaxModelCalls      *int
	MaxConcurrentTools *int
	ModelTimeout       *time.Duration
	ToolTimeout        *time.Duration
}

// AgentCallbacksUpdate patches individual callbacks. Omitted pointers preserve fields.
// Supplied hook lists replace the list; an empty list clears it. A pointer to a
// nil single callback removes that callback.
type AgentCallbacksUpdate struct {
	ReloadConfig   *ReloadConfigCallback
	Configure      *ConfigureCallback
	PrepareContext *PrepareContextCallback
	ManageContext  *ManageContextCallback
	BeforeModel    *[]BeforeModelCallback
	AfterModel     *[]AfterModelCallback
	BeforeTask     *[]BeforeTaskCallback
	AfterTask      *[]AfterTaskCallback
	BeforeTool     *[]BeforeToolCallback
	AfterTool      *[]AfterToolCallback
	BeforeDelivery *[]BeforeDeliveryCallback
	AfterDelivery  *[]AfterDeliveryCallback
	ShouldDeliver  *ShouldDeliverCallback
	ShouldWake     *ShouldWakeCallback
	FormatDelivery *FormatDeliveryCallback

	ReviewTaskResult *ReviewTaskResultCallback
	SystemPrompt     *SystemPromptCallback
	SystemMetadata   *SystemMetadataCallback
}

// ConfigureCallback resolves overrides for one turn without changing the baseline.
// It runs once before other turn callbacks, outside state locks. Replacing itself
// or task/delivery callbacks requires Session.Update, not an ephemeral turn patch.
type ConfigureCallback func(ConfigurationContext) (AgentUpdate, error)

// ConfigurationContext supplies an owned baseline definition and turn identity.
// Model/tool implementations and captured application state remain shared.
type ConfigurationContext struct {
	context.Context
	Agent      *agentctx.Agent
	Definition Agent
	TaskID     string
	ModelCall  int
}

func assign[T any](dst *T, value *T) {
	if value != nil {
		*dst = *value
	}
}

func (u AgentUpdate) apply(d *Agent) {
	assign(&d.SourcePath, u.SourcePath)
	assign(&d.SourceTarget, u.SourceTarget)
	if u.HostInputs != nil {
		d.HostInputs = slices.Clone(*u.HostInputs)
	}
	if u.CheckpointBinding != nil {
		d.CheckpointBinding = slices.Clone(u.CheckpointBinding)
	}
	assign(&d.Docs, u.Docs)
	mergeCapabilities(&d.Capabilities, u.Capabilities)
	if u.Policy != nil {
		d.Policy = u.Policy.clone()
	}
	assign(&d.Name, u.Name)
	assign(&d.Description, u.Description)
	assign(&d.OutputSchema, u.OutputSchema)
	p := &d.Parameters
	v := u.Parameters
	assign(&p.Images, v.Images)
	assign(&p.DeleteOnTaskEnd, v.DeleteOnTaskEnd)
	assign(&p.SubagentLifetime, v.SubagentLifetime)
	assign(&p.Model, v.Model)
	assign(&p.SystemPrompt, v.SystemPrompt)
	assign(&p.MaxModelCalls, v.MaxModelCalls)
	assign(&p.MaxConcurrentTools, v.MaxConcurrentTools)
	assign(&p.ModelTimeout, v.ModelTimeout)
	assign(&p.ToolTimeout, v.ToolTimeout)
	c := &d.Callbacks
	b := u.Callbacks
	assign(&c.ReloadConfig, b.ReloadConfig)
	assign(&c.Configure, b.Configure)
	assign(&c.PrepareContext, b.PrepareContext)
	assign(&c.ManageContext, b.ManageContext)
	assign(&c.BeforeModel, b.BeforeModel)
	assign(&c.AfterModel, b.AfterModel)
	assign(&c.BeforeTask, b.BeforeTask)
	assign(&c.AfterTask, b.AfterTask)
	assign(&c.BeforeTool, b.BeforeTool)
	assign(&c.AfterTool, b.AfterTool)
	assign(&c.BeforeDelivery, b.BeforeDelivery)
	assign(&c.AfterDelivery, b.AfterDelivery)
	assign(&c.ShouldDeliver, b.ShouldDeliver)
	assign(&c.ShouldWake, b.ShouldWake)
	assign(&c.FormatDelivery, b.FormatDelivery)

	assign(&c.ReviewTaskResult, b.ReviewTaskResult)
	assign(&c.SystemPrompt, b.SystemPrompt)
	assign(&c.SystemMetadata, b.SystemMetadata)
	if u.DeferredTools != nil {
		d.DeferredTools = slices.Clone(*u.DeferredTools)
	}
	if u.Tools != nil {
		d.Tools = slices.Clone(*u.Tools)
	}
	if u.Skills != nil {
		d.Skills = slices.Clone(*u.Skills)
	}
	if u.Subagents != nil {
		d.Subagents = slices.Clone(*u.Subagents)
	}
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
			v.Capabilities = p.selected.clone()
		}
		children := p.subagents
		if catalog {
			v.Tools = slices.Clone(p.catalogTools)
			v.DeferredTools = slices.Clone(p.catalogDeferredTools)
			v.Skills = cloneSkills(p.catalogSkills)
			children = p.catalogSubagents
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
	v := &Agent{SourcePath: d.sourcePath, SourceTarget: d.sourceTarget, HostInputs: slices.Clone(d.hostInputs), Docs: d.docs, Clients: d.clients, Policy: d.policy.clone(), Capabilities: d.capabilities.clone(), CatalogKey: d.catalogKey, CheckpointBinding: slices.Clone(d.checkpointBinding), Name: d.name, Description: d.description, Parameters: d.parameters, Callbacks: d.callbacks.clone(), Skills: cloneSkills(d.skills), OutputSchema: jsonsnapshot.Object(d.outputSchema)}
	for _, name := range d.tools.Names() {
		if d.outputSchema != nil && name == submitResultName || name == "load_skill" && len(d.skills) > 0 || len(d.deferredNames) > 0 && (name == "search_tools" || name == "load_tools") {
			continue
		}
		t, _ := d.tools.Lookup(name)
		if d.deferredNames[name] {
			v.DeferredTools = append(v.DeferredTools, t)
		} else {
			v.Tools = append(v.Tools, t)
		}
	}
	return v
}

// Definition returns an independently owned reusable recipe, including registered
// disabled capabilities and effective selections, preserving cycles.
// Mutating the returned recipe does not reconfigure this agent.
func (a *Session) Definition() *Agent {
	return a.configuration().snapshotDefinition(true, true)
}

// EffectiveDefinition returns only enabled capabilities for inspection.
// Use Definition when a reusable recipe is required.
func (a *Session) EffectiveDefinition() *Agent { return a.configuration().definition() }

func (a *Session) configuration() *preparedDefinition {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.preparedDefinition
}

func prepareUpdate(ctx context.Context, base *preparedDefinition, patch AgentUpdate) (*preparedDefinition, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if patch.SourcePath != nil || patch.SourceTarget != nil || patch.HostInputs != nil || patch.Docs != nil || len(patch.Execution) > 0 || patch.Tools != nil || patch.DeferredTools != nil || patch.changesSkills() || patch.Subagents != nil || patch.OutputSchema != nil || !patch.Capabilities.empty() {
		recipe := base.catalogDefinition()
		if patch.Tools != nil {
			for _, t := range recipe.Tools {
				delete(recipe.Capabilities.Tools, t.Definition().Name)
			}
		}
		if patch.DeferredTools != nil {
			for _, t := range recipe.DeferredTools {
				delete(recipe.Capabilities.Tools, t.Definition().Name)
			}
		}
		if patch.Skills != nil {
			recipe.Capabilities.Skills = nil
		}
		if patch.Subagents != nil {
			recipe.Capabilities.Subagents = nil
			if patch.PreserveSubagentSelections {
				recipe.Capabilities.Subagents = make(map[string]bool)
				for _, child := range *patch.Subagents {
					if child != nil {
						if selected, ok := base.selected.Subagents[child.Name]; ok {
							recipe.Capabilities.Subagents[child.Name] = selected
						}
					}
				}
			}
		}
		patch.apply(recipe)
		if patch.ReplaceSkillSelections {
			recipe.Capabilities.Skills = make(map[string]bool, len(recipe.Skills))
			for _, def := range recipe.Skills {
				recipe.Capabilities.Skills[def.Name] = false
			}
			mergeCapabilities(&recipe.Capabilities, CapabilityUpdate{Skills: patch.Capabilities.Skills})
		}
		if len(recipe.DeferredTools) == 0 && len(base.deferredNames) > 0 {
			for _, name := range []string{"search_tools", "load_tools"} {
				registered := false
				for _, candidate := range recipe.Tools {
					registered = registered || candidate.Definition().Name == name
				}
				if !registered {
					delete(recipe.Capabilities.Tools, name)
				}
			}
		}
		if err := applyExecutionUpdates(recipe, patch.Execution); err != nil {
			return nil, err
		}
		check := func(name string, policy, ceiling NameRules) error {
			if !policy.permits(name) || !ceiling.permits(name) {
				return fmt.Errorf("capability %q is forbidden", name)
			}
			return nil
		}
		if patch.Tools != nil {
			for _, t := range *patch.Tools {
				if enabled, ok := recipe.Capabilities.Tools[t.Definition().Name]; ok && !enabled {
					continue
				}
				if err := check(t.Definition().Name, recipe.Policy.Tools, base.ceiling.Tools); err != nil {
					return nil, err
				}
			}
		}
		if patch.DeferredTools != nil {
			for _, t := range *patch.DeferredTools {
				if enabled, ok := recipe.Capabilities.Tools[t.Definition().Name]; ok && !enabled {
					continue
				}
				if err := check(t.Definition().Name, recipe.Policy.Tools, base.ceiling.Tools); err != nil {
					return nil, err
				}
			}
		}
		if patch.Skills != nil {
			for _, v := range *patch.Skills {
				if enabled, ok := recipe.Capabilities.Skills[v.Name]; ok && !enabled {
					continue
				}
				if err := check(v.Name, recipe.Policy.Skills, base.ceiling.Skills); err != nil {
					return nil, err
				}
			}
		}
		if patch.Subagents != nil {
			for _, v := range *patch.Subagents {
				if v == nil {
					return nil, fmt.Errorf("nil subagent")
				}
				if selected, ok := recipe.Capabilities.Subagents[v.Name]; ok && !selected {
					continue
				}
				if err := check(v.Name, recipe.Policy.Subagents, base.ceiling.Subagents); err != nil {
					return nil, err
				}
			}
		}
		if patch.Policy != nil {
			restrict := func(values map[string]bool, rules NameRules) {
				for name := range values {
					if !rules.permits(name) {
						values[name] = false
					}
				}
			}
			restrict(recipe.Capabilities.Tools, recipe.Policy.Tools)
			restrict(recipe.Capabilities.Skills, recipe.Policy.Skills)
			restrict(recipe.Capabilities.Subagents, recipe.Policy.Subagents)
			mergeCapabilities(&recipe.Capabilities, patch.Capabilities)
		}
		return prepareDefinitionsWithPolicy(ctx, recipe, base.ceiling)
	}
	if patch.CheckpointBinding == nil && patch.Docs == nil && patch.Policy == nil && patch.Capabilities.empty() && patch.Name == nil && patch.Description == nil && patch.OutputSchema == nil && patch.Tools == nil && patch.DeferredTools == nil && patch.Skills == nil && patch.Subagents == nil && patch.Parameters == (AgentParametersUpdate{}) && patch.Callbacks == (AgentCallbacksUpdate{}) {
		return base, ctx.Err()
	}
	// Capability changes need new validated bindings; other updates reuse them.
	d := Agent{Clients: base.clients, CheckpointBinding: base.checkpointBinding, Name: base.name, Description: base.description, OutputSchema: base.outputSchema, Parameters: base.parameters, Callbacks: base.callbacks}
	patch.apply(&d)
	parameters, err := resolveParameters(d.Parameters)
	if err != nil {
		return nil, err
	}
	next := *base
	if len(d.CheckpointBinding) > 0 && !json.Valid(d.CheckpointBinding) {
		return nil, fmt.Errorf("invalid checkpoint binding")
	}
	next.checkpointBinding = d.CheckpointBinding
	next.name = d.Name
	next.description = d.Description
	next.parameters = parameters
	if err := d.Callbacks.validate(); err != nil {
		return nil, err
	}
	next.callbacks = d.Callbacks.clone()
	seen := cloneDefinitionEdges(base, &next)
	for _, p := range seen {
		names := make(map[string]bool, len(p.subagents))
		for _, child := range p.subagents {
			if strings.TrimSpace(child.name) == "" || strings.TrimSpace(child.description) == "" {
				return nil, fmt.Errorf("subagent name and description are required")
			}
			if names[child.name] {
				return nil, fmt.Errorf("duplicate subagent %q", child.name)
			}
			names[child.name] = true
		}
	}

	return &next, ctx.Err()
}

// Update queues a baseline patch for the next safe turn boundary. The returned
// handle reports application; callers may separately wait for its consuming task.
func (a *Session) Update(ctx context.Context, patch AgentUpdate) (*OperationHandle, error) {
	return a.Submit(ctx, Operation{Update: &patch})
}

func copyPointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func snapshotUpdate(ctx context.Context, u AgentUpdate, parameters agentctx.AgentParameters) (AgentUpdate, error) {
	u.SourcePath = copyPointer(u.SourcePath)
	u.SourceTarget = copyPointer(u.SourceTarget)
	if u.HostInputs != nil {
		paths := slices.Clone(*u.HostInputs)
		u.HostInputs = &paths
	}

	u.CheckpointBinding = slices.Clone(u.CheckpointBinding)
	u.Docs = copyPointer(u.Docs)
	u.Execution = snapshotExecutionUpdates(u.Execution)
	u.Capabilities = u.Capabilities.clone()
	if u.Policy != nil {
		v := u.Policy.clone()
		u.Policy = &v
	}
	u.Name = copyPointer(u.Name)
	u.Description = copyPointer(u.Description)
	if u.OutputSchema != nil {
		var schema map[string]any
		if err := jsonsnapshot.Freeze(*u.OutputSchema, &schema); err != nil {
			return u, fmt.Errorf("output schema: %w", err)
		}
		u.OutputSchema = &schema
	}
	p := &u.Parameters
	p.Images = copyPointer(p.Images)
	p.DeleteOnTaskEnd = copyPointer(p.DeleteOnTaskEnd)
	p.SubagentLifetime = copyPointer(p.SubagentLifetime)
	p.Model = copyPointer(p.Model)
	p.SystemPrompt = copyPointer(p.SystemPrompt)
	p.MaxModelCalls = copyPointer(p.MaxModelCalls)
	p.MaxConcurrentTools = copyPointer(p.MaxConcurrentTools)
	p.ModelTimeout = copyPointer(p.ModelTimeout)
	p.ToolTimeout = copyPointer(p.ToolTimeout)
	c := &u.Callbacks
	c.ReloadConfig = copyPointer(c.ReloadConfig)
	c.Configure = copyPointer(c.Configure)
	c.PrepareContext = copyPointer(c.PrepareContext)
	c.ManageContext = copyPointer(c.ManageContext)
	c.BeforeModel = copyHookList(c.BeforeModel)
	c.AfterModel = copyHookList(c.AfterModel)
	c.BeforeTask = copyHookList(c.BeforeTask)
	c.AfterTask = copyHookList(c.AfterTask)
	c.BeforeTool = copyHookList(c.BeforeTool)
	c.AfterTool = copyHookList(c.AfterTool)
	c.BeforeDelivery = copyHookList(c.BeforeDelivery)
	c.AfterDelivery = copyHookList(c.AfterDelivery)
	c.ShouldDeliver = copyPointer(c.ShouldDeliver)
	c.ShouldWake = copyPointer(c.ShouldWake)
	c.FormatDelivery = copyPointer(c.FormatDelivery)

	c.ReviewTaskResult = copyPointer(c.ReviewTaskResult)
	c.SystemPrompt = copyPointer(c.SystemPrompt)
	c.SystemMetadata = copyPointer(c.SystemMetadata)
	if u.Skills != nil {
		catalog, err := skill.NewCatalog(*u.Skills)
		if err != nil {
			return u, err
		}
		v := catalog.Skills()
		u.Skills = &v
	}
	if u.DeferredTools != nil {
		r, err := tool.NewRegistry(*u.DeferredTools)
		if err != nil {
			return u, err
		}
		v := snapshotToolList(r, nil)
		u.DeferredTools = &v
	}
	if u.Tools != nil {
		r, err := tool.NewRegistry(*u.Tools)
		if err != nil {
			return u, err
		}
		var v []tool.Tool
		for _, name := range r.Names() {
			t, _ := r.Lookup(name)
			v = append(v, t)
		}
		u.Tools = &v
	}
	if u.Subagents != nil {
		// Preparing a temporary root snapshots shared/cyclic child definitions.
		root := &Agent{Parameters: parameters, Subagents: *u.Subagents}
		prepared, err := prepareDefinitions(ctx, root)
		if err != nil {
			return u, err
		}
		v := prepared.catalogDefinition().Subagents
		u.Subagents = &v
	}
	return u, nil
}

func (a *Session) configureTurn(ctx context.Context, run *Task, call int) (*preparedDefinition, error) {
	base := a.configuration()
	if base.callbacks.Configure == nil {
		return base, ctx.Err()
	}
	patch, err := base.callbacks.Configure(ConfigurationContext{Context: ctx, Agent: a.agentContext(base), Definition: *base.definition(), TaskID: run.id, ModelCall: call})
	if err != nil {
		return nil, fmt.Errorf("configure callback: %w", err)
	}
	c := patch.Callbacks
	if c.Configure != nil || c.BeforeTask != nil || c.AfterTask != nil || c.BeforeDelivery != nil || c.AfterDelivery != nil || c.ShouldDeliver != nil || c.ShouldWake != nil || c.FormatDelivery != nil {
		return nil, fmt.Errorf("configure callback: task, delivery, and Configure callbacks require Session.Update")
	}
	next, err := a.prepareUpdateWithResources(ctx, base, patch, false, false)
	if err != nil {
		return nil, fmt.Errorf("configure callback: %w", err)
	}
	return next, nil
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

func (u AgentUpdate) changesSkills() bool {
	return u.Skills != nil || u.ReplaceSkillSelections || u.Policy != nil || len(u.Capabilities.Skills) > 0
}

func (a *Session) prepareUpdateWithResources(ctx context.Context, base *preparedDefinition, patch AgentUpdate, skills, docs bool) (*preparedDefinition, error) {
	next, err := prepareUpdate(ctx, base, patch)
	if err != nil {
		return nil, err
	}
	skills = skills || patch.changesSkills()
	docs = docs || patch.Docs != nil
	if !skills && !docs {
		if next != base {
			next.resources = base.resources
		}
		return next, nil
	}
	resources, err := a.refreshResources(ctx, next, base.resources, skills, docs)
	if err != nil {
		return nil, err
	}
	if next == base {
		owned := *base
		next = &owned
		cloneDefinitionEdges(base, next)
	}
	next.resources = resources
	return next, nil
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ConfigurationContext) Clients() *model.ClientSet { return c.Agent.Clients() }

func cloneSkills(in []skill.Definition) []skill.Definition {
	out := slices.Clone(in)
	for i := range out {
		out[i].Scripts = slices.Clone(out[i].Scripts)
	}
	return out
}
