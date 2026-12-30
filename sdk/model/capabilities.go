package model

import (
	"context"
	"errors"
)

// InputContextWindow is an optional bound-model capability reporting usable
// input tokens after reserving output. It may load provider metadata. A zero
// result without error means the window is unknown.
type InputContextWindow interface {
	InputContextWindow(context.Context) (int64, error)
}

// ContextResetter prepares retained messages for a new conversation prefix.
// Implementations clone mutable fields, remove invalidated native reasoning,
// preserve visible text/tool relationships, and reject unsupported resets.
// The caller must explicitly opt into this lossy operation; ordinary replay is unaffected.
type ContextResetter interface {
	ResetContext(context.Context, []Message) ([]Message, error)
}

// RuntimeContextPromoter reports whether retained runtime facts can be folded
// into this model's leading prompt and superseded by later context updates.
type RuntimeContextPromoter interface {
	PromotesRuntimeContext() bool
}

// ImageInput reports adapter-supported image input formats, without model-name inference.
type ImageInput interface{ ImageInputFormats() []string }

// InputTokenCounter is an optional model capability. Requests remain read-only.
type InputTokenCounter interface {
	CountInputTokens(context.Context, Request) (TokenCount, error)
}

// ErrTokenCountingUnsupported means the model cannot count this request natively.
var ErrTokenCountingUnsupported = errors.New("input token counting is unsupported")

// TokenCount describes one complete request; Known distinguishes absence from zero.
// Source and Accuracy are open labels; the provider adapters and compaction use
// the constants below.
type TokenCount struct {
	Known    bool   `json:"known"`
	Tokens   int64  `json:"tokens"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Source   string `json:"source,omitempty"`
	Accuracy string `json:"accuracy,omitempty"`
}

// TokenCount.Source labels written by the provider adapters and compaction.
const (
	// TokenSourceReportedUsage is the input usage a generation response reported.
	TokenSourceReportedUsage = "reported_usage"
	// TokenSourceCountingEndpoint is a provider's separate counting call.
	TokenSourceCountingEndpoint = "counting_endpoint"
	// TokenSourceLocalEstimate is compaction's byte-based local estimate.
	TokenSourceLocalEstimate = "local_estimate"
	// TokenSourceReportedPlusEstimate is a reported prefix count plus a local
	// estimate of the messages appended since.
	TokenSourceReportedPlusEstimate = "reported_plus_estimate"
)

// TokenCount.Accuracy labels written by the provider adapters and compaction.
const (
	TokenAccuracyReported = "reported"
	TokenAccuracyEstimate = "estimate"
	TokenAccuracyExact    = "exact"
)
