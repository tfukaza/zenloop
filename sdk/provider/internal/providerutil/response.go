package providerutil

import (
	"encoding/json"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ResponseBlock freezes native replay and decodes its readable projection in one
// step. Projection errors are deferred so adapters can retain all replay blocks
// before reporting a malformed projection, including blocks after the failure.
type ResponseBlock[T any] struct {
	Native     model.JSON
	Projection T
	Err        error
}

// UnmarshalJSON owns every retained byte before returning. Each call replaces
// the prior block, including when a JSON object repeats its message field.
func (b *ResponseBlock[T]) UnmarshalJSON(raw []byte) error {
	*b = ResponseBlock[T]{Native: model.NewJSON(raw)}
	b.Err = json.Unmarshal(raw, &b.Projection)
	return nil
}
