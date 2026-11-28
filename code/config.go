// Package code supplies coding-harness configuration and file discovery.
// Provider implementations are supplied by the application.
package code

import (
	"encoding/json"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// DefaultSystemPrompt is the base guidance for the Zenloop coding agent.
const DefaultSystemPrompt = `You are Zenloop, a coding agent.
Focus on implementing, debugging, reviewing, and explaining code.
Inspect relevant code and project instructions before making changes.
Make the smallest clear change that satisfies the user's request.
Avoid unrelated changes and unrequested features.
Use available tools and run relevant checks when practical.
Report what changed, what you verified, and any remaining limitations.`

// ModelDefinition describes model selection without owning a provider client.
type ModelDefinition struct {
	ReasoningEffort          string
	Effort                   string
	ThinkingLevel            string
	Options                  any
	Client                   string
	ID                       string
	MaxOutputTokens          int
	InputContextWindowTokens int64
}

// LimitsDefinition contains positive execution limits and timeouts.
type LimitsDefinition struct {
	MaxModelCalls      int
	MaxConcurrentTools int
	ModelTimeout       time.Duration
	ToolTimeout        time.Duration
}

// ExecutionDefinition contains a resolved tool execution policy.
type ExecutionDefinition struct {
	Mode     string
	Lifetime string
	Timeout  time.Duration
}

type AgentConfig struct {
	Images           bool
	toolsExplicit    bool
	Policy           sdk.CapabilityPolicy
	Capabilities     sdk.CapabilityUpdate
	OutputSchema     map[string]any
	DeleteOnTaskEnd  bool
	Name             string
	Description      string
	Model            ModelDefinition
	SystemPrompt     string
	DeferredTools    []string
	Tools            []string
	Skills           []string
	Subagents        []string
	Limits           LimitsDefinition
	Execution        map[string]ExecutionDefinition
	SubagentLifetime string
	Compaction       CompactionSettings
}

func DefaultAgentConfig() AgentConfig {
	return AgentConfig{
		Name:             "coder",
		Description:      "Implements and validates code changes.",
		Model:            ModelDefinition{MaxOutputTokens: 4096},
		SystemPrompt:     DefaultSystemPrompt,
		Tools:            []string{"read", "write", "edit", "bash", "search", "glob"},
		Execution:        map[string]ExecutionDefinition{"bash": {Mode: "model-choice", Lifetime: "session"}},
		SubagentLifetime: "session",
		Limits:           LimitsDefinition{MaxModelCalls: 32, MaxConcurrentTools: 4, ModelTimeout: 120 * time.Second, ToolTimeout: 60 * time.Second},
		Compaction:       CompactionSettings{Enabled: true},
	}
}

func ResolveAgentConfig(base AgentConfig, overrides ...agentrecipe.AgentConfigUpdate) (AgentConfig, error) {
	out := base
	out.Capabilities = mergeCapabilities(sdk.CapabilityUpdate{}, base.Capabilities)
	out.Tools = slices.Clone(base.Tools)
	out.DeferredTools = slices.Clone(base.DeferredTools)
	out.Skills = slices.Clone(base.Skills)
	out.Subagents = slices.Clone(base.Subagents)
	out.Execution = maps.Clone(base.Execution)
	if out.Execution == nil {
		out.Execution = make(map[string]ExecutionDefinition)
	}
	for _, o := range overrides {
		if o.ReplaceCompaction != nil {
			return AgentConfig{}, fmt.Errorf("ReplaceCompaction is a runtime-only operation; use Compaction for startup settings")
		}
		if o.Policy != nil {
			out.Policy = *o.Policy
		}
		out.Capabilities = mergeCapabilities(out.Capabilities, o.Capabilities)
		if o.Model.Client != nil && *o.Model.Client != out.Model.Client {
			out.Model.Options = nil
			out.Model.ReasoningEffort = ""
			out.Model.Effort = ""
			out.Model.ThinkingLevel = ""
		}
		if o.Model.Options != nil {
			out.Model.Options = o.Model.Options
		}
		assign(&out.OutputSchema, o.OutputSchema)
		out.Compaction.merge(o.Compaction)
		assign(&out.Images, o.Images)
		if o.Tools != nil {
			out.toolsExplicit = true
		}
		assign(&out.Name, o.Name)
		assign(&out.DeleteOnTaskEnd, o.DeleteOnTaskEnd)
		assign(&out.SubagentLifetime, o.SubagentLifetime)
		for name, patch := range o.Execution {
			policy, ok := out.Execution[name]
			if !ok {
				policy = ExecutionDefinition{Mode: "foreground-only", Lifetime: "session"}
			}
			assign(&policy.Mode, patch.Mode)
			assign(&policy.Lifetime, patch.Lifetime)
			assign(&policy.Timeout, patch.Timeout)
			out.Execution[name] = policy
		}
		assign(&out.Description, o.Description)
		assign(&out.Model.Client, o.Model.Client)
		assign(&out.Model.ID, o.Model.ID)
		assign(&out.Model.ReasoningEffort, o.Model.ReasoningEffort)
		assign(&out.Model.Effort, o.Model.Effort)
		assign(&out.Model.ThinkingLevel, o.Model.ThinkingLevel)
		assign(&out.Model.MaxOutputTokens, o.Model.MaxOutputTokens)
		assign(&out.Model.InputContextWindowTokens, o.Model.InputContextWindowTokens)
		assign(&out.SystemPrompt, o.SystemPrompt)
		assign(&out.Limits.MaxModelCalls, o.Limits.MaxModelCalls)
		assign(&out.Limits.MaxConcurrentTools, o.Limits.MaxConcurrentTools)
		assign(&out.Limits.ModelTimeout, o.Limits.ModelTimeout)
		assign(&out.Limits.ToolTimeout, o.Limits.ToolTimeout)
		if o.DeferredTools != nil {
			out.DeferredTools = slices.Clone(*o.DeferredTools)
		}
		if o.Tools != nil {
			out.Tools = slices.Clone(*o.Tools)
		}
		if o.Skills != nil {
			out.Skills = slices.Clone(*o.Skills)
		}
		if o.Subagents != nil {
			out.Subagents = slices.Clone(*o.Subagents)
		}
	}
	if out.OutputSchema != nil {
		registry, err := tool.NewRegistry([]tool.Tool{outputSchemaValidationTool{schema: out.OutputSchema}})
		if err != nil {
			return AgentConfig{}, fmt.Errorf("output_schema: %w", err)
		}
		out.OutputSchema = registry.Definitions()[0].Parameters
	}
	options, err := snapshotModelOptions(out.Model.Options)
	if err != nil {
		return AgentConfig{}, err
	}
	out.Model.Options = options
	summaryOptions, err := snapshotModelOptions(out.Compaction.Model.Options)
	if err != nil {
		return AgentConfig{}, err
	}
	out.Compaction.Model.Options = summaryOptions
	out.Policy = clonePolicy(out.Policy)
	if err := out.validate(); err != nil {
		return AgentConfig{}, err
	}
	return out, nil
}

func assign[T any](destination *T, source *T) {
	if source != nil {
		*destination = *source
	}
}

func (d AgentConfig) validate() error {
	if d.Model.InputContextWindowTokens < 0 {
		return fmt.Errorf("model input_context_window_tokens must be nonnegative")
	}
	if err := d.Compaction.validate(); err != nil {
		return err
	}
	if d.SubagentLifetime != "session" && d.SubagentLifetime != "task" {
		return fmt.Errorf("invalid subagent_lifetime %q", d.SubagentLifetime)
	}
	for name, policy := range d.Execution {
		entry := builtinTools[name]
		if _, ok := executionModes[policy.Mode]; !ok {
			return fmt.Errorf("tool %q: invalid execution mode %q", name, policy.Mode)
		}
		if policy.Lifetime != "session" && policy.Lifetime != "task" {
			return fmt.Errorf("tool %q: invalid execution lifetime %q", name, policy.Lifetime)
		}
		if policy.Timeout < 0 {
			return fmt.Errorf("tool %q: timeout cannot be negative", name)
		}
		if entry.foregroundOnly && policy.Mode != "foreground-only" {
			return fmt.Errorf("control tool %q must run in the foreground", name)
		}
	}

	if d.Model.MaxOutputTokens <= 0 || d.Limits.MaxModelCalls <= 0 || d.Limits.MaxConcurrentTools <= 0 || d.Limits.ModelTimeout <= 0 || d.Limits.ToolTimeout <= 0 {
		return fmt.Errorf("agent config limits and timeouts must be positive")
	}
	for _, selection := range []struct {
		name   string
		values []string
	}{
		{"tool", d.Tools}, {"deferred tool", d.DeferredTools}, {"skill", d.Skills}, {"subagent", d.Subagents},
	} {
		seen := make(map[string]bool, len(selection.values))
		for _, name := range selection.values {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("%s names cannot be blank", selection.name)
			}
			if seen[name] {
				return fmt.Errorf("duplicate %s %q", selection.name, name)
			}
			seen[name] = true
		}
	}
	for _, name := range d.DeferredTools {
		if slices.Contains(d.Tools, name) {
			return fmt.Errorf("tool %q cannot be immediate and deferred", name)
		}
	}
	return nil
}

func mergeCapabilities(base, next sdk.CapabilityUpdate) sdk.CapabilityUpdate {
	merge := func(a, b map[string]bool) map[string]bool {
		out := maps.Clone(a)
		if out == nil && b != nil {
			out = make(map[string]bool)
		}
		for k, v := range b {
			out[k] = v
		}
		return out
	}
	return sdk.CapabilityUpdate{Tools: merge(base.Tools, next.Tools), Skills: merge(base.Skills, next.Skills), Subagents: merge(base.Subagents, next.Subagents)}
}

func clonePolicy(p sdk.CapabilityPolicy) sdk.CapabilityPolicy {
	clone := func(r sdk.NameRules) sdk.NameRules {
		r.Deny = slices.Clone(r.Deny)
		if r.Allow != nil {
			allow := slices.Clone(*r.Allow)
			r.Allow = &allow
		}
		return r
	}
	return sdk.CapabilityPolicy{Tools: clone(p.Tools), Skills: clone(p.Skills), Subagents: clone(p.Subagents)}
}

const (
	outputSchemaValidationToolName        = "validate_output"
	outputSchemaValidationToolDescription = "Validate a configured result schema at binding."
)

type outputSchemaValidationTool struct{ schema map[string]any }

func (outputSchemaValidationTool) Run(tool.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, fmt.Errorf("schema-validation tool is not executable")
}

func (t outputSchemaValidationTool) ConfigureDefinition(d *tool.Definition) {
	d.Name = "submit_result"
	d.Parameters = t.schema
	d.OutputSchema = tool.TextSchema()
}
