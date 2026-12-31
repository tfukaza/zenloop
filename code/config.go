// Package code configures coding agents and discovers project files.
// Applications supply provider implementations and choose how to load configuration.
package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/code/internal/projectpaths"
	codeprovider "github.com/tfukaza/zenloop/code/provider"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// DefaultSystemPrompt is the base guidance for the ZenLoop coding agent.
const DefaultSystemPrompt = `You are ZenLoop, a coding agent.
Focus on implementing, debugging, reviewing, and explaining code.
Inspect relevant code and project instructions before making changes.
Make the smallest clear change that satisfies the user's request.
Avoid unrelated changes and unrequested features.
Use available tools and run relevant checks when practical.
Report what changed, what you verified, and any remaining limitations.`

// ModelDefinition describes model selection without owning a provider client.
type ModelDefinition struct {
	Discovery                model.ToolDiscoveryMode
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

func (d ExecutionDefinition) options(name string) tool.ExecutionOptions {
	return tool.ExecutionOptions{
		Mode: executionModes[d.Mode], Lifetime: ParseLifetime(d.Lifetime), Timeout: d.Timeout,
		ModelChoosesLifetime: name == "bash",
	}
}

type AgentConfig struct {
	Images               bool
	ResumeOnChildReply   bool
	toolsExplicit        bool
	Policy               capability.Policy
	Capabilities         capability.Update
	OutputSchema         map[string]any
	RunEnd               agentctx.RunEndAction
	Name                 string
	Description          string
	Model                ModelDefinition
	SystemPrompt         string
	SystemPromptSections []string
	ToolNamespaces       []model.ToolNamespace
	MCPServers           []agentrecipe.MCPServer
	DeferredTools        []agentrecipe.DeferredTool
	Tools                []string
	Skills               []string
	Subagents            []string
	Limits               LimitsDefinition
	Execution            map[string]ExecutionDefinition
	SubagentLifetime     string
	Compaction           CompactionSettings
}

func DefaultAgentConfig() AgentConfig {
	return AgentConfig{
		RunEnd:             agentctx.RunEndIdle,
		ResumeOnChildReply: true,
		Name:               "coder",
		Description:        "Implements and validates code changes.",
		Model:              ModelDefinition{MaxOutputTokens: 4096},
		SystemPrompt:       DefaultSystemPrompt,
		Tools:              []string{"read", "write", "edit", "bash", "search", "glob"},
		Execution:          map[string]ExecutionDefinition{"bash": {Mode: "model-choice", Lifetime: "session"}},
		SubagentLifetime:   "session",
		Limits:             LimitsDefinition{MaxModelCalls: 32, MaxConcurrentTools: 4, ModelTimeout: 120 * time.Second, ToolTimeout: 60 * time.Second},
		Compaction:         CompactionSettings{Enabled: true},
	}
}

func ResolveAgentConfig(base AgentConfig, overrides ...agentrecipe.AgentConfigUpdate) (AgentConfig, error) {
	out := base
	out.Capabilities = base.Capabilities.Clone()
	out.Tools = slices.Clone(base.Tools)
	out.DeferredTools = slices.Clone(base.DeferredTools)
	out.MCPServers = cloneMCPAssignments(base.MCPServers)
	out.ToolNamespaces = model.CloneToolNamespaces(base.ToolNamespaces)
	out.Skills = slices.Clone(base.Skills)
	out.Subagents = slices.Clone(base.Subagents)
	out.SystemPromptSections = slices.Clone(base.SystemPromptSections)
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
		out.Capabilities.Merge(o.Capabilities)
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
		assign(&out.RunEnd, o.RunEnd)
		assign(&out.ResumeOnChildReply, o.ResumeOnChildReply)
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
		assign(&out.Model.Discovery, o.Model.Discovery)
		assign(&out.Model.ID, o.Model.ID)
		assign(&out.Model.ReasoningEffort, o.Model.ReasoningEffort)
		assign(&out.Model.Effort, o.Model.Effort)
		assign(&out.Model.ThinkingLevel, o.Model.ThinkingLevel)
		assign(&out.Model.MaxOutputTokens, o.Model.MaxOutputTokens)
		assign(&out.Model.InputContextWindowTokens, o.Model.InputContextWindowTokens)
		assign(&out.SystemPrompt, o.SystemPrompt)
		if o.SystemPromptSections != nil {
			out.SystemPromptSections = slices.Clone(*o.SystemPromptSections)
		}
		assign(&out.Limits.MaxModelCalls, o.Limits.MaxModelCalls)
		assign(&out.Limits.MaxConcurrentTools, o.Limits.MaxConcurrentTools)
		assign(&out.Limits.ModelTimeout, o.Limits.ModelTimeout)
		assign(&out.Limits.ToolTimeout, o.Limits.ToolTimeout)
		if o.ToolNamespaces != nil {
			out.ToolNamespaces = model.CloneToolNamespaces(*o.ToolNamespaces)
		}
		if o.MCPServers != nil {
			out.MCPServers = cloneMCPAssignments(*o.MCPServers)
		}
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
	out.Policy = out.Policy.Clone()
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
	if !d.RunEnd.Valid() {
		return fmt.Errorf("invalid run_end %q", d.RunEnd)
	}
	if err := d.Model.Discovery.Validate(); err != nil {
		return err
	}
	if err := sdk.ValidateSystemPromptSections(d.SystemPromptSections); err != nil {
		return err
	}
	if d.Model.InputContextWindowTokens < 0 {
		return fmt.Errorf("model input_context_window_tokens must be nonnegative")
	}
	if err := d.Compaction.validate(); err != nil {
		return err
	}
	if d.SubagentLifetime != "session" && d.SubagentLifetime != "run" {
		return fmt.Errorf("invalid subagent_lifetime %q", d.SubagentLifetime)
	}
	for name, policy := range d.Execution {
		entry := builtinTools[name]
		if _, ok := executionModes[policy.Mode]; !ok {
			return fmt.Errorf("tool %q: invalid execution mode %q", name, policy.Mode)
		}
		if policy.Lifetime != "session" && policy.Lifetime != "run" {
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
		{"tool", d.Tools}, {"skill", d.Skills}, {"subagent", d.Subagents},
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
	if _, err := deferredToolModes(d.DeferredTools); err != nil {
		return err
	}
	for _, entry := range d.DeferredTools {
		if slices.Contains(d.Tools, entry.Name) {
			return fmt.Errorf("tool %q cannot have multiple exposure policies", entry.Name)
		}
	}
	return nil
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

// ResolveModelCallback optionally overrides harness model selection without inference.
// It must honor cancellation. Returned model implementations remain application-
// owned and must satisfy model.Model's concurrent-use contract.
type ResolveModelCallback func(context.Context, ModelDefinition) (model.Model, error)

// Bindings supplies host-owned implementations without reading configuration files.
// RootOverrides affect only the root; named children inherit Config.Defaults.
type Bindings struct {
	MCP              MCPCatalog
	providerMCP      map[string]model.ProviderMCP
	Tracing          *tracing.Provider
	Logger           *slog.Logger
	sessionPolicy    capability.Policy
	ModelRuns        *ModelRunTools
	ModelRunRootRole ModelRunRole
	// ManageContext overrides configured compaction. Nil selects the built-in policy.
	ManageContext sdk.ManageContextCallback
	// CompactionLogger routes the built-in helper's logs; nil uses slog.Default().
	CompactionLogger *slog.Logger
	// Clients overrides project clients. The selected registry is
	// immutable for the session; credential values may rotate between requests.
	Clients *model.ClientSet

	// Sandbox selects host-owned command isolation, shared across definitions
	// and reloads. Nil keeps host shell execution; ZenLoop itself stays in-process.
	Sandbox         *sandbox.Executor
	RootedWorkspace bool
	WorkingDir      string
	TranscriptDir   string
	QueueLimits     sdk.QueueLimits
	WorkLimits      sdk.WorkLimits
	Docs            fs.FS
	Skills          []skill.Definition
	Tools           []tool.Tool
	Messaging       messaging.Broker
	RootOverrides   agentrecipe.AgentConfigUpdate
	Model           model.Model          // Optional Go override for the root model.
	ResolveModel    ResolveModelCallback // Nil selects the compiled provider adapters.
	Subagents       []*sdk.Agent         // Compiled root helpers, retained on reload.
}

// Config is a file-independent coding-session recipe. BindSession snapshots it.
type Config struct {
	RootSource    string            `yaml:"root_source,omitempty"`
	AgentSources  map[string]string `yaml:"agent_sources,omitempty"`
	SourceTargets map[string]string `yaml:"source_targets,omitempty"`
	HostInputs    []string          `yaml:"host_inputs,omitempty"`
	MCP           MCPConfig
	Session       SessionSettings
	Defaults      agentrecipe.AgentConfigUpdate
	Root          agentrecipe.AgentConfigUpdate
	Agents        map[string]agentrecipe.AgentConfigUpdate
	Skills        []skill.Definition
	Clients       map[string]ClientDefinition
}

// SessionSettings contains construction-time resource settings.
type SessionSettings struct {
	ModelRuns          ModelRunGrants
	IdleHibernateAfter time.Duration
	Policy             capability.Policy
	QueueLimits        sdk.QueueLimits
	WorkLimits         sdk.WorkLimits
	WorkQueue          sdk.WorkQueueConfig
}

type fileAgent struct {
	root     bool
	path     string
	settings AgentConfig
}

// SessionSetup separates the bound root definition from session-wide settings.
type SessionSetup struct {
	InitialChildren []sdk.SpawnRequest
	Config          sdk.SessionConfig
	Root            *sdk.Agent
}

// AgentSettings contains the inherited settings before model and tool binding.
type AgentSettings struct {
	Defaults AgentConfig
	Root     AgentConfig
	Children map[string]AgentConfig
}

// ResolveAgents resolves root and child declarations with their shared defaults.
func (document Config) ResolveAgents(rootOverrides agentrecipe.AgentConfigUpdate) (AgentSettings, error) {
	baseline, err := ResolveAgentConfig(DefaultAgentConfig(), document.Defaults)
	if err != nil {
		return AgentSettings{}, fmt.Errorf("defaults: %w", err)
	}
	root, err := ResolveAgentConfig(baseline, document.Root, rootOverrides)
	if err != nil {
		return AgentSettings{}, fmt.Errorf("root: %w", err)
	}
	children := make(map[string]AgentConfig, len(document.Agents))
	childDefaults := baseline
	childDefaults.OutputSchema = nil
	for name, override := range document.Agents {
		override.Name = &name
		child, err := ResolveAgentConfig(childDefaults, override)
		if err != nil {
			return AgentSettings{}, fmt.Errorf("agent %s: %w", name, err)
		}
		children[name] = child
	}
	return AgentSettings{Defaults: baseline, Root: root, Children: children}, nil
}

// BindSession validates and binds Go configuration without reading files or inference.
func BindSession(ctx context.Context, document Config, cfg Bindings) (SessionSetup, error) {
	if ctx == nil {
		return SessionSetup{}, &sdk.ConfigError{Err: fmt.Errorf("context is required")}
	}
	if err := ctx.Err(); err != nil {
		return SessionSetup{}, err
	}
	cfg, err := ConfigureClients(cfg, document.Clients)
	if err != nil {
		return SessionSetup{}, err
	}
	cfg, err = configureMCP(document, cfg)
	if err != nil {
		return SessionSetup{}, err
	}
	cfg.sessionPolicy = document.Session.Policy
	if _, err := tool.NewRegistry(cfg.Tools); err != nil {
		return SessionSetup{}, err
	}
	resolved, err := document.ResolveAgents(cfg.RootOverrides)
	if err != nil {
		return SessionSetup{}, err
	}
	rootSettings := resolved.Root
	agents := make(map[string]fileAgent, len(resolved.Children))
	for name, settings := range resolved.Children {
		agents[name] = fileAgent{path: name, settings: settings}
	}
	document.Skills = append(slices.Clone(document.Skills), cfg.Skills...)
	skills := make(map[string]skill.Definition, len(document.Skills))
	for _, s := range document.Skills {
		if _, ok := skills[s.Name]; ok {
			return SessionSetup{}, fmt.Errorf("duplicate skill %q", s.Name)
		}
		skills[s.Name] = s
	}
	if err := validateAgentBindings(rootSettings, cfg); err != nil {
		return SessionSetup{}, err
	}
	for _, entry := range agents {
		if strings.TrimSpace(entry.settings.Model.ID) == "" {
			return SessionSetup{}, fmt.Errorf("agent %s: model.id is required", entry.path)
		}
		if err := validateAgentBindings(entry.settings, cfg); err != nil {
			return SessionSetup{}, err
		}
		if err := validateReferences(entry.settings, agents, skills); err != nil {
			return SessionSetup{}, err
		}
	}
	if cfg.ModelRuns != nil {
		known := make(map[string]bool, len(document.AgentSources)+1)
		known[document.RootSource] = true
		known[document.SourceTargets[document.RootSource]] = true
		for _, path := range document.AgentSources {
			known[path] = true
			known[document.SourceTargets[path]] = true
		}
		document.HostInputs = slices.Clone(document.HostInputs)
		for _, path := range cfg.ModelRuns.DefinitionInputs {
			if !known[path] {
				document.HostInputs = append(document.HostInputs, path)
			}
		}
	}
	binder := newGraphBinder(cfg, document, agents, skills)
	root, err := binder.bindRoot(ctx, rootSettings)
	if err != nil {
		return SessionSetup{}, err
	}
	root.Subagents = append(root.Subagents, cfg.Subagents...)
	if hasGateway(cfg.Clients) {
		if err := ValidateGatewayModels(root, cfg.Clients, make(map[*sdk.Agent]bool)); err != nil {
			return SessionSetup{}, err
		}
	}
	transcripts := cfg.TranscriptDir
	if transcripts != "" {
		transcripts, err = filepath.Abs(transcripts)
		if err != nil {
			return SessionSetup{}, err
		}
	}
	if cfg.QueueLimits != (sdk.QueueLimits{}) {
		document.Session.QueueLimits = cfg.QueueLimits
	}
	if cfg.WorkLimits != (sdk.WorkLimits{}) {
		document.Session.WorkLimits = cfg.WorkLimits
	}
	if err := ctx.Err(); err != nil {
		return SessionSetup{}, err
	}
	if cfg.WorkingDir == "" {
		cfg.WorkingDir = "."
	}
	return SessionSetup{Root: root, Config: sdk.SessionConfig{Tracing: cfg.Tracing, Logger: cfg.Logger, WorkingDir: cfg.WorkingDir, DocsRoot: projectpaths.Docs, ManagedPaths: []workspace.Rule{{Path: projectpaths.Skills, Tree: true, Container: true}, {Path: ".zenloop/agents", Tree: true, Container: true}, {Path: ".zenloop/config.yaml"}, {Path: ".zenloop/team", Tree: true}, {Path: ".zenloop/workflows", Tree: true}}, RootedWorkspace: cfg.RootedWorkspace, TranscriptDir: transcripts, Hibernation: sdk.HibernationConfig{IdleTimeout: document.Session.IdleHibernateAfter}, QueueLimits: document.Session.QueueLimits, WorkLimits: document.Session.WorkLimits, WorkQueue: document.Session.WorkQueue, Policy: document.Session.Policy, Messaging: cfg.Messaging}}, nil
}
func validateReferences(settings AgentConfig, agents map[string]fileAgent, skills map[string]skill.Definition) error {
	for _, name := range settings.Skills {
		if _, ok := skills[name]; !ok {
			return fmt.Errorf("unknown skill %q", name)
		}
	}
	for _, name := range settings.Subagents {
		if _, ok := agents[name]; !ok {
			return fmt.Errorf("unknown subagent %q", name)
		}
	}
	return nil
}

func selectSkills(assigned []string, overrides map[string]bool) (map[string]bool, error) {
	selected := make(map[string]bool, len(assigned)+len(overrides))
	for _, name := range assigned {
		if selected[name] {
			return nil, fmt.Errorf("duplicate skill %q", name)
		}
		selected[name] = true
	}
	for name, enabled := range overrides {
		if enabled && !selected[name] {
			return nil, fmt.Errorf("skill %q is outside the skills list", name)
		}
		selected[name] = enabled
	}
	return selected, nil
}

// ApplyAgentConfig binds a typed patch and queues it without reading files.
func ApplyAgentConfig(ctx context.Context, agent *sdk.Session, patch agentrecipe.AgentConfigUpdate, bindings Bindings) (*sdk.OperationHandle, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if agent == nil {
		return nil, fmt.Errorf("agent is required")
	}
	if patch.ToolNamespaces != nil {
		return nil, fmt.Errorf("tool_namespaces cannot change during a session")
	}
	if patch.MCPServers != nil {
		return nil, fmt.Errorf("mcp_servers cannot change during a session")
	}
	if bindings.Clients == nil {
		bindings.Clients = agent.Clients()
	} else if bindings.Clients != agent.Clients() {
		return nil, fmt.Errorf("clients cannot change during a session")
	}
	update := sdk.AgentUpdate{Name: patch.Name, Description: patch.Description, OutputSchema: patch.OutputSchema, Capabilities: patch.Capabilities, Policy: patch.Policy}
	update.Parameters = sdk.AgentParametersUpdate{
		Images: patch.Images, SystemPrompt: patch.SystemPrompt, SystemPromptSections: patch.SystemPromptSections,
		RunEnd: patch.RunEnd, ResumeOnChildReply: patch.ResumeOnChildReply, MaxModelCalls: patch.Limits.MaxModelCalls,
		MaxConcurrentTools: patch.Limits.MaxConcurrentTools, ModelTimeout: patch.Limits.ModelTimeout, ToolTimeout: patch.Limits.ToolTimeout,
	}
	if patch.Model.Client != nil || patch.Model.ID != nil {
		if patch.Model.Client == nil || patch.Model.ID == nil || *patch.Model.Client == "" || *patch.Model.ID == "" {
			return nil, fmt.Errorf("model updates require complete client and id")
		}
		selected := ModelDefinition{}
		assign(&selected.Client, patch.Model.Client)
		assign(&selected.Discovery, patch.Model.Discovery)
		assign(&selected.ID, patch.Model.ID)
		assign(&selected.ReasoningEffort, patch.Model.ReasoningEffort)
		assign(&selected.Effort, patch.Model.Effort)
		assign(&selected.ThinkingLevel, patch.Model.ThinkingLevel)
		assign(&selected.MaxOutputTokens, patch.Model.MaxOutputTokens)
		assign(&selected.InputContextWindowTokens, patch.Model.InputContextWindowTokens)
		if err := selected.Discovery.Validate(); err != nil {
			return nil, err
		}
		options, err := snapshotModelOptions(patch.Model.Options)
		if err != nil {
			return nil, err
		}
		selected.Options = options
		resolver := bindings.ResolveModel
		if resolver == nil {
			resolver = func(c context.Context, d ModelDefinition) (model.Model, error) {
				return SelectModel(c, d, bindings.Clients)
			}
		}
		client, err := resolver(ctx, selected)
		if err != nil {
			return nil, err
		}
		if err := selected.requireDiscovery(client); err != nil {
			return nil, err
		}
		update.Parameters.Model = &client
	} else if patch.Model.Discovery != nil || patch.Model.ReasoningEffort != nil || patch.Model.Effort != nil || patch.Model.ThinkingLevel != nil || patch.Model.MaxOutputTokens != nil || patch.Model.InputContextWindowTokens != nil || patch.Model.Options != nil {
		return nil, fmt.Errorf("model updates require a complete client and id selection")
	}

	current := agent.Definition()
	if _, explicit := patch.Capabilities.Tools["view_image"]; explicit && patch.Tools == nil && patch.DeferredTools == nil {
		next := slices.Clone(current.Tools)
		for i, t := range next {
			if image, ok := tool.Implementation(t).(defaultViewImage); ok {
				replacement, err := tool.Rebind(t, image.Tool)
				if err != nil {
					return nil, err
				}
				next[i] = replacement
			}
		}
		update.Tools = &next
	}

	update.Capabilities = patch.Capabilities.Clone()
	if patch.Images != nil && patch.Tools == nil && patch.DeferredTools == nil {
		for _, t := range current.Tools {
			if _, ok := tool.Implementation(t).(defaultViewImage); ok {
				if _, explicit := patch.Capabilities.Tools["view_image"]; !explicit {
					if update.Capabilities.Tools == nil {
						update.Capabilities.Tools = map[string]bool{}
					}
					update.Capabilities.Tools["view_image"] = *patch.Images
				}
			}
		}
	}
	selectNames := func(names *[]string, catalog []string, selections *map[string]bool) error {
		if names == nil {
			return nil
		}
		next := make(map[string]bool, len(catalog))
		for _, name := range catalog {
			next[name] = false
		}
		for _, name := range *names {
			if _, ok := next[name]; !ok {
				return fmt.Errorf("unknown capability %q", name)
			}
			next[name] = true
		}
		*selections = next
		return nil
	}
	var tools, children []string
	for _, t := range current.Tools {
		tools = append(tools, t.Definition().Name)
	}
	for _, entry := range current.DeferredTools {
		tools = append(tools, entry.Tool.Definition().Name)
	}
	for _, attached := range sandboxMCPTools(current.MCPServers) {
		tools = append(tools, attached.Definition().Name)
	}
	for _, c := range current.Subagents {
		children = append(children, c.Name)
	}
	if patch.Tools != nil || patch.DeferredTools != nil {
		if err := patchToolSelections(current, agent.Capabilities().Tools, patch, &update, bindings); err != nil {
			return nil, err
		}
	}
	if patch.Skills != nil {
		selected, err := selectSkills(*patch.Skills, patch.Capabilities.Skills)
		if err != nil {
			return nil, err
		}
		update.ReplaceSkillSelections = true
		update.Capabilities.Skills = selected
	}
	if err := selectNames(patch.Subagents, children, &update.Capabilities.Subagents); err != nil {
		return nil, err
	}
	update.Capabilities.Merge(patch.Capabilities)
	if len(patch.Execution) > 0 {
		update.Execution = make(map[string]sdk.ToolExecutionUpdate, len(patch.Execution))
		for name, entry := range patch.Execution {
			if !slices.Contains(tools, name) {
				return nil, fmt.Errorf("unknown execution tool %q", name)
			}
			value := sdk.ToolExecutionUpdate{Timeout: entry.Timeout}
			if entry.Mode != nil {
				mode, ok := executionModes[*entry.Mode]
				if !ok {
					return nil, fmt.Errorf("invalid execution mode")
				}
				value.Mode = &mode
			}
			if entry.Lifetime != nil {
				if *entry.Lifetime != "run" && *entry.Lifetime != "session" {
					return nil, fmt.Errorf("invalid lifetime")
				}
				lifetime := ParseLifetime(*entry.Lifetime)
				value.Lifetime = &lifetime
			}
			update.Execution[name] = value
		}
	}
	if patch.SubagentLifetime != nil {
		value := ParseLifetime(*patch.SubagentLifetime)
		if *patch.SubagentLifetime != "run" && *patch.SubagentLifetime != "session" {
			return nil, fmt.Errorf("invalid subagent lifetime")
		}
		update.Parameters.SubagentLifetime = &value
	}
	if patch.Compaction != (agentrecipe.CompactionOverrides{}) {
		return nil, fmt.Errorf("runtime compaction changes require ReplaceCompaction, a complete policy replacement")
	}
	if patch.ReplaceCompaction != nil {
		settings := DefaultAgentConfig().Compaction
		settings.merge(*patch.ReplaceCompaction)
		if err := settings.validate(); err != nil {
			return nil, err
		}
		window := int64(0)
		if patch.Model.InputContextWindowTokens != nil {
			window = *patch.Model.InputContextWindowTokens
		}
		var identity model.Identity
		if update.Parameters.Model != nil {
			identity = model.IdentityOf(*update.Parameters.Model)
		}
		callback, err := BindCompaction(ctx, bindings, settings, window, identity)
		if err != nil {
			return nil, err
		}
		update.Callbacks.ManageContext = &callback
	}
	return agent.Update(ctx, update)
}

func validateAgentBindings(settings AgentConfig, cfg Bindings) error {
	for _, name := range configuredToolNames(settings) {
		if isBuiltinLoader(name) || name == model.ToolSearchName {
			if slices.ContainsFunc(settings.DeferredTools, func(entry agentrecipe.DeferredTool) bool { return entry.Name == name }) {
				return fmt.Errorf("%s cannot be deferred", name)
			}
		}
		if isBuiltinLoader(name) {
			continue
		}
		if _, err := BuildTool(name, cfg); err != nil {
			return err
		}
	}
	attachments, err := bindMCPServers(settings.MCPServers, cfg)
	if err != nil {
		return err
	}
	cfg.Tools = slices.Concat(cfg.Tools, sandboxMCPTools(attachments))
	for name, p := range settings.Execution {
		t, err := BuildTool(name, cfg)
		if err != nil {
			return err
		}
		if _, err = tool.WithExecution(t, p.options(name)); err != nil {
			return err
		}
	}
	return nil
}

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
	if err := settings.Model.requireDiscovery(client); err != nil {
		return nil, fmt.Errorf("%s: %w", entry.path, err)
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
			SystemPromptSections: slices.Clone(settings.SystemPromptSections),
			MaxModelCalls:        settings.Limits.MaxModelCalls, MaxConcurrentTools: settings.Limits.MaxConcurrentTools,
			ModelTimeout: settings.Limits.ModelTimeout, ToolTimeout: settings.Limits.ToolTimeout,
			SubagentLifetime:   ParseLifetime(settings.SubagentLifetime),
			RunEnd:             settings.RunEnd,
			ResumeOnChildReply: new(settings.ResumeOnChildReply),
		},
	}
	attachments, err := bindMCPServers(settings.MCPServers, b.config)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", entry.path, err)
	}
	for i := range attachments {
		server := &attachments[i]
		for j := range server.Tools {
			member := &server.Tools[j]
			if err := bindMCPExecution(&member.Tool, settings.Execution); err != nil {
				return nil, err
			}
		}
		for j := range server.Helpers {
			if err := bindMCPExecution(&server.Helpers[j], settings.Execution); err != nil {
				return nil, err
			}
		}
	}
	definition.MCPServers = attachments
	definition.ToolNamespaces = model.CloneToolNamespaces(settings.ToolNamespaces)
	bindings := b.config
	if bindings.Sandbox != nil {
		bindings.Sandbox, err = bindings.Sandbox.WithTools(sandboxMCPTools(attachments))
		if err != nil {
			return nil, err
		}
	}
	manage, err := BindCompaction(ctx, b.config, settings.Compaction, settings.Model.InputContextWindowTokens, model.IdentityOf(client))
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
	for _, name := range configuredToolNames(settings) {
		if isBuiltinLoader(name) {
			continue
		}
		if _, err := BuildTool(name, bindings); err != nil {
			return nil, err
		}
	}
	if definition.Capabilities.Tools == nil {
		definition.Capabilities.Tools = make(map[string]bool)
	}
	for _, name := range settings.Tools {
		if isBuiltinLoader(name) {
			if _, set := definition.Capabilities.Tools[name]; !set {
				definition.Capabilities.Tools[name] = capability.Permits(name, settings.Policy.Tools, b.config.sessionPolicy.Tools)
			}
		}
	}
	_, imageExplicit := settings.Capabilities.Tools["view_image"]
	deferredModes, err := deferredToolModes(settings.DeferredTools)
	if err != nil {
		return nil, err
	}
	for _, name := range toolNames {
		mode, deferred := deferredModes[name]
		if name == model.ToolSearchName && !deferred && !slices.Contains(settings.Tools, name) && !settings.Capabilities.Tools[name] {
			continue
		}
		if name == "execute_code" && b.config.Sandbox == nil && !slices.ContainsFunc(b.config.Tools, func(t tool.Tool) bool { return t.Definition().Name == name }) && !slices.Contains(settings.Tools, name) && !deferred {
			continue
		}
		if _, set := definition.Capabilities.Tools[name]; !set {
			definition.Capabilities.Tools[name] = (slices.Contains(settings.Tools, name) || deferred) && capability.Permits(name, settings.Policy.Tools, b.config.sessionPolicy.Tools)
		}
		selected, err := BuildTool(name, bindings)
		if err != nil {
			return nil, fmt.Errorf("%s: tool %q: %w", entry.path, name, err)
		}
		if name == "view_image" && !settings.toolsExplicit && !imageExplicit {
			selected = defaultViewImage{selected}
		}
		if policy, ok := settings.Execution[name]; ok || name == "bash" {
			options := tool.Execution(selected)
			if ok {
				options = policy.options(name)
			} else {
				options.ModelChoosesLifetime = true
			}
			selected, err = tool.WithExecution(selected, options)
			if err != nil {
				return nil, fmt.Errorf("%s: tool %q: %w", entry.path, name, err)
			}
		}
		if deferred {
			definition.DeferredTools = append(definition.DeferredTools, sdk.DeferredTool{Tool: selected, Mode: mode})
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
		allowed := capability.Permits(name, settings.Policy.Skills, b.config.sessionPolicy.Skills)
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
			definition.Capabilities.Subagents[name] = slices.Contains(settings.Subagents, name) && capability.Permits(name, settings.Policy.Subagents, b.config.sessionPolicy.Subagents)
		}
	}
	return definition, nil
}

func ParseLifetime(value string) work.Lifetime {
	if value == "run" {
		return work.RunLifetime
	}
	return work.SessionLifetime
}

// Providers returns compiled adapter names in lexical order.
func Providers() []string {
	return codeprovider.Names()
}

// SelectModel selects a model through the session registry without inference.
func SelectModel(ctx context.Context, selected ModelDefinition, clients *model.ClientSet) (model.Model, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	all := clients.All()
	if selected.Client == "" && len(all) == 1 {
		for name := range all {
			selected.Client = name
		}
	}
	client, ok := all[selected.Client]
	if !ok {
		return nil, fmt.Errorf("choose a registered client; %q is not registered", selected.Client)
	}
	kind := client.ProviderID()
	adapter, ok := codeprovider.Lookup(kind)
	if !ok {
		return nil, fmt.Errorf("provider %q is not compiled in", kind)
	}
	if err := selected.Discovery.Validate(); err != nil {
		return nil, err
	}
	if err := selected.validateReasoningFor(kind); err != nil {
		return nil, err
	}
	config, err := adapter.NewModelConfig(codeprovider.ModelSettings{
		ID:                       selected.ID,
		MaxOutputTokens:          selected.MaxOutputTokens,
		InputContextWindowTokens: selected.InputContextWindowTokens,
		Discovery:                selected.Discovery,
		ReasoningEffort:          selected.ReasoningEffort,
		Effort:                   selected.Effort,
		ThinkingLevel:            selected.ThinkingLevel,
		Options:                  selected.Options,
	})
	if err != nil {
		return nil, err
	}
	bound, err := clients.SelectModel(selected.Client, config)
	if err != nil {
		return nil, err
	}
	if err := selected.requireDiscovery(bound); err != nil {
		return nil, err
	}
	return bound, nil
}

// NewModelOptions returns an empty provider-specific options value for a compiled
// adapter. File adapters may populate it before passing it to SelectModel.
func NewModelOptions(providerID string) (any, error) {
	adapter, ok := codeprovider.Lookup(providerID)
	if !ok {
		return nil, fmt.Errorf("provider %q is not compiled in", providerID)
	}
	return adapter.NewModelOptions(), nil
}

// validateReasoning rejects controls belonging to a different provider.
func (d ModelDefinition) validateReasoningFor(selected string) error {
	if d.ReasoningEffort != "" && selected != "openai" && selected != "inception" && selected != "openrouter" {
		return fmt.Errorf("model.reasoning_effort is not supported by provider %q", selected)
	}
	if d.Effort != "" && selected != "anthropic" {
		return fmt.Errorf("model.effort is not supported by provider %q", selected)
	}
	if d.ThinkingLevel != "" && selected != "google" {
		return fmt.Errorf("model.thinking_level is not supported by provider %q", selected)
	}
	return nil
}

func (d ModelDefinition) requireDiscovery(resolved model.Model) error {
	if d.Discovery == model.ToolDiscoveryProvider && !model.HostedDeferredSearch(resolved) {
		return fmt.Errorf("model %q does not support provider tool discovery", d.ID)
	}
	if d.Discovery == model.ToolDiscoveryHybrid && !model.ToolLoadingCapabilitiesOf(resolved).HybridSearch {
		return fmt.Errorf("model %q does not support hybrid tool discovery", d.ID)
	}
	if d.Discovery == model.ToolDiscoveryClient && model.ToolHooksOf(resolved).Discovery != model.ToolDiscoveryClient {
		return fmt.Errorf("model %q is not configured for client tool discovery", d.ID)
	}
	return nil
}

func (d ModelDefinition) hasSelection() bool {
	return d.Discovery != "" || d.ID != "" || d.Client != "" || d.Options != nil || d.ReasoningEffort != "" || d.Effort != "" || d.ThinkingLevel != ""
}

// snapshotModelOptions copies declarative option values before calling a host
// resolver. Executable values and cyclic graphs are not configuration data.
func snapshotModelOptions(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	active := map[optionVisit]bool{}
	var copyValue func(reflect.Value) (reflect.Value, error)
	copyValue = func(v reflect.Value) (reflect.Value, error) {
		if !v.IsValid() {
			return v, nil
		}
		out := reflect.New(v.Type()).Elem()
		switch v.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice:
			if v.IsNil() {
				return out, nil
			}
			if v.Kind() == reflect.Slice && v.Len() == 0 {
				return reflect.MakeSlice(v.Type(), 0, 0), nil
			}
			key := optionVisit{v.Type(), v.Pointer()}
			if active[key] {
				return out, fmt.Errorf("model options contain a cycle")
			}
			active[key] = true
			defer delete(active, key)
		}
		switch v.Kind() {
		case reflect.Interface:
			if v.IsNil() {
				return out, nil
			}
			if v.Kind() == reflect.Slice && v.Len() == 0 {
				return reflect.MakeSlice(v.Type(), 0, 0), nil
			}
			item, err := copyValue(v.Elem())
			if err != nil {
				return out, err
			}
			out.Set(item)
		case reflect.Pointer:
			item, err := copyValue(v.Elem())
			if err != nil {
				return out, err
			}
			out.Set(reflect.New(v.Type().Elem()))
			out.Elem().Set(item)
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if !out.Field(i).CanSet() {
					return out, fmt.Errorf("model options contain unexported field %s", v.Type().Field(i).Name)
				}
				item, err := copyValue(v.Field(i))
				if err != nil {
					return out, err
				}
				out.Field(i).Set(item)
			}
		case reflect.Slice, reflect.Array:
			if v.Kind() == reflect.Slice {
				out = reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			}
			for i := 0; i < v.Len(); i++ {
				item, err := copyValue(v.Index(i))
				if err != nil {
					return out, err
				}
				out.Index(i).Set(item)
			}
		case reflect.Map:
			out = reflect.MakeMapWithSize(v.Type(), v.Len())
			it := v.MapRange()
			for it.Next() {
				key, err := copyValue(it.Key())
				if err != nil {
					return out, err
				}
				item, err := copyValue(it.Value())
				if err != nil {
					return out, err
				}
				out.SetMapIndex(key, item)
			}
		case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
			out.Set(v)
		default:
			return out, fmt.Errorf("unsupported model options type %s", v.Type())
		}
		return out, nil
	}
	out, err := copyValue(reflect.ValueOf(value))
	if err != nil {
		return nil, err
	}
	return out.Interface(), nil
}

type optionVisit struct {
	kind    reflect.Type
	pointer uintptr
}

// CredentialStore is the native keychain identity used by ZenLoop Code.
const CredentialStore = credential.KeychainStore("com.zenloop.api-keys")

// ClientDefinition configures one compiled provider connection without model settings.
type ClientDefinition struct {
	Provider   string
	BaseURL    string
	Connection provider.ConnectionConfig
}

type projectClient struct {
	model.Client
	definition ClientDefinition
}

// DefaultClientDefinitions returns environment-default clients for compiled providers.
func DefaultClientDefinitions() map[string]ClientDefinition {
	definitions := make(map[string]ClientDefinition)
	for _, name := range Providers() {
		definitions[name] = ClientDefinition{Provider: name, Connection: provider.EnvironmentConnection()}
	}
	return definitions
}

// ConfigureClients selects host clients or constructs an immutable project registry.
func ConfigureClients(cfg Bindings, project map[string]ClientDefinition) (Bindings, error) {
	if cfg.Clients == nil {
		if project == nil {
			project = DefaultClientDefinitions()
		}
		clients := make(map[string]model.Client, len(project))
		for name, d := range project {
			adapter, ok := codeprovider.Lookup(d.Provider)
			if !ok {
				return cfg, fmt.Errorf("client %q: provider %q is not compiled in", name, d.Provider)
			}
			d.Connection = projectConnection(d.Connection)
			client, err := adapter.NewClient(d.BaseURL, d.Connection)
			if err != nil {
				return cfg, fmt.Errorf("client %q: %w", name, err)
			}
			clients[name] = &projectClient{Client: client, definition: d}
		}
		var err error
		cfg.Clients, err = model.NewClientSet(clients)
		if err != nil {
			return cfg, err
		}
	}
	if hasGateway(cfg.Clients) && (cfg.Model != nil || cfg.ResolveModel != nil) {
		return cfg, errors.New("gateway mode requires built-in model binding")
	}
	return cfg, nil
}

func hasGateway(clients *model.ClientSet) bool {
	for _, client := range clients.All() {
		if p, ok := client.(*projectClient); ok && p.definition.Connection.Gateway != nil {
			return true
		}
		if p, ok := client.(interface {
			ConnectionConfig() provider.ConnectionConfig
		}); ok && p.ConnectionConfig().Gateway != nil {
			return true
		}
	}
	return false
}

// ValidateGatewayModels enforces registry binding for every reachable recipe.
func ValidateGatewayModels(d *sdk.Agent, clients *model.ClientSet, seen map[*sdk.Agent]bool) error {
	if d == nil || seen[d] {
		return nil
	}
	seen[d] = true
	if !clients.Owns(d.Parameters.Model) {
		return errors.New("gateway mode requires all models to be bound through the session client registry")
	}
	for _, child := range d.Subagents {
		if err := ValidateGatewayModels(child, clients, seen); err != nil {
			return err
		}
	}
	return nil
}

// RetainClients validates reload configuration and reuses the session registry.
// Host registries are retained by identity; project sources compare declarations only.
func RetainClients(current *model.ClientSet, host *model.ClientSet, definitions map[string]ClientDefinition) (*model.ClientSet, error) {
	if host != nil {
		if host != current {
			return nil, errors.New("clients cannot change during a session; start a new session")
		}
		return current, nil
	}
	if definitions == nil {
		definitions = DefaultClientDefinitions()
	}
	previous := current.All()
	if len(previous) != len(definitions) {
		return nil, errors.New("clients cannot change during a session; start a new session")
	}
	for name, d := range definitions {
		client, ok := previous[name].(*projectClient)
		if !ok || !sameClientDefinition(client.definition, d) {
			return nil, errors.New("clients cannot change during a session; start a new session")
		}
	}
	return current, nil
}

func sameClientDefinition(a, b ClientDefinition) bool {
	if a.Provider != b.Provider || a.BaseURL != b.BaseURL {
		return false
	}
	x, y := projectConnection(a.Connection), projectConnection(b.Connection)
	if x.Authenticate != nil || y.Authenticate != nil || x.Credential.Source != y.Credential.Source || x.Credential.Variable != y.Credential.Variable || x.Credential.Store != y.Credential.Store || x.Credential.Source == "callback" {
		return false
	}
	if x.Gateway == nil || y.Gateway == nil {
		return x.Gateway == nil && y.Gateway == nil
	}
	return x.Gateway.Authenticate == nil && y.Gateway.Authenticate == nil && x.Gateway.Credential.Source != "callback" && x.Gateway.URL == y.Gateway.URL && x.Gateway.Credential.Source == y.Gateway.Credential.Source && x.Gateway.Credential.Variable == y.Gateway.Credential.Variable && x.Gateway.Credential.Store == y.Gateway.Credential.Store
}

func projectConnection(c provider.ConnectionConfig) provider.ConnectionConfig {
	c = c.Clone()
	if c.Gateway != nil {
		if c.Gateway.Credential.Source == credential.Keychain && c.Gateway.Credential.Store == "" {
			c.Gateway.Credential.Store = CredentialStore
		}
		return c
	}
	if c.Authenticate == nil && c.Credential.IsZero() {
		return provider.EnvironmentConnection()
	}
	if c.Credential.Source == credential.Keychain && c.Credential.Store == "" {
		c.Credential.Store = CredentialStore
	}
	return c
}

type CompactionSettings struct {
	Enabled bool
	Config  compaction.Config
	Model   ModelDefinition
}

func (s *CompactionSettings) merge(o agentrecipe.CompactionOverrides) {
	assign(&s.Enabled, o.Enabled)
	assign(&s.Config.Images, o.Images)
	assign(&s.Config.InputWindowTokens, o.InputWindowTokens)
	assign(&s.Config.TargetTokens, o.TargetTokens)
	assign(&s.Config.KeepRecentMessages, o.KeepRecentMessages)
	assign(&s.Config.SummaryTokens, o.SummaryTokens)
	assign(&s.Config.MaxSummaryCalls, o.MaxSummaryCalls)
	assign(&s.Config.SummaryInputWindowTokens, o.SummaryInputWindowTokens)
	assign(&s.Config.Timeout, o.Timeout)
	assign(&s.Config.Prompt, o.Prompt)
	if o.Model.Client != nil && *o.Model.Client != s.Model.Client {
		s.Model.Options = nil
		s.Model.ReasoningEffort = ""
		s.Model.Effort = ""
		s.Model.ThinkingLevel = ""
	}
	assign(&s.Model.Client, o.Model.Client)
	assign(&s.Model.Discovery, o.Model.Discovery)
	assign(&s.Model.ReasoningEffort, o.Model.ReasoningEffort)
	assign(&s.Model.Effort, o.Model.Effort)
	assign(&s.Model.ThinkingLevel, o.Model.ThinkingLevel)
	assign(&s.Model.ID, o.Model.ID)
	assign(&s.Model.MaxOutputTokens, o.Model.MaxOutputTokens)
	assign(&s.Model.InputContextWindowTokens, o.Model.InputContextWindowTokens)
	if o.Model.Options != nil {
		s.Model.Options = o.Model.Options
	}
}

func (s CompactionSettings) validate() error {
	if err := s.Model.Discovery.Validate(); err != nil {
		return err
	}
	if !s.Enabled {
		return nil
	}
	validation := s.Config
	if validation.InputWindowTokens == 0 {
		validation.InputWindowTokens = math.MaxInt64 / 4
	}
	if _, err := compaction.New(validation); err != nil {
		return err
	}
	if s.Model.hasSelection() {
		if strings.TrimSpace(s.Model.ID) == "" || s.Model.InputContextWindowTokens < 0 || s.Model.MaxOutputTokens < 0 {
			return errors.New("compaction: separate model requires id and nonnegative input/output limits")
		}
	}
	return nil
}

func BindCompaction(ctx context.Context, cfg Bindings, settings CompactionSettings, configuredWindow int64, configuredModel model.Identity) (sdk.ManageContextCallback, error) {
	if cfg.ManageContext != nil {
		return cfg.ManageContext, nil
	}
	if !settings.Enabled {
		return nil, nil
	}
	selected := settings.Config
	selected.Logger = cfg.CompactionLogger
	if selected.Logger == nil {
		selected.Logger = cfg.Logger
	}
	if settings.Model.hasSelection() {
		definition := settings.Model
		options, err := snapshotModelOptions(definition.Options)
		if err != nil {
			return nil, err
		}
		definition.Options = options
		if definition.MaxOutputTokens == 0 {
			definition.MaxOutputTokens = 4096
		}
		selector := cfg.ResolveModel
		if selector == nil {
			selector = func(ctx context.Context, d ModelDefinition) (model.Model, error) {
				return SelectModel(ctx, d, cfg.Clients)
			}
		}
		client, err := selector(ctx, definition)
		if err != nil {
			return nil, fmt.Errorf("compaction model: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if client == nil {
			return nil, errors.New("compaction: resolve model callback returned nil")
		}
		if err := definition.requireDiscovery(client); err != nil {
			return nil, fmt.Errorf("compaction model: %w", err)
		}
		selected.Model = client
	}
	return func(c sdk.ContextManagementContext) error {
		effective := selected
		window := configuredWindow
		if window > 0 && configuredModel.Model != "" && model.IdentityOf(c.Agent.Parameters.Model) != configuredModel {
			window = 0
		}
		if err := resolveCompactionWindows(c, &effective, window, settings.Model.InputContextWindowTokens); err != nil {
			return err
		}
		helper, err := compaction.New(effective)
		if err != nil {
			return err
		}
		return helper.Compact(c)
	}, nil
}

func resolveCompactionWindows(c sdk.ContextManagementContext, effective *compaction.Config, configuredWindow, summaryWindow int64) error {
	var window int64
	if effective.InputWindowTokens == 0 {
		var err error
		window, err = compactionWindow(c, c.Agent.Parameters.Model, configuredWindow, "model.input_context_window_tokens or compaction.input_window_tokens")
		if err != nil {
			return err
		}
		effective.InputWindowTokens = window/5*4 + window%5*4/5
	}
	if effective.SummaryInputWindowTokens != 0 {
		return nil
	}
	if effective.Model != nil {
		var err error
		effective.SummaryInputWindowTokens, err = compactionWindow(c, effective.Model, summaryWindow, "compaction.model.input_context_window_tokens or compaction.summary_input_window_tokens")
		return err
	}
	if window == 0 {
		window, _ = modelInputWindow(c, c.Agent.Parameters.Model, configuredWindow)
		if err := c.Err(); err != nil {
			return err
		}
	}
	effective.SummaryInputWindowTokens = window
	return nil
}

func compactionWindow(c sdk.ContextManagementContext, m model.Model, explicit int64, overrides string) (int64, error) {
	window, lookupErr := modelInputWindow(c, m, explicit)
	if lookupErr == nil && window > 0 {
		return window, nil
	}
	id := model.IdentityOf(m)
	if lookupErr != nil {
		return 0, fmt.Errorf("compaction: input window for client %q, provider %q, model %q unavailable; set %s: %w", id.Client, id.Provider, id.Model, overrides, lookupErr)
	}
	return 0, fmt.Errorf("compaction: unknown input window for client %q, provider %q, model %q; set %s", id.Client, id.Provider, id.Model, overrides)
}

func modelInputWindow(c sdk.ContextManagementContext, m model.Model, explicit int64) (int64, error) {
	if explicit > 0 {
		return explicit, nil
	}
	if metadata, ok := m.(model.InputContextWindow); ok {
		ctx, cancel := context.WithTimeout(c, c.Agent.Parameters.ModelTimeout)
		defer cancel()
		return metadata.InputContextWindow(ctx)
	}
	return 0, nil
}
