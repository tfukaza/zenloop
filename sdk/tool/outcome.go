package tool

import (
	"encoding/json"
	"github.com/tfukaza/zenloop/sdk/model"
	"slices"
)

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
