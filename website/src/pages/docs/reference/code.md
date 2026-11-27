---
layout: ../../../layouts/Docs.astro
title: "code API"
---

# code API


Import `github.com/tfukaza/zenloop/code`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/code)

```go
package code // import "github.com/tfukaza/zenloop/code"

Package code supplies coding-harness configuration and file discovery. Provider
implementations are supplied by the application.

Package code binds typed coding-agent configuration without loading files.

CONSTANTS

const DefaultSystemPrompt = `You are Zenloop, a coding agent.
Focus on implementing, debugging, reviewing, and explaining code.
Inspect relevant code and project instructions before making changes.
Make the smallest clear change that satisfies the user's request.
Avoid unrelated changes and unrequested features.
Use available tools and run relevant checks when practical.
Report what changed, what you verified, and any remaining limitations.`
    DefaultSystemPrompt is the base guidance for the Zenloop coding agent.


FUNCTIONS

func ApplyAgentConfig(ctx context.Context, agent *sdk.Session, patch AgentConfigUpdate, bindings Bindings) (*sdk.OperationHandle, error)
    ApplyAgentConfig binds a typed patch and queues it without reading files.

func BindCompaction(ctx context.Context, cfg Bindings, settings CompactionSettings, configuredWindow int64) (sdk.ManageContextCallback, error)
func BuildTool(name string, cfg Bindings) (tool.Tool, error)
func DefaultClientDefinitions() map[string]ClientDefinition
    DefaultClientDefinitions returns environment-default clients for compiled
    providers.

func NewModelOptions(provider string) (any, error)
    NewModelOptions returns an empty provider-specific options value for
    a compiled adapter. File adapters may populate it before passing it to
    SelectModel.

func ParseLifetime(value string) work.Lifetime
func Providers() []string
    Providers returns compiled adapter names in lexical order.

func RetainClients(current *model.ClientSet, host *model.ClientSet, definitions map[string]ClientDefinition) (*model.ClientSet, error)
    RetainClients validates reload configuration and reuses the session
    registry. Host registries are retained by identity; project sources compare
    declarations only.

func SelectModel(ctx context.Context, selected ModelDefinition, clients *model.ClientSet) (model.Model, error)
    SelectModel selects a model through the session registry without inference.

func ToolNames() []string
    ToolNames returns an owned, sorted list of selectable harness tools.
    Listing does not construct tools, read configuration, or start resources.

func ValidateGatewayModels(d *sdk.Agent, clients *model.ClientSet, seen map[*sdk.Agent]bool) error
    ValidateGatewayModels enforces registry binding for every reachable recipe.


TYPES

type AgentConfig struct {
	Images bool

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
	// Has unexported fields.
}

func DefaultAgentConfig() AgentConfig

func ResolveAgentConfig(base AgentConfig, overrides ...AgentConfigUpdate) (AgentConfig, error)

type AgentConfigUpdate struct {
	Images *bool `yaml:"images"`
	// ReplaceCompaction explicitly replaces the complete runtime compaction policy.
	ReplaceCompaction *CompactionOverrides  `yaml:"-"`
	Policy            *sdk.CapabilityPolicy `yaml:"policy"`
	Capabilities      sdk.CapabilityUpdate  `yaml:"capabilities"`
	// OutputSchema replaces this agent's result schema; it is not inherited by children.
	OutputSchema     *map[string]any               `yaml:"output_schema"`
	DeleteOnTaskEnd  *bool                         `yaml:"delete_on_task_end"`
	Name             *string                       `yaml:"name"`
	Description      *string                       `yaml:"description"`
	Model            ModelOverrides                `yaml:"model"`
	SystemPrompt     *string                       `yaml:"system_prompt"`
	DeferredTools    *[]string                     `yaml:"deferred_tools"`
	Tools            *[]string                     `yaml:"tools"`
	Skills           *[]string                     `yaml:"skills"`
	Subagents        *[]string                     `yaml:"subagents"`
	Limits           LimitsOverrides               `yaml:"limits"`
	Execution        map[string]ExecutionOverrides `yaml:"execution"`
	SubagentLifetime *string                       `yaml:"subagent_lifetime"`
	Compaction       CompactionOverrides           `yaml:"compaction"`
}
    AgentConfigUpdate distinguishes omitted settings from explicitly supplied
    values. Supplied lists replace inherited lists, and nested model/limit
    fields merge. SystemPrompt is a root-config field; Markdown agent bodies
    provide child prompts.

type Bindings struct {
	MCP     MCPCatalog
	Tracing *tracing.Provider
	Logger  *slog.Logger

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
	// Has unexported fields.
}
    Bindings supplies host-owned implementations without reading configuration
    files. RootOverrides affect only the root; named children inherit
    Config.Defaults.

func ConfigureClients(cfg Bindings, project map[string]ClientDefinition) (Bindings, error)
    ConfigureClients selects host clients or constructs an immutable project
    registry.

type ClientDefinition struct {
	Provider   string
	BaseURL    string
	Connection provider.ConnectionConfig
}
    ClientDefinition configures one compiled provider connection without model
    settings.

type CompactionOverrides struct {
	Images                   *bool          `yaml:"images"`
	Enabled                  *bool          `yaml:"enabled"`
	InputWindowTokens        *int64         `yaml:"input_window_tokens"`
	TargetTokens             *int64         `yaml:"target_tokens"`
	KeepRecentMessages       *int           `yaml:"keep_recent_messages"`
	SummaryTokens            *int64         `yaml:"summary_tokens"`
	MaxSummaryCalls          *int           `yaml:"max_summary_calls"`
	SummaryInputWindowTokens *int64         `yaml:"summary_input_window_tokens"`
	Timeout                  *time.Duration `yaml:"timeout"`
	Prompt                   *string        `yaml:"prompt"`
	Model                    ModelOverrides `yaml:"model"`
}
    CompactionOverrides patches individual optional policy settings. Model
    fields select a separate summarizer; omission uses the active agent model.

type CompactionSettings struct {
	Enabled bool
	Config  compaction.Config
	Model   ModelDefinition
}

type Config struct {
	MCP      MCPConfig
	Session  SessionSettings
	Defaults AgentConfigUpdate
	Root     AgentConfigUpdate
	Agents   map[string]AgentConfigUpdate
	Skills   []skill.Definition
	Clients  map[string]ClientDefinition
}
    Config is a file-independent coding-session recipe. BindSession snapshots
    it.

type ExecutionDefinition struct {
	Mode     string
	Lifetime string
	Timeout  time.Duration
}
    ExecutionDefinition contains a resolved tool execution policy.

type ExecutionOverrides struct {
	Mode     *string        `yaml:"mode"`
	Lifetime *string        `yaml:"lifetime"`
	Timeout  *time.Duration `yaml:"timeout"`
}
    ExecutionOverrides patches execution policy fields for one named built-in
    tool.

type LimitsDefinition struct {
	MaxModelCalls      int
	MaxConcurrentTools int
	ModelTimeout       time.Duration
	ToolTimeout        time.Duration
}
    LimitsDefinition contains positive execution limits and timeouts.

type LimitsOverrides struct {
	MaxModelCalls      *int           `yaml:"max_model_calls"`
	MaxConcurrentTools *int           `yaml:"max_concurrent_tools"`
	ModelTimeout       *time.Duration `yaml:"model_timeout"`
	ToolTimeout        *time.Duration `yaml:"tool_timeout"`
}
    LimitsOverrides supplies individual execution limits. Durations use Go
    syntax.

type MCPCatalog interface {
	Tools() []tool.Tool
	Descriptions() map[string]string
}
    MCPCatalog is a connected host-owned catalog. Close it after dependent
    sessions finish.

type MCPConfig struct {
	Servers map[string]MCPServerConfig `yaml:"servers"`
}
    MCPConfig contains construction-time server configuration; reload does not
    reconnect it.

type MCPServerConfig struct {
	Command     string            `yaml:"command"`
	Args        []string          `yaml:"args"`
	Env         map[string]string `yaml:"env"`
	Cwd         string            `yaml:"cwd"`
	URL         string            `yaml:"url"`
	Headers     map[string]string `yaml:"headers"`
	Description string            `yaml:"description"`
}
    MCPServerConfig describes an external server without importing an MCP
    adapter.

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
    ModelDefinition describes model selection without owning a provider client.

type ModelOverrides struct {
	ReasoningEffort          *string `yaml:"reasoning_effort"`
	Effort                   *string `yaml:"effort"`
	ThinkingLevel            *string `yaml:"thinking_level"`
	Options                  any     `yaml:"options"`
	Client                   *string `yaml:"client"`
	ID                       *string `yaml:"id"`
	MaxOutputTokens          *int    `yaml:"max_output_tokens"`
	InputContextWindowTokens *int64  `yaml:"input_context_window_tokens"`
}
    ModelOverrides supplies individual model fields without replacing their
    siblings.

type ResolveModelCallback func(context.Context, ModelDefinition) (model.Model, error)
    ResolveModelCallback optionally overrides harness model selection without
    inference. It must honor cancellation. Returned model implementations remain
    application- owned and must satisfy model.Model's concurrent-use contract.

type SessionSettings struct {
	Policy      sdk.CapabilityPolicy
	QueueLimits sdk.QueueLimits
	WorkLimits  sdk.WorkLimits
	Delivery    sdk.DeliveryConfig
}
    SessionSettings contains construction-time resource settings.

type SessionSetup struct {
	Config sdk.SessionConfig
	Root   *sdk.Agent
}
    SessionSetup separates the bound root definition from session-wide settings.

func BindSession(ctx context.Context, document Config, cfg Bindings) (SessionSetup, error)
    BindSession validates and binds Go configuration without reading files or
    inference.
```
