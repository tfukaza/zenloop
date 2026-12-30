package toolschema

import (
	"reflect"
	"testing"
)

func TestDerivedSchemaRejectsDuplicateJSONFields(t *testing.T) {
	typ := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: reflect.TypeFor[string](), Tag: `json:"same"`},
		{Name: "B", Type: reflect.TypeFor[string](), Tag: `json:"same"`},
	})
	if _, err := Derive(typ); err == nil {
		t.Fatal("duplicate JSON fields accepted")
	}
}
