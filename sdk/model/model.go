// Package model defines the vendor-independent, non-streaming model boundary.
package model

import (
	"context"
	"encoding/json"
)

// Model implementations must permit concurrent Generate calls and treat requests
// as read-only. Conversation state belongs to the caller, not the model.
// Generate transfers ownership of mutable response fields to the caller; an
// implementation must not subsequently mutate or reuse their backing storage.
type Model interface {
	// ModelID returns the stable configured identifier without I/O. It must be
	// safe for concurrent use; wrappers forward the underlying model's ID.
	ModelID() string
	Generate(context.Context, Request) (Response, error)
}

// InputContextWindow is an optional model capability reporting usable input
// tokens without I/O. Shared context windows must already reserve model output;
// zero means unknown. It does not enable any context-management policy.
type InputContextWindow interface {
	InputContextWindow() int64
}

// ContextResetter prepares retained messages for a new conversation prefix.
// Implementations clone mutable fields, remove invalidated native reasoning,
// preserve visible text/tool relationships, and reject unsupported resets.
// The caller must explicitly opt into this lossy operation; ordinary replay is unaffected.
type ContextResetter interface {
	ResetContext(context.Context, []Message) ([]Message, error)
}

type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
	Tool      Role = "tool"
)

type Response struct {
	InputTokenCount *TokenCount
	Message         Message
	StopReason      StopReason
	Usage           Usage
	Metadata        Metadata
}

// Metadata contains provider diagnostics without native response content.
type Metadata struct {
	ResponseID             string          `json:"response_id,omitempty"`
	Model                  string          `json:"model,omitempty"`
	ServiceTier            string          `json:"service_tier,omitempty"`
	StopReason             string          `json:"stop_reason,omitempty"`
	ReasoningContext       string          `json:"reasoning_context,omitempty"`
	PromptCacheDiagnostics json.RawMessage `json:"prompt_cache_diagnostics,omitempty"`
	InputTransformations   json.RawMessage `json:"input_transformations,omitempty"`
}

func (m Metadata) Clone() Metadata {
	m.InputTransformations = append(json.RawMessage(nil), m.InputTransformations...)
	m.PromptCacheDiagnostics = append(json.RawMessage(nil), m.PromptCacheDiagnostics...)
	return m
}

type StopReason string

const (
	Complete    StopReason = "complete"
	ToolCalls   StopReason = "tool_calls"
	OutputLimit StopReason = "output_limit"
	Refusal     StopReason = "refusal"
	Blocked     StopReason = "blocked"
)

// Usage retains provider-native totals. Detail counters must not be added to totals.
// OpenAI reasoning is a subset of output; Gemini thought tokens are separate.
type Usage struct {
	ReasoningTokens   *int64 `json:"reasoning_tokens,omitempty"`
	CachedInputTokens *int64 `json:"cached_input_tokens,omitempty"`
	CacheWriteTokens  *int64 `json:"cache_write_tokens,omitempty"`
	InputTokens       int64  `json:"input_tokens"`
	OutputTokens      int64  `json:"output_tokens"`
	TotalTokens       int64  `json:"total_tokens"`
}

func (u *Usage) Add(other Usage) {
	u.ReasoningTokens = addCounter(u.ReasoningTokens, other.ReasoningTokens)
	u.CachedInputTokens = addCounter(u.CachedInputTokens, other.CachedInputTokens)
	u.CacheWriteTokens = addCounter(u.CacheWriteTokens, other.CacheWriteTokens)
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.TotalTokens += other.TotalTokens
}

func addCounter(a, b *int64) *int64 {
	if a == nil && b == nil {
		return nil
	}
	var n int64
	if a != nil {
		n += *a
	}
	if b != nil {
		n += *b
	}
	return &n
}
func (u Usage) Clone() Usage {
	u.ReasoningTokens = addCounter(nil, u.ReasoningTokens)
	u.CachedInputTokens = addCounter(nil, u.CachedInputTokens)
	u.CacheWriteTokens = addCounter(nil, u.CacheWriteTokens)
	return u
}
