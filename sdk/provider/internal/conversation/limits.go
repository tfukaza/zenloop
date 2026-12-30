package conversation

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
)

// defaultMaxOutputTokens is the output limit of a model configured without one.
const defaultMaxOutputTokens = 4096

// ValidateModelConfig checks the settings every generation adapter accepts and
// reports the first failure in parameter order. It returns the output limit to
// request, which is defaultMaxOutputTokens when maxOutputTokens is zero.
func ValidateModelConfig(inputWindow int64, modelID string, maxOutputTokens int) (int, error) {
	if inputWindow < 0 {
		return 0, errors.New("input context window must be nonnegative")
	}
	if strings.TrimSpace(modelID) == "" {
		return 0, errors.New("model ID is required")
	}
	if maxOutputTokens == 0 {
		maxOutputTokens = defaultMaxOutputTokens
	}
	if maxOutputTokens < 1 {
		return 0, errors.New("max output tokens must be positive")
	}
	return maxOutputTokens, nil
}

// InputWindow resolves and retains a positive input budget for one model binding.
type InputWindow struct {
	tokens        atomic.Int64
	outputReserve int
	modelID       string
	lookup        func(context.Context, string) (model.ModelInfo, error)
}

// NewInputWindow uses an explicit input budget or discovers the official model's
// limits on demand. Custom routes require an explicit budget.
func NewInputWindow(explicit int64, outputReserve int, baseURL, officialURL string, gateway bool, modelID string, lookup func(context.Context, string) (model.ModelInfo, error)) *InputWindow {
	window := &InputWindow{outputReserve: outputReserve}
	window.tokens.Store(explicit)
	if explicit == 0 && !gateway && strings.TrimRight(baseURL, "/") == officialURL {
		window.modelID, window.lookup = modelID, lookup
	}
	return window
}

// Tokens returns the usable input window, or zero when no limit is known.
func (w *InputWindow) Tokens(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if tokens := w.tokens.Load(); tokens > 0 || w.lookup == nil {
		return tokens, nil
	}
	info, err := w.lookup(ctx, w.modelID)
	if err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if tokens := info.UsableInputTokens(w.outputReserve); tokens > 0 {
		w.tokens.CompareAndSwap(0, tokens)
	}
	return w.tokens.Load(), nil
}

// ModelAlias removes the resource prefix and a recognized snapshot date.
func ModelAlias(id string) string {
	id = strings.TrimPrefix(id, "models/")
	for _, format := range []string{"2006-01-02", "20060102"} {
		suffix := len(format)
		if len(id) > suffix && id[len(id)-suffix-1] == '-' {
			if _, err := time.Parse(format, id[len(id)-suffix:]); err == nil {
				return id[:len(id)-suffix-1]
			}
		}
	}
	return id
}
