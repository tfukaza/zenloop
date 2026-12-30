package tool_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/work"
)

func executionBase() tool.Tool {
	return tooltest.Fixture{Spec: tool.Definition{Name: "check", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "integer"}}, "required": []string{"value"}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}}
}
func TestExecutionModesAndArguments(t *testing.T) {
	for _, test := range []struct {
		name  string
		mode  tool.ExecutionMode
		args  string
		bg    bool
		valid bool
	}{
		{"foreground", tool.ForegroundOnly, `{"value":1}`, false, true},
		{"background", tool.BackgroundOnly, `{"value":1}`, true, true},
		{"omitted", tool.ModelChoice, `{"value":1}`, false, true},
		{"false", tool.ModelChoice, `{"value":1,"background":false}`, false, true},
		{"true exact number", tool.ModelChoice, `{"value":9007199254740993,"background":true}`, true, true},
		{"wrong scheduling type", tool.ModelChoice, `{"value":1,"background":"yes"}`, false, false},
		{"null scheduling", tool.ModelChoice, `{"value":1,"background":null}`, false, false},
		{"wrong business type", tool.ModelChoice, `{"value":"1","background":true}`, false, false},
		{"unknown business field", tool.ModelChoice, `{"value":1,"other":true,"background":true}`, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			wrapped, err := tool.WithExecution(executionBase(), tool.ExecutionOptions{Mode: test.mode, Lifetime: work.TaskLifetime, Timeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			registry, err := tool.NewRegistry([]tool.Tool{wrapped})
			if err != nil {
				t.Fatal(err)
			}
			original := json.RawMessage(test.args)
			prepared, err := registry.PrepareCall(model.NewToolCall(model.ToolCallInput{Name: "check", Arguments: original}))
			if (err == nil) != test.valid {
				t.Fatalf("valid=%v err=%v", test.valid, err)
			}
			if err != nil {
				return
			}
			if prepared.Background != test.bg || prepared.Options.Lifetime != work.TaskLifetime || prepared.Options.Timeout != time.Minute {
				t.Fatalf("prepared: %+v", prepared)
			}
			var data map[string]json.RawMessage
			if err := json.Unmarshal(prepared.Arguments, &data); err != nil {
				t.Fatal(err)
			}
			if _, ok := data["background"]; ok {
				t.Fatal("business arguments contain scheduling field")
			}
			var before map[string]json.RawMessage
			json.Unmarshal(original, &before)
			if string(data["value"]) != string(before["value"]) {
				t.Fatal("argument precision changed")
			}
		})
	}
}
func TestModelChosenBackgroundLifetime(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       tool.ExecutionMode
		fallback   work.Lifetime
		fields     string
		want       work.Lifetime
		background bool
		invalid    bool
	}{
		{"default session", tool.ModelChoice, work.SessionLifetime, `,"background":true`, work.SessionLifetime, true, false},
		{"choose task", tool.ModelChoice, work.SessionLifetime, `,"background":true,"lifetime":"task"`, work.TaskLifetime, true, false},
		{"configured task", tool.BackgroundOnly, work.TaskLifetime, "", work.TaskLifetime, true, false},
		{"choose session", tool.BackgroundOnly, work.TaskLifetime, `,"lifetime":"session"`, work.SessionLifetime, true, false},
		{"omitted background", tool.ModelChoice, work.SessionLifetime, `,"lifetime":"task"`, 0, false, true},
		{"explicit foreground", tool.ModelChoice, work.SessionLifetime, `,"background":false,"lifetime":"task"`, 0, false, true},
		{"foreground-only", tool.ForegroundOnly, work.SessionLifetime, `,"lifetime":"task"`, 0, false, true},
		{"invalid string", tool.BackgroundOnly, work.SessionLifetime, `,"lifetime":"forever"`, 0, false, true},
		{"invalid type", tool.BackgroundOnly, work.SessionLifetime, `,"lifetime":1`, 0, false, true},
		{"strict foreground", tool.ModelChoice, work.SessionLifetime, `,"background":false,"lifetime":null`, work.SessionLifetime, false, false},
		{"null uses default", tool.BackgroundOnly, work.TaskLifetime, `,"lifetime":null`, work.TaskLifetime, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configured, err := tool.WithExecution(executionBase(), tool.ExecutionOptions{
				Mode: tc.mode, Lifetime: tc.fallback, ModelChoosesLifetime: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			registry, err := tool.NewRegistry([]tool.Tool{configured})
			if err != nil {
				t.Fatal(err)
			}
			const business = `{"value":9007199254740993}`
			raw := business[:len(business)-1] + tc.fields + "}"
			call := model.NewToolCall(model.ToolCallInput{Name: "check", Arguments: json.RawMessage(raw)})
			got, err := registry.PrepareCall(call)
			if tc.invalid {
				if err == nil {
					t.Fatal("expected invalid scheduling arguments")
				}
				return
			}
			if err != nil || got.Background != tc.background || got.Options.Lifetime != tc.want || string(got.Arguments) != business || call.Arguments().String() != raw {
				t.Fatalf("prepared=%+v replay=%s err=%v", got, call.Arguments().String(), err)
			}
		})
	}
}

func TestExecutionSchemaOwnershipAndRejection(t *testing.T) {
	wrapped, err := tool.WithExecution(executionBase(), tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	d := wrapped.Definition()
	d.Parameters["properties"].(map[string]any)["background"] = nil
	if wrapped.Definition().Parameters["properties"].(map[string]any)["background"] == nil {
		t.Fatal("schema aliases caller")
	}
	for _, key := range []string{"background", "allOf", "$ref"} {
		spec := executionBase().Definition()
		if key == "background" {
			spec.Parameters["properties"].(map[string]any)[key] = map[string]any{"type": "boolean"}
		} else if key == "allOf" {
			spec.Parameters[key] = []any{map[string]any{"type": "object"}}
		} else {
			spec.Parameters[key] = "#/$defs/object"
			spec.Parameters["$defs"] = map[string]any{"object": map[string]any{"type": "object"}}
		}
		if _, err := tool.WithExecution(tooltest.Fixture{Spec: spec}, tool.ExecutionOptions{Mode: tool.ModelChoice}); err == nil {
			t.Fatalf("accepted %s", key)
		}
	}
	for _, opts := range []tool.ExecutionOptions{{Mode: 99}, {Lifetime: 99}, {Timeout: -1}} {
		if _, err := tool.WithExecution(executionBase(), opts); err == nil {
			t.Fatal("accepted invalidoptions")
		}
	}
}

func TestExecutionRejectsRootValueConstraints(t *testing.T) {
	for key, value := range map[string]any{"maxProperties": 1, "minProperties": 1, "const": map[string]any{"value": 1}, "enum": []any{map[string]any{"value": 1}}} {
		spec := executionBase().Definition()
		spec.Parameters[key] = value
		if _, err := tool.WithExecution(tooltest.Fixture{Spec: spec}, tool.ExecutionOptions{Mode: tool.ModelChoice}); err == nil {
			t.Fatalf("accepted root %s", key)
		}
	}
}

type invalidImageResult struct {
	im      model.Image
	failure error
}

func (invalidImageResult) Definition() tool.Definition {
	return tool.Definition{Name: "image_result", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (f invalidImageResult) Execute(_ tool.Context, args json.RawMessage) (tool.Result, error) {
	if string(args) == `{"valid":true}` {
		return tool.Result{Data: json.RawMessage(`{}`), Content: []model.ContentPart{{Image: f.im}}}, nil
	}
	return tool.Result{Data: json.RawMessage(`{"partial":7}`), Content: []model.ContentPart{{Text: "before"}, {Text: "invalid", Image: f.im}, {Text: "invalid again", Image: f.im}, {Text: "after"}}}, f.failure
}
func TestMalformedToolImageContentIsRecoverable(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	im, err := model.NewImage("image/png", b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("partial execution error")
	r, err := tool.NewRegistry([]tool.Tool{invalidImageResult{im, sentinel}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "image_result", Arguments: json.RawMessage(`{}`)}))
	if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "content part") || string(result.Data) != `{"partial":7}` {
		t.Fatalf("partial error lost: result=%v error=%v", result, err)
	}
	if len(result.Content) != 4 || result.Content[0].Text != "before" || result.Content[3].Text != "after" || !result.Content[1].Image.Empty() || !result.Content[2].Image.Empty() {
		t.Fatalf("content not safely preserved: %+v", result.Content)
	}
	if _, err = json.Marshal(model.NewToolResult(model.ToolResultInput{Data: result.Data, Content: result.Content})); err != nil {
		t.Fatalf("invalid content poisoned retained result: %v", err)
	}
	valid, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "image_result", Arguments: json.RawMessage(`{"valid":true}`)}))
	if err != nil || len(valid.Content) != 1 || valid.Content[0].Image.Empty() {
		t.Fatalf("next valid tool failed: %v", err)
	}
}

func TestTypedToolContract(t *testing.T) {
	type input struct {
		ID int `json:"id"`
	}
	type output struct {
		Title string   `json:"title" description:"Issue title"`
		Tags  []string `json:"tags"`
		Note  *string  `json:"note,omitempty"`
	}
	defined, err := tooltest.New("lookup", "Lookup an issue", func(_ tool.Context, args input) (output, error) {
		return output{Title: "issue", Tags: []string{"open"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry([]tool.Tool{defined})
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "lookup", Arguments: json.RawMessage(`{"id":1}`)})); err != nil {
		t.Fatal(err)
	}
	data, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "lookup", Arguments: json.RawMessage(`{"id":1}`)}))
	if err != nil || string(data.Data) != `{"title":"issue","tags":["open"]}` {
		t.Fatalf("data=%v err=%v", data, err)
	}
	schema := registry.Definitions()[0].OutputSchema
	props := schema["properties"].(map[string]any)
	if props["title"].(map[string]any)["description"] != "Issue title" {
		t.Fatal("missing field description")
	}
	props["title"].(map[string]any)["description"] = "changed"
	props["title"] = nil
	if registry.Definitions()[0].OutputSchema["properties"].(map[string]any)["title"].(map[string]any)["description"] != "Issue title" {
		t.Fatal("output schema aliases caller")
	}
}

func TestRegistryResultValidation(t *testing.T) {
	for _, test := range []struct {
		name, data     string
		failure, valid bool
	}{
		{"object", `{"text":"ok"}`, false, true},
		{"partial", `{"text":"partial"}`, true, true},
		{"failure without data", "", true, true},
		{"nil success", "", false, false},
		{"null", "null", false, false},
		{"string", `"wrong"`, false, false},
		{"wrong field", `{"text":4}`, false, false},
		{"invalid partial", `{"text":4}`, true, false},
		{"malformed partial", `{`, true, false},
		{"missing required", `{}`, false, false},
		{"extra field", `{"text":"ok","extra":1}`, false, false},
		{"trailing", `{"text":"ok"} {}`, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure := errors.New("controlled failure")
			defined := tooltest.Fixture{Spec: tool.Definition{Name: "test", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				var err error
				if test.failure {
					err = failure
				}
				return json.RawMessage(test.data), err
			}}
			r, err := tool.NewRegistry([]tool.Tool{defined})
			if err != nil {
				t.Fatal(err)
			}
			data, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "test", Arguments: json.RawMessage(`{}`)}))
			if !test.valid {
				if err == nil || data.Data != nil {
					t.Fatalf("invalid output passed: %v %v", data, err)
				}
				return
			}
			if test.failure && !errors.Is(err, failure) {
				t.Fatalf("failure lost: %v", err)
			}
			if !test.failure && err != nil {
				t.Fatal(err)
			}
			if string(data.Data) != test.data {
				t.Fatalf("data=%v", data)
			}
		})
	}
}

func TestOutputSchemaRequired(t *testing.T) {
	for _, schema := range []map[string]any{nil, {"type": "string"}, {"type": "object", "properties": map[string]any{"text": map[string]any{"type": "invalid"}}}} {
		_, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "test", Parameters: map[string]any{"type": "object"}, OutputSchema: schema}}})
		if err == nil {
			t.Fatalf("accepted output schema: %v", schema)
		}
	}
}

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
		if err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: json.RawMessage(args)})); err != nil {
			t.Errorf("valid %s: %v", args, err)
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
		err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "checked", Arguments: json.RawMessage(input)}))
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

// BenchmarkDecodeArguments measures strict typed decoding of fixed small and
// file-content arguments, excluding schema validation and tool execution.
func BenchmarkDecodeArguments(b *testing.B) {
	type arguments struct {
		Value string `json:"value"`
		Count int64  `json:"count"`
	}
	for _, test := range []struct {
		name string
		size int
	}{{"small", 16}, {"content64KiB", 64 << 10}} {
		b.Run(test.name, func(b *testing.B) {
			want := arguments{Value: strings.Repeat("x", test.size), Count: 9007199254740993}
			raw, err := json.Marshal(want)
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				var got arguments
				if err := tool.DecodeArguments(raw, &got); err != nil {
					b.Fatal(err)
				}
				if got != want {
					b.Fatalf("decoded arguments differ from the input")
				}
			}
		})
	}
}

type bindingTarget struct{ text string }

func (t *bindingTarget) Definition() tool.Definition {
	return tool.Definition{Name: "target", Parameters: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}
}
func (t *bindingTarget) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{Data: tool.Text(t.text)}, nil
}

func TestPolicyReplacementDoesNotRetainOldBoundTargets(t *testing.T) {
	target := &bindingTarget{text: "original"}
	previous := []weak.Pointer[bindingTarget]{weak.Make(target)}
	var selected tool.Tool = target
	for i := range 10 {
		var err error
		selected, err = tool.WithExecution(selected, tool.ExecutionOptions{Mode: tool.ModelChoice})
		if err != nil {
			t.Fatal(err)
		}
		target = &bindingTarget{text: fmt.Sprintf("latest-%d", i)}
		selected, err = tool.Rebind(selected, target)
		if err != nil {
			t.Fatal(err)
		}
		if i < 9 {
			previous = append(previous, weak.Make(target))
		}
	}
	runtime.GC()
	for i, ref := range previous {
		if ref.Value() != nil {
			t.Errorf("replacement retained old target %d", i)
		}
	}
	data, err := selected.Execute(tool.Context{Context: t.Context()}, json.RawMessage(`{}`))
	if err != nil || string(data.Data) != `{"text":"latest-9"}` {
		t.Fatalf("data=%v err=%v", data, err)
	}
}
