// Package tool defines object-returning tools. Tools may be invoked concurrently;
// applications own any synchronization around shared resources.
package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/jsonsnapshot"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/wordid"
	"github.com/tfukaza/zenloop/sdk/work"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// Context carries cancellation, owned metadata, and session filesystem access.
// Files is session-owned: tools must not close it. Agent and its Session may be
// changed without affecting runtime state. CallID is the invocation's readable identity. IDs is a shared, concurrency-safe
// allocator for nested calls; use the execution context for cancellation.
type Context struct {
	context.Context
	Agent     *agentctx.Agent
	CallID    string
	Resources *resource.FS
	Files     *workspace.FS
	// DiskSkills records assigned disk-backed resource sources for worker handoff.
	DiskSkills map[string]string
	Work       work.Controller
	IDs        wordid.Allocator
	// AllowTool restricts nested bridge catalogs and invocations. Nil uses the
	// bridge's configured host policy without an additional agent restriction.
	AllowTool func(string) bool
	// InvokeTool runs a configured bridge registry call through the invoking
	// agent's hooks and limits. Trusted bridges supply their own frozen registry.
	InvokeTool func(context.Context, *Registry, model.ToolCall) (Result, error)
	// ResolveTool supplies the invoking agent's frozen binding for schema and policy parity.
	ResolveTool func(string) (Tool, bool)
}

// Definition describes an executable tool. Schemas are snapshotted at registration;
// callback captures remain application-owned and shared across agents.
type Definition struct {
	Name                string              `json:"name"`
	Description         string              `json:"description"`
	DescriptionCallback DescriptionCallback `json:"-"`
	Parameters          map[string]any      `json:"parameters"`
	OutputSchema        map[string]any      `json:"output_schema"`
}

// DescriptionContext supplies an owned agent snapshot, including the upcoming
// turn's model in Agent.Parameters.Model. Agent may be nil outside an agent run.
type DescriptionContext struct {
	context.Context
	Agent *agentctx.Agent
	// AllowTool restricts tools advertised by nested bridges; nil preserves
	// their configured host catalog when no runtime agent owns the description.
	AllowTool func(string) bool
}

// ErrToolHidden tells Registry.ResolveDefinitions to omit a tool from its result.
// The implementation must independently enforce any execution restrictions.
var ErrToolHidden = errors.New("tool hidden")

// DescriptionCallback replaces static guidance before each model request. Empty
// output suppresses it. Callbacks must honor cancellation and synchronize shared
// captures; errors prevent generation. They run outside agent state locks.
type DescriptionCallback func(DescriptionContext) (string, error)

// Tool implementations must honor context cancellation and permit concurrent
// Execute calls (or synchronize themselves). Definition must remain immutable.
// The harness passes Execute independently owned argument bytes for each call.
type Tool interface {
	Definition() Definition
	Execute(Context, json.RawMessage) (Result, error)
}

// Implementation unwraps SDK metadata, validation, and scheduling decorators.
// The returned implementation remains shared and application-owned. Inspecting
// optional interfaces must not discard the original tool's schema or policy.
func Implementation(t Tool) Tool {
	for {
		switch v := t.(type) {
		case resultTool:
			t = v.inner
		case executionTool:
			t = v.inner
		case executionBaseTool:
			t = v.inner
		case reboundTool:
			t = v.implementation
		default:
			return t
		}
	}
}

// DecodeArguments decodes exactly one JSON object, rejecting unknown fields.
func DecodeArguments(args json.RawMessage, dst any) error {
	object := bytes.TrimLeft(args, " \t\r\n")
	if len(object) == 0 || object[0] != '{' {
		return fmt.Errorf("arguments must be a valid JSON object")
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if len(bytes.Trim(args[d.InputOffset():], " \t\r\n")) != 0 {
		return fmt.Errorf("arguments must contain exactly one JSON object")
	}
	return nil
}

func ValidateArguments(args json.RawMessage) error {
	b := bytes.TrimSpace(args)
	if len(b) == 0 || b[0] != '{' || !json.Valid(b) {
		return fmt.Errorf("arguments must be a valid JSON object")
	}
	return nil
}

var validName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)

// Registry snapshots definitions and provides an immutable tool lookup.
type Registry struct {
	tools   map[string]Tool
	defs    []Definition
	schemas map[string]*jsonschema.Schema
}

func NewRegistry(tools []Tool) (*Registry, error) {
	r := &Registry{tools: make(map[string]Tool, len(tools)), schemas: make(map[string]*jsonschema.Schema, len(tools))}
	for _, t := range tools {
		registered, err := register(t)
		if err != nil {
			return nil, err
		}
		name := registered.spec.Name
		if _, exists := r.tools[name]; exists {
			return nil, fmt.Errorf("duplicate tool %q", name)
		}
		r.tools[name] = registered
		r.schemas[name] = registered.input
		r.defs = append(r.defs, registered.spec)
	}
	return r, nil
}

func (r *Registry) Lookup(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// Names returns registered tool names in registration order.
func (r *Registry) Names() []string {
	names := make([]string, len(r.defs))
	for i, d := range r.defs {
		names[i] = d.Name
	}
	return names
}

// HasDynamicDescriptions reports whether resolving descriptions invokes callbacks.
func (r *Registry) HasDynamicDescriptions() bool {
	for _, d := range r.defs {
		if d.DescriptionCallback != nil {
			return true
		}
	}
	return false
}

func (r *Registry) Definitions() []Definition {
	// Return owned schemas so callers cannot mutate the registry.
	if len(r.defs) == 0 {
		return nil
	}
	defs := append([]Definition(nil), r.defs...)
	for i := range defs {
		defs[i] = cloneDefinition(defs[i])
	}
	return defs
}

func cloneDefinition(d Definition) Definition {
	d.Parameters = jsonsnapshot.Object(d.Parameters)
	d.OutputSchema = jsonsnapshot.Object(d.OutputSchema)
	return d
}

// ResolveDefinitions renders independently owned wire definitions in registration
// order. Each callback receives its own agent snapshot. Registration never invokes
// callbacks, and resolution does not change registry schemas or descriptions.
func (r *Registry) ResolveDefinitions(ctx DescriptionContext) ([]model.ToolDefinition, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defs := r.Definitions()
	resolved := make([]model.ToolDefinition, 0, len(defs))
	for _, d := range defs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if d.DescriptionCallback != nil {
			c := ctx
			c.Agent = ctx.Agent.Clone()
			text, err := d.DescriptionCallback(c)
			if errors.Is(err, ErrToolHidden) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("tool %q description callback: %w", d.Name, err)
			}
			d.Description = text
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		definition, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: d.Name, Description: d.Description, Parameters: d.Parameters, OutputSchema: d.OutputSchema})
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, definition)
	}
	if len(resolved) == 0 {
		return nil, nil
	}
	return resolved, nil
}

// Clients returns the invoking agent's immutable provider client registry.
func (c DescriptionContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// Clients returns the invoking agent's immutable provider client registry.
func (c Context) Clients() *model.ClientSet { return c.Agent.Clients() }
