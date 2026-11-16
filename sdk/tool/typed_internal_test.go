package tool

import (
	"reflect"
	"testing"
)

func TestDerivedSchemaRejectsDuplicateJSONFields(t *testing.T) {
	typ := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: reflect.TypeFor[string](), Tag: `json:"same"`},
		{Name: "B", Type: reflect.TypeFor[string](), Tag: `json:"same"`},
	})
	if _, err := typeSchema(typ, map[reflect.Type]bool{}); err == nil {
		t.Fatal("duplicate JSON fields accepted")
	}
}
