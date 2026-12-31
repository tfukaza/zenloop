// Package tooltest supplies configurable tools and shared helpers for deterministic SDK tests.
package tooltest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// Fixture is a tool whose definition and behavior a test supplies directly.
type Fixture struct {
	Spec tool.Definition
	Fn   func(tool.Context, json.RawMessage) (json.RawMessage, error)
}

// Definition returns Spec; its schema maps stay shared with the supplying test.
func (t Fixture) Definition() tool.Definition { return t.Spec }

// Execute runs Fn and returns its JSON as the result data.
func (t Fixture) Execute(ctx tool.Context, args json.RawMessage) (tool.Result, error) {
	if t.Fn == nil {
		return tool.Result{}, fmt.Errorf("tool %q has no implementation", t.Spec.Name)
	}
	data, err := t.Fn(ctx, args)
	return tool.Result{Data: data}, err
}

// Search returns a developer search fixture with a fixed list of matches.
func Search(names ...string) Fixture {
	if names == nil {
		names = []string{}
	}
	data, _ := json.Marshal(tool.SearchResult{Tools: names})
	return Fixture{
		Spec: tool.Definition{Name: model.ToolSearchName, Description: "Find matching fixture tools.", Parameters: map[string]any{"type": "object"}},
		Fn:   func(tool.Context, json.RawMessage) (json.RawMessage, error) { return bytes.Clone(data), nil },
	}
}

// Context opens dir as a session workspace that is closed when the test ends. The
// returned context's agent session reports the workspace's working directory.
func Context(t testing.TB, dir string) tool.Context {
	t.Helper()
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	return tool.Context{Context: t.Context(), Files: files, Agent: &agentctx.Agent{Session: &agentctx.Session{WorkingDir: files.WorkingDir()}}}
}

// CheckSchemaContracts compares each tool's parameter and output schemas with the
// golden JSON object at path, keyed by tool name. A tool without an entry and an
// entry without a tool both fail.
func CheckSchemaContracts(t *testing.T, path string, tools ...tool.Tool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]json.RawMessage
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range tools {
		d := candidate.Definition()
		expectedSchema, ok := want[d.Name]
		if !ok {
			t.Errorf("missing schema for %q", d.Name)
			continue
		}
		delete(want, d.Name)
		t.Run(d.Name, func(t *testing.T) {
			got, err := json.Marshal(map[string]any{"parameters": d.Parameters, "output_schema": d.OutputSchema})
			if err != nil {
				t.Fatal(err)
			}
			var expected any
			decoder := json.NewDecoder(bytes.NewReader(expectedSchema))
			decoder.UseNumber()
			if err := decoder.Decode(&expected); err != nil {
				t.Fatal(err)
			}
			normalized, err := json.Marshal(expected)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, normalized) {
				t.Fatalf("schema contract changed: got %s; want %s", got, normalized)
			}
		})
	}
	for name := range want {
		t.Errorf("unexpected schema for %q", name)
	}
}

func New[Input, Output any](name, description string, fn func(tool.Context, Input) (Output, error), options ...Option) (tool.Tool, error) {
	input, err := tool.Schema[Input]()
	if err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	output, err := tool.Schema[Output]()
	if err != nil {
		return nil, fmt.Errorf("output: %w", err)
	}
	if input["type"] != "object" || output["type"] != "object" {
		return nil, fmt.Errorf("input and output must be structs or string-keyed maps")
	}
	if fn == nil {
		return nil, fmt.Errorf("tool function is required")
	}
	f := Fixture{Spec: tool.Definition{Name: name, Description: description, Parameters: input, OutputSchema: output}, Fn: func(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
		var args Input
		if err := tool.DecodeArguments(raw, &args); err != nil {
			return nil, err
		}
		value, err := fn(ctx, args)
		b, encodeErr := json.Marshal(value)
		if encodeErr != nil {
			return nil, fmt.Errorf("cannot encode tool result")
		}
		if string(b) == "null" && err != nil {
			return nil, err
		}
		return b, err
	}}
	for _, option := range options {
		f.Spec.Callbacks.Describe = option.descriptionCallback
	}
	registry, err := tool.NewRegistry([]tool.Tool{f})
	if err != nil {
		return nil, err
	}
	t, _ := registry.Lookup(name)
	return t, nil
}

// Option configures a typed tool's executable definition.
type Option struct{ descriptionCallback tool.DescriptionCallback }

// WithDescriptionCallback replaces static guidance at rendering time.
func WithDescriptionCallback(callback tool.DescriptionCallback) Option {
	return Option{descriptionCallback: callback}
}
