// Package tool defines object-returning tools. Tools may be invoked concurrently;
// applications own any synchronization around shared resources.
package tool

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/tfukaza/zenloop/sdk/agentctx"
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
	WorkID    string // Set for background execution.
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

// SearchResult is the required data returned by a tool registered as tool_search.
// Tools contains up to MaxSearchMatches distinct, ordered canonical names.
// Return an empty slice to represent no matches.
type SearchResult struct {
	Tools []string `json:"tools"`
}

const MaxSearchMatches = 20

// Definition describes an executable tool. Schemas are snapshotted at registration;
// callback captures remain application-owned and shared across agents.
type Definition struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	Callbacks    Callbacks      `json:"-"`
	Parameters   map[string]any `json:"parameters"`
	OutputSchema map[string]any `json:"output_schema"`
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

// Clients returns the invoking agent's immutable provider client registry.
func (c DescriptionContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// Clients returns the invoking agent's immutable provider client registry.
func (c Context) Clients() *model.ClientSet { return c.Agent.Clients() }

// Result separates validated object data from optional model-facing content.
// Nil Content uses the JSON data envelope; an explicitly empty slice suppresses it.
// Callers transfer ownership of returned bytes and content to the executor.
type Result struct {
	Data    json.RawMessage     `json:"data"`
	Content []model.ContentPart `json:"content"`
}

// Clone returns an independently owned result, preserving absent versus empty content.
func (r Result) Clone() Result {
	r.Data = slices.Clone(r.Data)
	r.Content = slices.Clone(r.Content)
	return r
}

// TextResult is the conventional object returned by text-oriented tools.
type TextResult struct {
	Text string `json:"text"`
}

// Text encodes a text result as a JSON object.
func Text(value string) json.RawMessage { b, _ := json.Marshal(TextResult{value}); return b }

// TextSchema returns an independently owned schema for TextResult.
func TextSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}, "additionalProperties": false}
}
