package model

import (
	"context"
	"errors"
)

// ErrModelNotFound indicates that a catalog has no entry for a model ID.
var ErrModelNotFound = errors.New("model not found")

// ModelCatalog is an optional provider client capability for model discovery.
// Calls may perform authenticated network I/O and honor context cancellation.
type ModelCatalog interface {
	ListModels(context.Context) ([]ModelInfo, error)
	ModelInfo(context.Context, string) (ModelInfo, error)
}

// ModelInfo describes provider-published token limits. Zero indicates an
// unreported limit. The context window is input-only unless it is shared.
type ModelInfo struct {
	ID                      string
	ContextWindowTokens     int64
	MaxInputTokens          int64
	MaxOutputTokens         int64
	SharesContextWithOutput bool
}

// UsableInputTokens returns the input budget for a configured output reserve.
// An independent input cap can further restrict the shared window.
func (m ModelInfo) UsableInputTokens(outputReserve int) int64 {
	window := m.ContextWindowTokens
	if window <= 0 {
		return max(0, m.MaxInputTokens)
	}
	if m.SharesContextWithOutput {
		window = max(0, window-int64(max(0, outputReserve)))
	}
	if m.MaxInputTokens > 0 {
		window = min(window, m.MaxInputTokens)
	}
	return window
}
