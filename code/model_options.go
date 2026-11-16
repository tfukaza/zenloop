package code

import (
	"fmt"
	"reflect"
)

// snapshotModelOptions copies declarative option values before calling a host
// resolver. Executable values and cyclic graphs are not configuration data.
func snapshotModelOptions(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	active := map[optionVisit]bool{}
	var copyValue func(reflect.Value) (reflect.Value, error)
	copyValue = func(v reflect.Value) (reflect.Value, error) {
		if !v.IsValid() {
			return v, nil
		}
		out := reflect.New(v.Type()).Elem()
		switch v.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice:
			if v.IsNil() {
				return out, nil
			}
			if v.Kind() == reflect.Slice && v.Len() == 0 {
				return reflect.MakeSlice(v.Type(), 0, 0), nil
			}
			key := optionVisit{v.Type(), v.Pointer()}
			if active[key] {
				return out, fmt.Errorf("model options contain a cycle")
			}
			active[key] = true
			defer delete(active, key)
		}
		switch v.Kind() {
		case reflect.Interface:
			if v.IsNil() {
				return out, nil
			}
			if v.Kind() == reflect.Slice && v.Len() == 0 {
				return reflect.MakeSlice(v.Type(), 0, 0), nil
			}
			item, err := copyValue(v.Elem())
			if err != nil {
				return out, err
			}
			out.Set(item)
		case reflect.Pointer:
			item, err := copyValue(v.Elem())
			if err != nil {
				return out, err
			}
			out.Set(reflect.New(v.Type().Elem()))
			out.Elem().Set(item)
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if !out.Field(i).CanSet() {
					return out, fmt.Errorf("model options contain unexported field %s", v.Type().Field(i).Name)
				}
				item, err := copyValue(v.Field(i))
				if err != nil {
					return out, err
				}
				out.Field(i).Set(item)
			}
		case reflect.Slice, reflect.Array:
			if v.Kind() == reflect.Slice {
				out = reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			}
			for i := 0; i < v.Len(); i++ {
				item, err := copyValue(v.Index(i))
				if err != nil {
					return out, err
				}
				out.Index(i).Set(item)
			}
		case reflect.Map:
			out = reflect.MakeMapWithSize(v.Type(), v.Len())
			it := v.MapRange()
			for it.Next() {
				key, err := copyValue(it.Key())
				if err != nil {
					return out, err
				}
				item, err := copyValue(it.Value())
				if err != nil {
					return out, err
				}
				out.SetMapIndex(key, item)
			}
		case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
			out.Set(v)
		default:
			return out, fmt.Errorf("unsupported model options type %s", v.Type())
		}
		return out, nil
	}
	out, err := copyValue(reflect.ValueOf(value))
	if err != nil {
		return nil, err
	}
	return out.Interface(), nil
}

type optionVisit struct {
	kind    reflect.Type
	pointer uintptr
}
