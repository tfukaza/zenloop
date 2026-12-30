package model

import (
	"context"
	"errors"
	"slices"
)

// ToolLoadingCapabilities describes the tool protocols enabled on a selected model.
type ToolLoadingCapabilities struct {
	InlineUpdates       bool
	ClientSearch        bool
	RetainToolExposures bool
}

// ClientSearchToolName is the SDK-declared search tool that a ClientSearch model
// runs as client-side retrieval. Its results return definitions in SchemaTools.
const ClientSearchToolName = "search_tools"

// ToolSessionBinding is an adapter's immutable tool protocol for one session.
// An empty key leaves the session unbound. The SDK compares values for the same
// key without interpreting them.
type ToolSessionBinding struct {
	Key, Value string
}

// ToolHooks describes optional, model-scoped tool protocol callbacks. Hooks
// must be safe for concurrent use and must not perform I/O or change history.
type ToolHooks struct {
	ValidateProviderMCP func([]ProviderMCP) error
	// HostedDeferredSearch reports whether the provider owns deferred discovery.
	HostedDeferredSearch func() bool
	ValidateToolSession  func() (ToolSessionBinding, error)
	ProjectToolRequest   func(context.Context, Request) (ToolRequestProjection, error)
}

// ToolRequestProjection is the provider's immutable request for counting and
// generation. A prefix restart applies immediately before the response. Carried
// tools are exposures made callable in that new prefix.
type ToolRequestProjection struct {
	Request         Request
	RestartedPrefix bool
	CarriedTools    List[ToolDefinition]
}

// ToolHooksOf returns the callbacks advertised by the selected model, if any.
func ToolHooksOf(m Model) ToolHooks {
	if p, ok := m.(interface{ ToolHooks() ToolHooks }); ok {
		return p.ToolHooks()
	}
	return ToolHooks{}
}

// HostedDeferredSearch reports whether the model delegates discovery to its provider.
func HostedDeferredSearch(m Model) bool {
	hook := ToolHooksOf(m).HostedDeferredSearch
	return hook != nil && hook()
}

// ErrToolExposureResetUnsafe means that a required native exchange cannot be rebased.
var ErrToolExposureResetUnsafe = errors.New("required tool exposure cannot be reset")

// ToolLoadingCapabilitiesOf queries a model without requiring custom models to implement it.
func ToolLoadingCapabilitiesOf(m Model) ToolLoadingCapabilities {
	if p, ok := m.(interface {
		ToolLoadingCapabilities() ToolLoadingCapabilities
	}); ok {
		return p.ToolLoadingCapabilities()
	}
	return ToolLoadingCapabilities{}
}

// ToolUpdate inserts or replaces definitions immediately before a retained message index.
// BeforeMessage may equal the retained message count to append before request-only input.
type ToolUpdate struct {
	BeforeMessage int
	Added         List[ToolDefinition]
	Removed       List[string]
}

// ToolExposure identifies a retrieved schema and its position after the exchange
// that exposed it. Baseline exposures can be declared directly after compaction.
type ToolExposure struct {
	BeforeMessage int
	Definition    ToolDefinition
	Baseline      bool
}

// Equal compares the position and ordered definitions of two updates.
func (u ToolUpdate) Equal(other ToolUpdate) bool {
	return u.BeforeMessage == other.BeforeMessage && slices.Equal(u.Added.values, other.Added.values) && slices.Equal(u.Removed.values, other.Removed.values)
}
