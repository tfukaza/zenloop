package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/agent"

	"github.com/tfukaza/zenloop/sdk/internal/providerbinding"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/internal/jsonsnapshot"
	"github.com/tfukaza/zenloop/sdk/internal/prompt"
	"github.com/tfukaza/zenloop/sdk/internal/tools"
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
	Capabilities           capability.Update
	Policy                 *capability.Policy
	Name                   *string
	Description            *string
	// OutputSchema preserves the schema when omitted and clears it when pointing
	// to a nil map. A nonnil map replaces the complete schema.
	OutputSchema  *map[string]any
	Parameters    AgentParametersUpdate
	Callbacks     AgentCallbacksUpdate
	Tools         *[]tool.Tool
	DeferredTools *[]DeferredTool
	Skills        *[]skill.Definition
	Subagents     *[]*Agent
}

// AgentParametersUpdate supplies optional execution settings. Zero values use
// the same defaults as initial configuration; a supplied nil model is invalid.
type AgentParametersUpdate struct {
	Images               *bool
	ResumeOnChildReply   *bool
	RunEnd               *agentctx.RunEndAction
	SubagentLifetime     *work.Lifetime
	Model                *model.Model
	SystemPrompt         *string
	SystemPromptSections *[]string
	MaxModelCalls        *int
	MaxConcurrentTools   *int
	ModelTimeout         *time.Duration
	ToolTimeout          *time.Duration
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
	BeforeTool     *[]tool.BeforeCallCallback
	AfterTool      *[]tool.AfterCallCallback
	BeforeDelivery *[]BeforeDeliveryCallback
	AfterDelivery  *[]AfterDeliveryCallback
	ShouldDeliver  *ShouldDeliverCallback
	ShouldWake     *ShouldWakeCallback
	FormatDelivery *FormatDeliveryCallback

	ReviewTaskResult *ReviewTaskResultCallback
	SystemPrompt     *SystemPromptCallback
}

// ToolExecutionUpdate patches one registered tool's scheduling policy.
// Omitted fields preserve the current policy, including for disabled tools.
type ToolExecutionUpdate struct {
	Mode     *tool.ExecutionMode
	Lifetime *work.Lifetime
	Timeout  *time.Duration
}

// Update queues a baseline patch for the next safe turn boundary. The returned
// handle reports application; callers may separately wait for its consuming task.
func (a *Session) Update(ctx context.Context, patch AgentUpdate) (*OperationHandle, error) {
	return a.Submit(ctx, Operation{Update: &patch})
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
	u.Capabilities = u.Capabilities.Clone()
	if u.Policy != nil {
		v := u.Policy.Clone()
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
	p.ResumeOnChildReply = copyPointer(p.ResumeOnChildReply)
	p.RunEnd = copyPointer(p.RunEnd)
	p.SubagentLifetime = copyPointer(p.SubagentLifetime)
	p.Model = copyPointer(p.Model)
	p.SystemPrompt = copyPointer(p.SystemPrompt)
	if p.SystemPromptSections != nil {
		p.SystemPromptSections = new(slices.Clone(*p.SystemPromptSections))
	}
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
	if u.Skills != nil {
		catalog, err := skill.NewCatalog(*u.Skills)
		if err != nil {
			return u, err
		}
		v := catalog.Skills()
		u.Skills = &v
	}
	if u.DeferredTools != nil {
		v := slices.Clone(*u.DeferredTools)
		r, err := tool.NewRegistry(deferredImplementations(v))
		if err != nil {
			return u, err
		}
		for i := range v {
			v[i].Tool, _ = r.Lookup(v[i].Tool.Definition().Name)
		}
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
		prepared, err := prepareDefinitions(ctx, root, capability.Policy{})
		if err != nil {
			return u, err
		}
		v := prepared.catalogDefinition().Subagents
		u.Subagents = &v
	}
	return u, nil
}

func snapshotExecutionUpdates(input map[string]ToolExecutionUpdate) map[string]ToolExecutionUpdate {
	if input == nil {
		return nil
	}
	out := make(map[string]ToolExecutionUpdate, len(input))
	for name, v := range input {
		out[name] = ToolExecutionUpdate{Mode: copyPointer(v.Mode), Lifetime: copyPointer(v.Lifetime), Timeout: copyPointer(v.Timeout)}
	}
	return out
}

func copyPointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyHookList[T any](p *[]T) *[]T {
	if p == nil {
		return nil
	}
	v := slices.Clone(*p)
	return &v
}

func prepareUpdate(ctx context.Context, base *preparedDefinition, patch AgentUpdate) (*preparedDefinition, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Runtime patches with no named selections leave the existing maps alone.
	if len(patch.Capabilities.Tools) == 0 {
		patch.Capabilities.Tools = nil
	}
	if len(patch.Capabilities.Skills) == 0 {
		patch.Capabilities.Skills = nil
	}
	if len(patch.Capabilities.Subagents) == 0 {
		patch.Capabilities.Subagents = nil
	}

	if patch.SourcePath != nil || patch.SourceTarget != nil || patch.HostInputs != nil || patch.Docs != nil || len(patch.Execution) > 0 || patch.Tools != nil || patch.DeferredTools != nil || patch.changesSkills() || patch.Subagents != nil || patch.OutputSchema != nil || !patch.Capabilities.IsEmpty() {
		recipe := base.catalogDefinition()
		var replacedTools []tool.Tool
		if patch.Tools != nil {
			replacedTools = append(replacedTools, recipe.Tools...)
		}
		if patch.DeferredTools != nil {
			replacedTools = append(replacedTools, deferredImplementations(recipe.DeferredTools)...)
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
		if len(replacedTools) > 0 {
			assigned := make(map[string]bool)
			for _, list := range [][]tool.Tool{recipe.Tools, deferredImplementations(recipe.DeferredTools)} {
				for _, candidate := range list {
					assigned[candidate.Definition().Name] = true
				}
			}
			for _, previous := range replacedTools {
				name := previous.Definition().Name
				if _, explicit := patch.Capabilities.Tools[name]; !explicit && !assigned[name] {
					delete(recipe.Capabilities.Tools, name)
				}
			}
		}
		if patch.ReplaceSkillSelections {
			recipe.Capabilities.Skills = make(map[string]bool, len(recipe.Skills))
			for _, def := range recipe.Skills {
				recipe.Capabilities.Skills[def.Name] = false
			}
			recipe.Capabilities.Merge(capability.Update{Skills: patch.Capabilities.Skills})
		}
		hasDeferred := len(recipe.DeferredTools) > 0
		for name := range base.mcpToolNames {
			hasDeferred = hasDeferred || base.deferredNames[name]
		}
		if !hasDeferred && len(base.deferredNames) > 0 {
			if !slices.ContainsFunc(recipe.Tools, func(t tool.Tool) bool { return t.Definition().Name == tools.LoadName }) {
				delete(recipe.Capabilities.Tools, tools.LoadName)
			}
		}
		if err := applyExecutionUpdates(recipe, patch.Execution); err != nil {
			return nil, err
		}
		check := func(name string, policy, ceiling capability.Rules) error {
			if !policy.Permits(name) || !ceiling.Permits(name) {
				return fmt.Errorf("capability %q is forbidden", name)
			}
			return nil
		}
		var changedTools []tool.Tool
		if patch.Tools != nil {
			changedTools = append(changedTools, (*patch.Tools)...)
		}
		if patch.DeferredTools != nil {
			changedTools = append(changedTools, deferredImplementations(*patch.DeferredTools)...)
		}
		for _, t := range changedTools {
			name := t.Definition().Name
			if enabled, ok := recipe.Capabilities.Tools[name]; ok && !enabled {
				continue
			}
			if err := check(name, recipe.Policy.Tools, base.ceiling.Tools); err != nil {
				return nil, err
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
			restrict := func(values map[string]bool, rules capability.Rules) {
				for name := range values {
					if !rules.Permits(name) {
						values[name] = false
					}
				}
			}
			restrict(recipe.Capabilities.Tools, recipe.Policy.Tools)
			restrict(recipe.Capabilities.Skills, recipe.Policy.Skills)
			restrict(recipe.Capabilities.Subagents, recipe.Policy.Subagents)
			recipe.Capabilities.Merge(patch.Capabilities)
		}
		return prepareDefinitions(ctx, recipe, base.ceiling)
	}
	if patch.CheckpointBinding == nil && patch.Docs == nil && patch.Policy == nil && patch.Capabilities.IsEmpty() && patch.Name == nil && patch.Description == nil && patch.OutputSchema == nil && patch.Tools == nil && patch.DeferredTools == nil && patch.Skills == nil && patch.Subagents == nil && patch.Parameters == (AgentParametersUpdate{}) && patch.Callbacks == (AgentCallbacksUpdate{}) {
		return base, ctx.Err()
	}
	// Capability changes need new validated bindings; other updates reuse them.
	d := Agent{Clients: base.clients, CheckpointBinding: base.checkpointBinding, Name: base.name, Description: base.description, OutputSchema: base.outputSchema, Parameters: base.parameters, Callbacks: base.callbacks}
	patch.apply(&d)
	parameters, err := agent.ResolveParameters(d.Parameters)
	if err != nil {
		return nil, err
	}
	next := *base
	if patch.Parameters.Model != nil {
		var search tool.Tool
		for _, candidate := range base.catalogTools {
			if candidate.Definition().Name == model.ToolSearchName {
				search = candidate
				break
			}
		}
		if err := validateDiscovery(parameters.Model, search, base.deferredNames, base.selected.Tools); err != nil {
			return nil, err
		}
		if err := providerbinding.ValidateMCP(parameters.Model, base.providerMCP); err != nil {
			return nil, err
		}
		next.toolBinding, err = providerbinding.ValidateToolSession(parameters.Model)
		if err != nil {
			return nil, err
		}
	}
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

func (a *Session) prepareUpdateWithResources(ctx context.Context, base *preparedDefinition, patch AgentUpdate, skills, docs bool) (*preparedDefinition, error) {
	defer a.beginActivity(AgentActivityConfiguring)()
	next, err := prepareUpdate(ctx, base, patch)
	if err != nil {
		return nil, err
	}
	if err := validateProviderMCPUpdate(base, next); err != nil {
		return nil, err
	}
	a.mu.Lock()
	_, _, err = providerbinding.BindToolSession(a.configuration.toolSessionBindings, next.toolBinding)
	a.mu.Unlock()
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

func (u AgentUpdate) changesSkills() bool {
	return u.Skills != nil || u.ReplaceSkillSelections || u.Policy != nil || len(u.Capabilities.Skills) > 0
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
	d.Capabilities.Merge(u.Capabilities)
	if u.Policy != nil {
		d.Policy = u.Policy.Clone()
	}
	assign(&d.Name, u.Name)
	assign(&d.Description, u.Description)
	assign(&d.OutputSchema, u.OutputSchema)
	p := &d.Parameters
	v := u.Parameters
	assign(&p.Images, v.Images)
	if v.ResumeOnChildReply != nil {
		p.ResumeOnChildReply = v.ResumeOnChildReply
	}
	assign(&p.RunEnd, v.RunEnd)
	assign(&p.SubagentLifetime, v.SubagentLifetime)
	assign(&p.Model, v.Model)
	assign(&p.SystemPrompt, v.SystemPrompt)
	assign(&p.SystemPromptSections, v.SystemPromptSections)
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

func assign[T any](dst *T, value *T) {
	if value != nil {
		*dst = *value
	}
}

func applyExecutionUpdates(recipe *Agent, updates map[string]ToolExecutionUpdate) error {
	for name, patch := range updates {
		found := false
		for _, slot := range recipe.toolSlots() {
			t := *slot
			if t.Definition().Name != name {
				continue
			}
			found = true
			options := tool.Execution(t)
			assign(&options.Mode, patch.Mode)
			assign(&options.Lifetime, patch.Lifetime)
			assign(&options.Timeout, patch.Timeout)
			next, err := tool.WithExecution(t, options)
			if err != nil {
				return err
			}
			*slot = next
		}
		if !found {
			return fmt.Errorf("unknown execution tool %q", name)
		}
	}
	return nil
}

func configurationRejectionText(err error) string {
	var b strings.Builder
	b.WriteString("<configuration-update-error>\nThe queued update was rejected; the previous configuration remains active.")
	if err != nil {
		b.WriteByte('\n')
		prompt.WriteText(&b, err.Error())
	}
	b.WriteString("\n</configuration-update-error>")
	return b.String()
}
