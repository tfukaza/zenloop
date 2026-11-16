package providerutil

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Object snapshots caller-owned configuration as JSON. No caller pointers survive.
func Object(v any) (map[string]json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]json.RawMessage
	err = json.Unmarshal(b, &out)
	return out, err
}

// Merge combines disjoint object leaves, rejecting ambiguous overrides.
func Merge(dst, src map[string]json.RawMessage) error {
	for k, v := range src {
		if old, ok := dst[k]; ok {
			var a, b map[string]json.RawMessage
			if json.Unmarshal(old, &a) != nil || a == nil || json.Unmarshal(v, &b) != nil || b == nil {
				return fmt.Errorf("conflicting option %q", k)
			}
			if err := Merge(a, b); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
			joined, err := json.Marshal(a)
			if err != nil {
				return err
			}
			dst[k] = joined
		} else {
			if !json.Valid(v) {
				return fmt.Errorf("invalid JSON option %q", k)
			}
			dst[k] = bytes.Clone(v)
		}
	}
	return nil
}

// Options freezes an option object and extensions, protecting harness-owned fields.
func Options(v any, extra map[string]json.RawMessage, reserved ...string) (map[string]json.RawMessage, error) {
	out, err := Object(v)
	if err != nil {
		return nil, err
	}
	for _, k := range reserved {
		if _, ok := extra[k]; ok {
			return nil, fmt.Errorf("option %q is owned by Zenloop", k)
		}
	}
	if err := Merge(out, extra); err != nil {
		return nil, err
	}
	return out, nil
}

// MergeStringOption adds an optional native string setting without overriding an
// existing leaf. Sibling raw extension fields retain their original JSON bytes.
func MergeStringOption(fields map[string]json.RawMessage, value string, path ...string) error {
	if value == "" {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	for i := len(path) - 1; i > 0; i-- {
		raw, err = json.Marshal(map[string]json.RawMessage{path[i]: raw})
		if err != nil {
			return err
		}
	}
	return Merge(fields, map[string]json.RawMessage{path[0]: raw})
}
