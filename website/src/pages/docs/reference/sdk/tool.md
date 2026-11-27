---
layout: ../../../../layouts/Docs.astro
title: "sdk/tool API"
---

# sdk/tool API


Import `github.com/tfukaza/zenloop/sdk/tool`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/tool)

```go
package tool // import "github.com/tfukaza/zenloop/sdk/tool"

Package tool defines object-returning tools. Tools may be invoked concurrently;
applications own any synchronization around shared resources.

FUNCTIONS

func DecodeArguments(args json.RawMessage, dst any) error
    DecodeArguments decodes exactly one JSON object, rejecting unknown fields.

func PrepareArguments(t Tool, args json.RawMessage) (json.RawMessage, bool, error)
    PrepareArguments removes SDK scheduling fields without changing source
    bytes.

func Schema[T any]() (map[string]any, error)
    Schema derives an independently owned object schema from a Go type.

func Text(value string) json.RawMessage
    Text encodes a text result as a JSON object.

func TextSchema() map[string]any
    TextSchema returns an independently owned schema for TextResult.

func ValidateArguments(args json.RawMessage) error

TYPES

type ArgumentValidationError struct {
	ToolName string
	Issues   []ArgumentValidationIssue
}
    ArgumentValidationError reports failures against a registered tool's schema.
    Issues are sorted by path and message; they contain no validator-specific
    types.

func (e *ArgumentValidationError) Error() string

type ArgumentValidationIssue struct {
	Path    string
	Message string
}
    ArgumentValidationIssue identifies an invalid argument using a JSON Pointer.
    Path is "/" for errors concerning the complete argument object.

type Context struct {
	context.Context
	Agent     *agentctx.Agent
	CallID    string
	Resources *resource.FS
	Files     *workspace.FS
	Work      work.Controller
	IDs       wordid.Allocator
	// AllowTool restricts nested bridge catalogs and invocations. Nil uses the
	// bridge's configured host policy without an additional agent restriction.
	AllowTool func(string) bool
	// InvokeTool runs a configured bridge registry call through the invoking
	// agent's hooks and limits. Trusted bridges supply their own frozen registry.
	InvokeTool func(context.Context, *Registry, model.ToolCall) (Result, error)
	// ResolveTool supplies the invoking agent's frozen binding for schema and policy parity.
	ResolveTool func(string) (Tool, bool)
}
    Context carries cancellation, owned metadata, and session filesystem access.
    Files is session-owned: tools must not close it. Agent and its Session may
    be changed without affecting runtime state. CallID is the invocation's
    readable identity. IDs is a shared, concurrency-safe allocator for nested
    calls; use the execution context for cancellation.

func (c Context) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type Definition struct {
	Name                string              `json:"name"`
	Description         string              `json:"description"`
	DescriptionCallback DescriptionCallback `json:"-"`
	Parameters          map[string]any      `json:"parameters"`
	OutputSchema        map[string]any      `json:"output_schema"`
}
    Definition describes an executable tool. Schemas are snapshotted at
    registration; callback captures remain application-owned and shared across
    agents.

type DescriptionCallback func(DescriptionContext) (string, error)
    DescriptionCallback replaces static guidance before each model request.
    Empty output suppresses it. Callbacks must honor cancellation and
    synchronize shared captures; errors prevent generation. They run outside
    agent state locks.

type DescriptionContext struct {
	context.Context
	Agent *agentctx.Agent
	// AllowTool restricts tools advertised by nested bridges; nil preserves
	// their configured host catalog when no runtime agent owns the description.
	AllowTool func(string) bool
}
    DescriptionContext supplies an owned agent snapshot, including the upcoming
    turn's model in Agent.Parameters.Model. Agent may be nil outside an agent
    run.

func (c DescriptionContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type ExecutionConfigured interface {
	ExecutionOptions() ExecutionOptions
	PrepareArguments(json.RawMessage) (json.RawMessage, bool, error)
}
    ExecutionConfigured supplies optional immutable policy and argument
    preparation.

type ExecutionMode int
    ExecutionMode determines whether a model invocation waits or returns a
    handle.

const (
	ForegroundOnly ExecutionMode = iota
	BackgroundOnly
	ModelChoice
)
type ExecutionOptions struct {
	Mode     ExecutionMode
	Lifetime work.Lifetime
	Timeout  time.Duration
}
    ExecutionOptions freezes scheduling policy for a registered tool. Zero
    timeout inherits the invoking agent's ToolTimeout. Session lifetime is the
    default.

func Execution(t Tool) ExecutionOptions
    Execution returns a tool's policy; ordinary tools are foreground-only.

type PreparedCall struct {
	Tool       Tool
	Arguments  json.RawMessage
	Background bool
	Options    ExecutionOptions
}
    PreparedCall contains validated, implementation-facing invocation data.

type Registry struct {
	// Has unexported fields.
}
    Registry snapshots definitions and provides an immutable tool lookup.

func NewRegistry(tools []Tool) (*Registry, error)

func (r *Registry) Definitions() []Definition

func (r *Registry) HasDynamicDescriptions() bool
    HasDynamicDescriptions reports whether resolving descriptions invokes
    callbacks.

func (r *Registry) Invoke(ctx Context, call model.ToolCall) (Result, error)
    Invoke validates a foreground invocation and its result. Arguments and
    results are independently owned; tools must not mutate result bytes after
    returning.

func (r *Registry) Lookup(name string) (Tool, bool)

func (r *Registry) Names() []string
    Names returns registered tool names in registration order.

func (r *Registry) PrepareCall(call model.ToolCall) (PreparedCall, error)
    PrepareCall validates both the advertised and implementation-facing
    arguments.

func (r *Registry) ResolveDefinitions(ctx DescriptionContext) ([]model.ToolDefinition, error)
    ResolveDefinitions renders independently owned wire definitions in
    registration order. Each callback receives its own agent snapshot.
    Registration never invokes callbacks, and resolution does not change
    registry schemas or descriptions.

func (r *Registry) ValidateCall(call model.ToolCall) error
    ValidateCall checks the registered tool name and validates the original
    JSON argument object against its frozen schema. It does not modify or
    coerce data. It is safe for concurrent calls after successful registry
    construction.

type Result struct {
	Data    json.RawMessage     `json:"data"`
	Content []model.ContentPart `json:"content"`
}
    Result separates validated object data from optional model-facing content.
    Nil Content uses the JSON data envelope; an explicitly empty slice
    suppresses it. Callers transfer ownership of returned bytes and content to
    the executor.

func (r Result) Clone() Result
    Clone returns an independently owned result, preserving absent versus empty
    content.

type TextResult struct {
	Text string `json:"text"`
}
    TextResult is the conventional object returned by text-oriented tools.

type Tool interface {
	Definition() Definition
	Execute(Context, json.RawMessage) (Result, error)
}
    Tool implementations must honor context cancellation and permit concurrent
    Execute calls (or synchronize themselves). Definition must remain immutable.
    The harness passes Execute independently owned argument bytes for each call.

func Implementation(t Tool) Tool
    Implementation unwraps SDK metadata, validation, and scheduling decorators.
    The returned implementation remains shared and application-owned. Inspecting
    optional interfaces must not discard the original tool's schema or policy.

func Rebind(original, implementation Tool) (Tool, error)
    Rebind preserves the original frozen schema and execution policy while
    replacing its executable implementation. The result validates output against
    the original schema. Implementations and custom policy captures remain
    shared and immutable.

func WithExecution(t Tool, options ExecutionOptions) (Tool, error)
    WithExecution wraps a tool without changing its Execute method's arguments.
    ModelChoice supports a direct root object schema; root composition is
    rejected.
```
