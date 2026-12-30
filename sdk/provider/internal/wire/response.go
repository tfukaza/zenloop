package wire

import (
	"bytes"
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

// DecodeObject reads a narrow optional object; invalid values remain absent.
func DecodeObject(raw json.RawMessage) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	return fields
}

// String accepts only a JSON string. Null and invalid optional values are absent.
func String(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

// Counter retains strict int64 syntax and distinguishes unreported from zero.
func Counter(raw json.RawMessage) *int64 {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var value int64
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return &value
}

// Metadata projects the optional diagnostics every supported envelope names
// alike. Adapters add their own stop and diagnostic fields.
func Metadata(envelope map[string]json.RawMessage) model.Metadata {
	return model.Metadata{
		ResponseID:  String(envelope["id"]),
		Model:       String(envelope["model"]),
		ServiceTier: String(envelope["service_tier"]),
	}
}
