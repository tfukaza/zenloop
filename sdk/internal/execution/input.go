// Package execution validates run inputs and model-issued work.
package execution

import (
	"fmt"
	"slices"

	"github.com/tfukaza/zenloop/sdk/model"
)

// FreezeInput copies multipart input and computes the admitted byte count.
func FreezeInput(text string, parts []model.ContentPart) ([]model.ContentPart, int, error) {
	if text != "" && parts != nil {
		return parts, 0, fmt.Errorf("text and content are mutually exclusive")
	}
	parts = slices.Clone(parts)
	size := len(text)
	for _, part := range parts {
		if !part.Image.Empty() && part.Text != "" {
			return parts, 0, fmt.Errorf("content part cannot contain text and image")
		}
		size += len(part.Text) + part.Image.Len()
	}
	return parts, size, nil
}

// ValidateCalls requires a complete, uniquely identifiable tool batch.
func ValidateCalls(calls model.List[model.ToolCall], invalidResponse error) error {
	if calls.Len() == 0 {
		return fmt.Errorf("%w: empty tool batch", invalidResponse)
	}
	seen := make(map[string]bool, calls.Len())
	for _, call := range calls.All() {
		if call.ID() == "" || call.Name() == "" || seen[call.ID()] {
			return fmt.Errorf("%w: missing or duplicate tool-call ID/name", invalidResponse)
		}
		seen[call.ID()] = true
	}
	return nil
}
