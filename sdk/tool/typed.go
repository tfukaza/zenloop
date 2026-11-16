package tool

import (
	"context"
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"
)

func contextWithTimeout(c Context, timeout time.Duration) (Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(c.Context, timeout)
	c.Context = ctx
	return c, cancel
}

func typeSchema(t reflect.Type, visiting map[reflect.Type]bool) (map[string]any, error) {
	if t == nil {
		return nil, fmt.Errorf("interface values are unsupported")
	}
	if visiting[t] {
		return nil, fmt.Errorf("recursive type %s is unsupported", t)
	}
	visiting[t] = true
	defer delete(visiting, t)
	for _, iface := range []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[json.Unmarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]()} {
		if t.Implements(iface) || reflect.PointerTo(t).Implements(iface) {
			return nil, fmt.Errorf("custom marshaler %s requires an explicit schema", t)
		}
	}
	switch t.Kind() {
	case reflect.Pointer:
		item, err := typeSchema(t.Elem(), visiting)
		if err != nil {
			return nil, err
		}
		return map[string]any{"anyOf": []any{item, map[string]any{"type": "null"}}}, nil
	case reflect.String:
		return map[string]any{"type": "string"}, nil
	case reflect.Bool:
		return map[string]any{"type": "boolean"}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		bits := t.Bits()
		return map[string]any{"type": "integer", "minimum": int64(-1) << (bits - 1), "maximum": ^uint64(0) >> (65 - bits)}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer", "minimum": uint64(0), "maximum": ^uint64(0) >> (64 - t.Bits())}, nil
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}, nil
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return nil, fmt.Errorf("byte collections require an explicit schema")
		}
		item, err := typeSchema(t.Elem(), visiting)
		if err != nil {
			return nil, err
		}
		typ := any("array")
		if t.Kind() == reflect.Slice {
			typ = []any{"array", "null"}
		}
		s := map[string]any{"type": typ, "items": item}
		if t.Kind() == reflect.Array {
			s["minItems"] = t.Len()
			s["maxItems"] = t.Len()
		}
		return s, nil
	case reflect.Map:
		if _, err := typeSchema(t.Key(), visiting); err != nil {
			return nil, err
		}
		if t.Key().Kind() != reflect.String {
			return nil, fmt.Errorf("map keys must be strings")
		}
		item, err := typeSchema(t.Elem(), visiting)
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": []any{"object", "null"}, "additionalProperties": item}, nil
	case reflect.Struct:
		props := map[string]any{}
		required := []string{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			tags := strings.Split(f.Tag.Get("json"), ",")
			name := tags[0]
			if name == "-" {
				continue
			}
			if f.Anonymous {
				return nil, fmt.Errorf("embedded field %s requires explicit schema", f.Name)
			}
			if name == "" {
				name = f.Name
			}
			if _, exists := props[name]; exists {
				return nil, fmt.Errorf("duplicate JSON field %q", name)
			}
			for _, opt := range tags[1:] {
				if opt != "omitempty" && opt != "omitzero" {
					return nil, fmt.Errorf("unsupported JSON option %q", opt)
				}
			}
			field, err := typeSchema(f.Type, visiting)
			if err != nil {
				return nil, fmt.Errorf("field %s: %w", f.Name, err)
			}
			if d := f.Tag.Get("description"); d != "" {
				field["description"] = d
			}
			props[name] = field
			optional := false
			for _, opt := range tags[1:] {
				optional = optional || opt == "omitempty" || opt == "omitzero"
			}
			if !optional {
				required = append(required, name)
			}
		}
		return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}, nil
	default:
		return nil, fmt.Errorf("type %s requires an explicit schema", t)
	}
}

// Schema derives an independently owned object schema from a Go type.
func Schema[T any]() (map[string]any, error) {
	t := reflect.TypeFor[T]()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	s, err := typeSchema(t, map[reflect.Type]bool{})
	if err != nil {
		return nil, err
	}
	if t.Kind() == reflect.Map {
		s["type"] = "object"
	}
	if s["type"] != "object" {
		return nil, fmt.Errorf("root must be an object")
	}
	return s, nil
}
