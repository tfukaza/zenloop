// Package jsonsnapshot freezes JSON-compatible input and copies normalized values.
package jsonsnapshot

import (
	"bytes"
	"encoding/json"
)

// Freeze snapshots arbitrary JSON-compatible input, preserving numeric precision.
func Freeze(src, dst any) error {
	data, err := json.Marshal(src)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(dst)
}

// Object copies a map previously normalized by Freeze, including nested containers.
// Its leaves must be immutable JSON scalars, not arbitrary caller-owned Go values.
func Object(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for key, value := range src {
		dst[key] = clone(value)
	}
	return dst
}

func clone(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return Object(value)
	case []any:
		if value == nil {
			return []any(nil)
		}
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = clone(item)
		}
		return out
	default:
		return value
	}
}
