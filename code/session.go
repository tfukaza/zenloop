// Package code binds typed coding-agent configuration without loading files.
package code

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
)

// ResolveModelCallback optionally overrides harness model selection without inference.
// It must honor cancellation. Returned model implementations remain application-
// owned and must satisfy model.Model's concurrent-use contract.
type ResolveModelCallback func(context.Context, ModelDefinition) (model.Model, error)

// Bindings supplies host-owned implementations without reading configuration files.
// RootOverrides affect only the root; named children inherit Config.Defaults.
type Bindings struct {
	MCP           MCPCatalog
	Tracing       *tracing.Provider
	Logger        *slog.Logger
	sessionPolicy sdk.CapabilityPolicy
	// ManageContext overrides configured compaction. Nil selects the built-in policy.
	ManageContext sdk.ManageContextCallback
	// CompactionLogger routes the built-in helper's logs; nil uses slog.Default().
	CompactionLogger *slog.Logger
	// Clients overrides project clients. The selected registry is
	// immutable for the session; credential values may rotate between requests.
	Clients *model.ClientSet

	// Sandbox selects host-owned command isolation, shared across definitions
	// and reloads. Nil keeps host shell execution; Zenloop itself stays in-process.
	Sandbox       *sandbox.Executor
	WorkingDir    string
	TranscriptDir string
	QueueLimits   sdk.QueueLimits
	WorkLimits    sdk.WorkLimits
	Docs          fs.FS
	Skills        []skill.Definition
	Tools         []tool.Tool
	Messaging     messaging.Broker
	RootOverrides AgentConfigUpdate
	Model         model.Model          // Optional Go override for the root model.
	ResolveModel  ResolveModelCallback // Nil selects the compiled provider adapters.
	Subagents     []*sdk.Agent         // Compiled root helpers, retained on reload.
}

// Config is a file-independent coding-session recipe. BindSession snapshots it.
type Config struct {
	MCP      MCPConfig
	Session  SessionSettings
	Defaults AgentConfigUpdate
	Root     AgentConfigUpdate
	Agents   map[string]AgentConfigUpdate
	Skills   []skill.Definition
	Clients  map[string]ClientDefinition
}

// SessionSettings contains construction-time resource settings.
type SessionSettings struct {
	Policy      sdk.CapabilityPolicy
	QueueLimits sdk.QueueLimits
	WorkLimits  sdk.WorkLimits
	Delivery    sdk.DeliveryConfig
}

type fileAgent struct {
	path     string
	settings AgentConfig
}

// SessionSetup separates the bound root definition from session-wide settings.
type SessionSetup struct {
	Config sdk.SessionConfig
	Root   *sdk.Agent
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
	baseline, err := ResolveAgentConfig(DefaultAgentConfig(), document.Defaults)
	if err != nil {
		return SessionSetup{}, err
	}
	rootSettings, err := ResolveAgentConfig(baseline, document.Root, cfg.RootOverrides)
	if err != nil {
		return SessionSetup{}, err
	}
	mcpAgentDefaults(&rootSettings, cfg)
	agents := make(map[string]fileAgent, len(document.Agents))
	for name, override := range document.Agents {
		override.Name = &name
		childDefaults := baseline
		childDefaults.OutputSchema = nil
		settings, err := ResolveAgentConfig(childDefaults, override)
		if err != nil {
			return SessionSetup{}, fmt.Errorf("agent %s: %w", name, err)
		}
		mcpAgentDefaults(&settings, cfg)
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
	binder := newGraphBinder(cfg, agents, skills)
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
	return SessionSetup{Root: root, Config: sdk.SessionConfig{Tracing: cfg.Tracing, Logger: cfg.Logger, WorkingDir: cfg.WorkingDir, TranscriptDir: transcripts, QueueLimits: document.Session.QueueLimits, WorkLimits: document.Session.WorkLimits, Delivery: document.Session.Delivery, Policy: document.Session.Policy, Messaging: cfg.Messaging}}, nil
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

// ApplyAgentConfig binds a typed patch and queues it without reading files.
func ApplyAgentConfig(ctx context.Context, agent *sdk.Session, patch AgentConfigUpdate, bindings Bindings) (*sdk.OperationHandle, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if agent == nil {
		return nil, fmt.Errorf("agent is required")
	}
	if bindings.Clients == nil {
		bindings.Clients = agent.Clients()
	} else if bindings.Clients != agent.Clients() {
		return nil, fmt.Errorf("clients cannot change during a session")
	}
	update := sdk.AgentUpdate{Name: patch.Name, Description: patch.Description, OutputSchema: patch.OutputSchema, Capabilities: patch.Capabilities, Policy: patch.Policy}
	update.Parameters = sdk.AgentParametersUpdate{Images: patch.Images, SystemPrompt: patch.SystemPrompt, DeleteOnTaskEnd: patch.DeleteOnTaskEnd, MaxModelCalls: patch.Limits.MaxModelCalls, MaxConcurrentTools: patch.Limits.MaxConcurrentTools, ModelTimeout: patch.Limits.ModelTimeout, ToolTimeout: patch.Limits.ToolTimeout}
	if patch.Model.Client != nil || patch.Model.ID != nil {
		if patch.Model.Client == nil || patch.Model.ID == nil || *patch.Model.Client == "" || *patch.Model.ID == "" {
			return nil, fmt.Errorf("model updates require complete client and id")
		}
		selected := ModelDefinition{}
		assign(&selected.Client, patch.Model.Client)
		assign(&selected.ID, patch.Model.ID)
		assign(&selected.ReasoningEffort, patch.Model.ReasoningEffort)
		assign(&selected.Effort, patch.Model.Effort)
		assign(&selected.ThinkingLevel, patch.Model.ThinkingLevel)
		assign(&selected.MaxOutputTokens, patch.Model.MaxOutputTokens)
		assign(&selected.InputContextWindowTokens, patch.Model.InputContextWindowTokens)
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
		update.Parameters.Model = &client
	} else if patch.Model.ReasoningEffort != nil || patch.Model.Effort != nil || patch.Model.ThinkingLevel != nil || patch.Model.MaxOutputTokens != nil || patch.Model.InputContextWindowTokens != nil || patch.Model.Options != nil {
		return nil, fmt.Errorf("model updates require a complete client and id selection")
	}

	current := agent.Definition()
	if _, explicit := patch.Capabilities.Tools["view_image"]; explicit && patch.Tools == nil && patch.DeferredTools == nil {
		next := slices.Clone(current.Tools)
		for i, t := range next {
			if _, ok := tool.Implementation(t).(defaultViewImage); ok {
				replacement, err := tool.Rebind(t, builtin.ViewImage{})
				if err != nil {
					return nil, err
				}
				next[i] = replacement
			}
		}
		update.Tools = &next
	}

	update.Capabilities = mergeCapabilities(sdk.CapabilityUpdate{}, patch.Capabilities)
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
	var tools, skills, children []string
	for _, t := range append(slices.Clone(current.Tools), current.DeferredTools...) {
		tools = append(tools, t.Definition().Name)
	}
	for _, s := range current.Skills {
		skills = append(skills, s.Name)
	}
	for _, c := range current.Subagents {
		children = append(children, c.Name)
	}
	if patch.Tools != nil || patch.DeferredTools != nil {
		if err := patchToolSelections(current, agent.Capabilities().Tools, patch, &update); err != nil {
			return nil, err
		}
	}
	if err := selectNames(patch.Skills, skills, &update.Capabilities.Skills); err != nil {
		return nil, err
	}
	if err := selectNames(patch.Subagents, children, &update.Capabilities.Subagents); err != nil {
		return nil, err
	}
	update.Capabilities = mergeCapabilities(update.Capabilities, patch.Capabilities)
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
				if *entry.Lifetime != "task" && *entry.Lifetime != "session" {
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
		if *patch.SubagentLifetime != "task" && *patch.SubagentLifetime != "session" {
			return nil, fmt.Errorf("invalid subagent lifetime")
		}
		update.Parameters.SubagentLifetime = &value
	}
	if patch.Compaction != (CompactionOverrides{}) {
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
		callback, err := BindCompaction(ctx, bindings, settings, window)
		if err != nil {
			return nil, err
		}
		update.Callbacks.ManageContext = &callback
	}
	return agent.Update(ctx, update)
}

func validateAgentBindings(settings AgentConfig, cfg Bindings) error {
	for _, name := range append(slices.Clone(settings.Tools), settings.DeferredTools...) {
		if isDiscoveryTool(name) {
			if slices.Contains(settings.DeferredTools, name) {
				return fmt.Errorf("%s cannot be deferred", name)
			}
			continue
		}
		if _, err := BuildTool(name, cfg); err != nil {
			return err
		}
	}
	for name, p := range settings.Execution {
		t, err := BuildTool(name, cfg)
		if err != nil {
			return err
		}
		if _, err = tool.WithExecution(t, tool.ExecutionOptions{Mode: executionModes[p.Mode], Lifetime: ParseLifetime(p.Lifetime), Timeout: p.Timeout}); err != nil {
			return err
		}
	}
	return nil
}
