package main

import (
	"encoding/json"
	"fmt"
	"go/types"
	"math/big"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

func rootSchema(t types.Type, d *declaration, sizes types.Sizes) (map[string]any, error) {
	if isRaw(t) || isResult(t) {
		if !d.configure {
			return nil, fmt.Errorf("raw JSON requires ConfigureDefinition")
		}
		return map[string]any{"type": "object"}, nil
	}
	for {
		p, ok := t.Underlying().(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	s, err := derive(t, map[types.Type]bool{}, sizes)
	if err != nil {
		if d.configure {
			return map[string]any{"type": "object"}, nil
		}
		return nil, err
	}
	switch t.Underlying().(type) {
	case *types.Struct, *types.Map:
		s["type"] = "object"
	default:
		return nil, fmt.Errorf("root must be object")
	}
	return s, nil
}

func derive(t types.Type, seen map[types.Type]bool, sizes types.Sizes) (map[string]any, error) {
	if seen[t] {
		return nil, fmt.Errorf("recursive type %s", t)
	}
	seen[t] = true
	defer delete(seen, t)
	for _, r := range []types.Type{t, types.NewPointer(t)} {
		ms := types.NewMethodSet(r)
		for i := 0; i < ms.Len(); i++ {
			switch ms.At(i).Obj().Name() {
			case "MarshalJSON", "UnmarshalJSON", "MarshalText", "UnmarshalText":
				return nil, fmt.Errorf("custom marshaler %s is unsupported", t)
			}
		}
	}
	switch x := t.Underlying().(type) {
	case *types.Basic:
		s := map[string]any{}
		switch {
		case x.Info()&types.IsString != 0:
			s["type"] = "string"
		case x.Info()&types.IsBoolean != 0:
			s["type"] = "boolean"
		case x.Info()&types.IsInteger != 0:
			bits := uint(sizes.Sizeof(t) * 8)
			s["type"] = "integer"
			if x.Info()&types.IsUnsigned != 0 {
				s["minimum"] = uint64(0)
				s["maximum"] = ^uint64(0) >> (64 - bits)
			} else {
				s["minimum"] = int64(-1) << (bits - 1)
				s["maximum"] = int64(^uint64(0) >> (65 - bits))
			}
		case x.Info()&types.IsFloat != 0:
			s["type"] = "number"
		default:
			return nil, fmt.Errorf("unsupported type %s", t)
		}
		return s, nil
	case *types.Pointer:
		s, e := derive(x.Elem(), seen, sizes)
		return map[string]any{"anyOf": []any{s, map[string]any{"type": "null"}}}, e
	case *types.Slice:
		if types.Identical(x.Elem().Underlying(), types.Typ[types.Uint8]) {
			return nil, fmt.Errorf("byte collections unsupported")
		}
		s, e := derive(x.Elem(), seen, sizes)
		return map[string]any{"type": []string{"array", "null"}, "items": s}, e
	case *types.Array:
		if types.Identical(x.Elem().Underlying(), types.Typ[types.Uint8]) {
			return nil, fmt.Errorf("byte collections unsupported")
		}
		s, e := derive(x.Elem(), seen, sizes)
		return map[string]any{"type": "array", "items": s, "minItems": x.Len(), "maxItems": x.Len()}, e
	case *types.Map:
		if b, ok := x.Key().Underlying().(*types.Basic); !ok || b.Kind() != types.String {
			return nil, fmt.Errorf("map keys must be strings")
		}
		s, e := derive(x.Elem(), seen, sizes)
		return map[string]any{"type": []string{"object", "null"}, "additionalProperties": s}, e
	case *types.Struct:
		props := map[string]any{}
		required := []string{}
		for i := 0; i < x.NumFields(); i++ {
			f := x.Field(i)
			if !f.Exported() {
				continue
			}
			tag := reflect.StructTag(x.Tag(i))
			parts := strings.Split(tag.Get("json"), ",")
			name := parts[0]
			if name == "-" {
				continue
			}
			if f.Embedded() {
				return nil, fmt.Errorf("embedded fields unsupported")
			}
			if name == "" {
				name = f.Name()
			}
			if _, ok := props[name]; ok {
				return nil, fmt.Errorf("duplicate JSON field %s", name)
			}
			optional := false
			for _, p := range parts[1:] {
				if p != "omitempty" && p != "omitzero" {
					return nil, fmt.Errorf("unsupported JSON option %s", p)
				}
				optional = true
			}
			s, err := derive(f.Type(), seen, sizes)
			if err != nil {
				return nil, fmt.Errorf("field %s: %w", f.Name(), err)
			}
			if text := tag.Get("description"); text != "" {
				s["description"] = text
			}
			if err := constraints(s, tag.Get("schema")); err != nil {
				return nil, err
			}
			props[name] = s
			if !optional {
				required = append(required, name)
			}
		}
		return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}, nil
	default:
		return nil, fmt.Errorf("unsupported type %s", t)
	}
}

func constraints(s map[string]any, tag string) error {
	if tag == "" {
		return nil
	}
	parts := strings.Split(tag, ",")
	sort.SliceStable(parts, func(i, j int) bool {
		return strings.HasPrefix(parts[i], "nullable=") && !strings.HasPrefix(parts[j], "nullable=")
	})
	seen := map[string]bool{}
	removed := map[string]any{}
	for _, part := range parts {
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			return fmt.Errorf("invalid schema constraint %q", part)
		}
		if seen[key] {
			return fmt.Errorf("repeated schema constraint %q", key)
		}
		seen[key] = true
		kind, _ := s["type"].(string)
		if kinds, ok := s["type"].([]string); ok && len(kinds) > 0 {
			kind = kinds[0]
		}
		if alternatives, ok := s["anyOf"].([]any); ok && len(alternatives) > 0 {
			kind, _ = alternatives[0].(map[string]any)["type"].(string)
		}
		switch key {
		case "minimum", "maximum", "multipleOf":
			if kind != "number" && kind != "integer" {
				return fmt.Errorf("%s requires numeric field", key)
			}
		case "minLength", "maxLength", "enum":
			if kind != "string" {
				return fmt.Errorf("%s requires string field", key)
			}
		case "minItems", "maxItems", "uniqueItems":
			if kind != "array" {
				return fmt.Errorf("%s requires array field", key)
			}
		}
		switch key {
		case "nullable":
			if value != "false" && value != "true" {
				return fmt.Errorf("invalid nullable value")
			}
			if value == "false" {
				if a, ok := s["anyOf"].([]any); ok {
					description := s["description"]
					base := a[0].(map[string]any)
					delete(s, "anyOf")
					for k, v := range base {
						s[k] = v
					}
					if description != nil {
						s["description"] = description
					}
				}
				if a, ok := s["type"].([]string); ok {
					s["type"] = a[0]
				}
			}
		case "enum":
			vals := strings.Split(value, "|")
			s[key] = vals
		case "uniqueItems":
			v, e := strconv.ParseBool(value)
			if e != nil {
				return e
			}
			s[key] = v
		case "minimum", "maximum", "multipleOf", "minLength", "maxLength", "minItems", "maxItems":
			if value == "none" && (key == "minimum" || key == "maximum") {
				bound, err := removeTypeBound(s, key)
				if err != nil {
					return err
				}
				removed[key] = bound
				continue
			}
			var n json.Number
			if err := json.Unmarshal([]byte(value), &n); err != nil {
				return err
			}
			if previous, ok := s[key]; ok && (key == "minimum" || key == "maximum") {
				oldValue, _ := new(big.Rat).SetString(fmt.Sprint(previous))
				newValue, ok := new(big.Rat).SetString(string(n))
				if !ok {
					return fmt.Errorf("invalid numeric constraint")
				}
				if oldValue != nil && ((key == "minimum" && newValue.Cmp(oldValue) < 0) || (key == "maximum" && newValue.Cmp(oldValue) > 0)) {
					return fmt.Errorf("%s exceeds Go type bounds", key)
				}
			}
			s[key] = n
		default:
			return fmt.Errorf("unknown schema constraint %q", key)
		}
	}
	for _, pair := range [][2]string{{"minimum", "maximum"}, {"minLength", "maxLength"}, {"minItems", "maxItems"}} {
		lo, lok := s[pair[0]]
		if !lok {
			lo, lok = removed[pair[0]]
		}
		hi, hok := s[pair[1]]
		if !hok {
			hi, hok = removed[pair[1]]
		}
		if lok && hok {
			l, _ := new(big.Rat).SetString(fmt.Sprint(lo))
			h, _ := new(big.Rat).SetString(fmt.Sprint(hi))
			if l != nil && h != nil && l.Cmp(h) > 0 {
				return fmt.Errorf("contradictory %s and %s", pair[0], pair[1])
			}
		}
	}
	return nil
}

// removeTypeBound drops a bound derived from an integer's Go type, leaving that
// side of the advertised range open. It returns the removed bound, which still
// limits the values the Go type holds and so any explicit opposite bound.
func removeTypeBound(s map[string]any, key string) (any, error) {
	bounded := s
	if alternatives, ok := s["anyOf"].([]any); ok && len(alternatives) > 0 {
		bounded, _ = alternatives[0].(map[string]any)
	}
	bound, ok := bounded[key]
	if !ok {
		return nil, fmt.Errorf("%s=none requires a bound derived from an integer type", key)
	}
	delete(bounded, key)
	return bound, nil
}

func isResult(t types.Type) bool {
	return types.TypeString(types.Unalias(t), nil) == toolPath+".Result"
}
