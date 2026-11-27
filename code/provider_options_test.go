package code_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/code"
)

func TestSelectModelAcceptsCompiledProviderOptions(t *testing.T) {
	fixtures := map[string]string{
		"openai":     `{"reasoning":{"effort":"low"},"temperature":1}`,
		"anthropic":  `{"thinking":{"type":"disabled"},"temperature":0.5}`,
		"google":     `{"thinking_level":"low","seed":42}`,
		"openrouter": `{"reasoning":{"enabled":true},"provider":{"sort":"latency","allow_fallbacks":false},"temperature":0.75}`,
		"inception":  `{"reasoning_effort":"low","temperature":0.75}`,
	}
	bindings, err := code.ConfigureClients(code.Bindings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range code.Providers() {
		t.Run(name, func(t *testing.T) {
			options, err := code.NewModelOptions(name)
			if err != nil {
				t.Fatal(err)
			}
			value := reflect.ValueOf(options)
			if value.Kind() != reflect.Pointer || value.IsNil() {
				t.Fatalf("options factory returned %T", options)
			}
			fixture, ok := fixtures[name]
			if !ok {
				t.Fatalf("missing provider fixture %s", name)
			}
			if err := json.Unmarshal([]byte(fixture), options); err != nil {
				t.Fatal(err)
			}
			for _, input := range []any{options, value.Elem().Interface(), nil} {
				client, err := code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: "test-model", Options: input}, bindings.Clients)
				if err != nil {
					t.Fatalf("options %T: %v", input, err)
				}
				if client.ModelID() != "test-model" {
					t.Fatalf("model ID %q", client.ModelID())
				}
			}

			// A recognized type with invalid values proves options reach validation.
			invalid, _ := code.NewModelOptions(name)
			field := reflect.ValueOf(invalid).Elem().FieldByName("Temperature")
			if field.IsValid() {
				if err := json.Unmarshal([]byte(`{"temperature":-1}`), invalid); err != nil {
					t.Fatal(err)
				}
				if _, err := code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: "test-model", Options: invalid}, bindings.Clients); err == nil {
					t.Fatal("provider options bypassed constructor validation")
				}
			}
			if _, err := code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: "test-model", Options: struct{}{}}, bindings.Clients); err == nil {
				t.Fatal("wrong options type accepted")
			}
		})
	}
	if _, err := code.NewModelOptions("not-compiled"); err == nil {
		t.Fatal("unknown provider accepted")
	}
}
