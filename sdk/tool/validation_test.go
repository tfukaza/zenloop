package tool_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func validatedRegistry(t *testing.T, schema map[string]any) *tool.Registry {
	t.Helper()
	registry, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "checked", Parameters: schema, OutputSchema: tool.TextSchema()}}})
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func TestSchemaValidationPathsAndConstraints(t *testing.T) {
	schema := map[string]any{
		"type": "object", "required": []string{"person", "count"}, "additionalProperties": false,
		"properties": map[string]any{
			"person":   map[string]any{"type": "object", "required": []string{"email"}, "properties": map[string]any{"email": map[string]any{"type": "string", "format": "email"}}},
			"count":    map[string]any{"type": "integer", "minimum": 1, "maximum": 3},
			"choice":   map[string]any{"enum": []string{"red", "blue"}},
			"items":    map[string]any{"type": "array", "maxItems": 2, "items": map[string]any{"type": "integer"}},
			"nullable": map[string]any{"type": []string{"string", "null"}},
		},
	}
	registry := validatedRegistry(t, schema)
	for _, args := range []string{`{"person":{"email":"person@example.com"},"count":1}`, `{"person":{"email":"person@example.com"},"count":1.0,"nullable":null}`, `{"person":{"email":"person@example.com"},"count":1e0}`} {
		raw := json.RawMessage(args)
		before := append([]byte(nil), raw...)
		if err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: raw})); err != nil {
			t.Errorf("valid %s: %v", args, err)
		}
		if string(raw) != string(before) {
			t.Fatal("argument modified")
		}
	}
	for name, test := range map[string]struct{ args, path string }{
		"required":            {`{"person":{}}`, "/count"},
		"missing nested":      {`{"person":{},"count":1}`, "/person/email"},
		"invalid email":       {`{"person":{"email":"invalid"},"count":1}`, "/person/email"},
		"null is not missing": {`{"person":null,"count":1}`, "/person"},
		"numeric coercion":    {`{"person":{"email":"a@b.com"},"count":"1"}`, "/count"},
		"fraction":            {`{"person":{"email":"a@b.com"},"count":1.5}`, "/count"},
		"maximum":             {`{"person":{"email":"a@b.com"},"count":4}`, "/count"},
		"minimum":             {`{"person":{"email":"a@b.com"},"count":0}`, "/count"},
		"enum":                {`{"person":{"email":"a@b.com"},"count":1,"choice":"green"}`, "/choice"},
		"additional":          {`{"person":{"email":"a@b.com"},"count":1,"extra":2}`, "/"},
		"array item":          {`{"person":{"email":"a@b.com"},"count":1,"items":[1,"wrong"]}`, "/items/1"},
		"array size":          {`{"person":{"email":"a@b.com"},"count":1,"items":[1,2,3]}`, "/items"},
	} {
		t.Run(name, func(t *testing.T) {
			err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: json.RawMessage(test.args)}))
			var validation *tool.ArgumentValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("wrong error: %T %v", err, err)
			}
			if validation.ToolName != "checked" {
				t.Fatalf("tool name: %s", validation.ToolName)
			}
			found := false
			for _, issue := range validation.Issues {
				if issue.Path == test.path && issue.Message != "" {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing path %s: %#v", test.path, validation.Issues)
			}
		})
	}
}

func TestRegistrationRejectsInvalidSchemasAndExternalResources(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); _, _ = w.Write([]byte(`{"type":"string"}`)) }))
	defer server.Close()
	for name, schema := range map[string]map[string]any{
		"wrong property type":    {"type": "object", "properties": map[string]any{"x": map[string]any{"type": "not-a-type"}}},
		"bad required":           {"type": "object", "required": "x"},
		"bad pattern":            {"type": "object", "patternProperties": map[string]any{"[": map[string]any{"type": "integer"}}},
		"remote ref":             {"type": "object", "properties": map[string]any{"x": map[string]any{"$ref": server.URL + "/remote"}}},
		"unreachable remote ref": {"type": "object", "$defs": map[string]any{"unused": map[string]any{"$ref": server.URL + "/unused"}}},
		"file ref":               {"type": "object", "properties": map[string]any{"x": map[string]any{"$ref": "file:///not-readable-schema.json"}}},
		"unknown dialect":        {"type": "object", "$schema": "https://example.invalid/unknown-schema"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "checked", Parameters: schema, OutputSchema: tool.TextSchema()}}}); err == nil {
				t.Fatal("invalid schema accepted")
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("external loader performed %d requests", hits.Load())
	}
}

func TestLocalReferencesAndFrozenCompiledSchema(t *testing.T) {
	minimum := json.Number("9007199254740993")
	property := map[string]any{"type": "integer", "minimum": minimum, "maximum": json.Number("9007199254740994")}
	schema := map[string]any{"type": "object", "$defs": map[string]any{"precise": property}, "properties": map[string]any{"value": map[string]any{"$ref": "#/$defs/precise"}}, "required": []string{"value"}}
	registry := validatedRegistry(t, schema)
	property["minimum"] = 0
	inspection := registry.Definitions()
	inspection[0].Parameters["$defs"].(map[string]any)["precise"].(map[string]any)["minimum"] = 0
	for _, test := range []struct {
		value string
		valid bool
	}{{"9007199254740992", false}, {"9007199254740993", true}, {"9007199254740994", true}, {"9007199254740995", false}} {
		err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: json.RawMessage(`{"value":` + test.value + `}`)}))
		if (err == nil) != test.valid {
			t.Errorf("%s: %v", test.value, err)
		}
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: json.RawMessage(`{"value":9007199254740993}`)})); err != nil {
				t.Errorf("concurrent validation: %v", err)
			}
		})
	}
	wg.Wait()
}

func TestRawAndUnknownCallErrors(t *testing.T) {
	registry := validatedRegistry(t, map[string]any{"type": "object"})
	for _, input := range []string{"", `null`, `[]`, `{}`, `{} {}`, `{"x":`, `"text"`} {
		raw := json.RawMessage(input)
		original := append(json.RawMessage(nil), raw...)
		err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: raw}))
		if input == `{}` {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		var validation *tool.ArgumentValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("%q: %v", input, err)
		}
		if !reflect.DeepEqual(raw, original) && string(raw) != string(original) {
			t.Fatal("raw input changed")
		}
	}
	err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "missing", Arguments: json.RawMessage(`{}`)}))
	var validation *tool.ArgumentValidationError
	if !errors.As(err, &validation) || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("unknown tool error: %v", err)
	}
}

func TestValidationCollectsIndependentMissingFields(t *testing.T) {
	registry := validatedRegistry(t, map[string]any{"type": "object", "required": []string{"a", "b"}})
	var validation *tool.ArgumentValidationError
	if err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: json.RawMessage(`{}`)})); !errors.As(err, &validation) {
		t.Fatalf("error: %v", err)
	}
	var paths []string
	for _, issue := range validation.Issues {
		paths = append(paths, issue.Path)
	}
	if !reflect.DeepEqual(paths, []string{"/a", "/b"}) {
		t.Fatalf("missing paths: %v", paths)
	}
}

func TestSchemaNumbersBeyondMachineRanges(t *testing.T) {
	registry := validatedRegistry(t, map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "integer", "enum": []any{json.Number("18446744073709551617"), json.Number("1e309")}}}})
	for _, test := range []struct {
		value string
		valid bool
	}{{"18446744073709551617", true}, {"18446744073709551616", false}, {"1e309", true}, {"1e308", false}} {
		err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: json.RawMessage(`{"value":` + test.value + `}`)}))
		if (err == nil) != test.valid {
			t.Errorf("%s: %v", test.value, err)
		}
	}
}

func TestReferenceLookingDataIsNotLoaded(t *testing.T) {
	registry := validatedRegistry(t, map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"const": map[string]any{"$ref": "https://not-a-schema.invalid/data"}}}})
	if err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: json.RawMessage(`{"value":{"$ref":"https://not-a-schema.invalid/data"}}`)})); err != nil {
		t.Fatal(err)
	}
}

func TestReferenceWalkHonorsDeclaredDialect(t *testing.T) {
	for _, test := range []struct {
		name, dialect, keyword string
		valid                  bool
	}{
		{"draft7 annotations", "http://json-schema.org/draft-07/schema#", "prefixItems", true},
		{"draft7 definitions", "http://json-schema.org/draft-07/schema#", "definitions", false},
		{"draft2020 prefix items", "https://json-schema.org/draft/2020-12/schema", "prefixItems", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			child := map[string]any{"$ref": "https://example.invalid/no-load"}
			var value any = []any{child}
			if test.keyword == "definitions" {
				value = map[string]any{"unused": child}
			}
			schema := map[string]any{"type": "object", "$schema": test.dialect, test.keyword: value}
			_, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "checked", Parameters: schema, OutputSchema: tool.TextSchema()}}})
			if (err == nil) != test.valid {
				t.Fatalf("registration: %v", err)
			}
		})
	}
	schema := map[string]any{"type": "object", "$defs": map[string]any{"child": map[string]any{
		"$id": "https://example.invalid/child", "$schema": "http://json-schema.org/draft-07/schema#", "type": "object",
		"prefixItems": []any{map[string]any{"$ref": "https://example.invalid/annotation"}},
	}}}
	validatedRegistry(t, schema)
}
