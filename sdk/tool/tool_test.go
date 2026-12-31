package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestRegistryLookup(t *testing.T) {
	definition := tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}}, OutputSchema: tool.TextSchema()}
	r, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: definition}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Lookup("echo"); !ok {
		t.Fatal("registered tool missing")
	}
	if missing, ok := r.Lookup("missing"); ok || missing != nil {
		t.Fatal("unknown lookup succeeded")
	}
}

func TestArgumentValidation(t *testing.T) {
	type arguments struct {
		Value string `json:"value"`
		Count int64  `json:"count"`
	}
	for _, test := range []struct {
		name, input string
		want        arguments
		valid       bool
	}{
		{name: "empty object", input: `{}`, valid: true},
		{name: "JSON whitespace", input: " \t\r\n{\"value\":\"hello\"}\n\r\t ", want: arguments{Value: "hello"}, valid: true},
		{name: "escapes and exact integer", input: `{"value":"line\n\"quoted\" 中文","count":9007199254740993}`, want: arguments{Value: "line\n\"quoted\" 中文", Count: 9007199254740993}, valid: true},
		{name: "empty"},
		{name: "whitespace only", input: " \t\r\n"},
		{name: "null", input: `null`},
		{name: "array", input: `[]`},
		{name: "string", input: `"text"`},
		{name: "number", input: `12`},
		{name: "boolean", input: `true`},
		{name: "incomplete object", input: `{`},
		{name: "incomplete value", input: `{"value":`},
		{name: "unknown field", input: `{"unknown":1}`},
		{name: "wrong field type", input: `{"value":1}`},
		{name: "overflow", input: `{"count":9223372036854775808}`},
		{name: "trailing object", input: `{} {}`},
		{name: "trailing scalar", input: `{} true`},
		{name: "trailing garbage", input: `{} x`},
		{name: "leading non-JSON whitespace", input: "\u00a0{}"},
		{name: "trailing non-JSON whitespace", input: "{}\u00a0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got arguments
			err := tool.DecodeArguments(json.RawMessage(test.input), &got)
			if (err == nil) != test.valid {
				t.Fatalf("DecodeArguments(%q): %v", test.input, err)
			}
			if test.valid && got != test.want {
				t.Fatalf("arguments = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestRegistryNestedSchemaOwnershipAndNumbers(t *testing.T) {
	definition := tool.Definition{Name: "echo", Parameters: map[string]any{
		"type": "object", "required": []any{"value"},
		"properties": map[string]any{"value": map[string]any{"type": "integer", "minimum": int64(9007199254740993)}},
	}, OutputSchema: tool.TextSchema(),
	}
	registry, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: definition}})
	if err != nil {
		t.Fatal(err)
	}
	definition.Parameters["required"].([]any)[0] = "changed"
	definition.Parameters["properties"].(map[string]any)["value"].(map[string]any)["minimum"] = int64(0)
	inspection := registry.Definitions()
	inspection[0].Parameters["required"].([]any)[0] = "changed inspection"
	inspection[0].Parameters["properties"].(map[string]any)["value"].(map[string]any)["minimum"] = int64(0)
	retained := registry.Definitions()
	if retained[0].Parameters["required"].([]any)[0] != "value" {
		t.Fatal("nested schema slice aliases a caller")
	}
	encoded, err := json.Marshal(retained[0].Parameters["properties"].(map[string]any)["value"])
	if err != nil {
		t.Fatal(err)
	}
	var value struct{ Minimum json.Number }
	if err := json.Unmarshal(encoded, &value); err != nil {
		t.Fatal(err)
	}
	if value.Minimum.String() != "9007199254740993" {
		t.Fatalf("schema number lost precision: %s", encoded)
	}
}

func TestRegisteredToolExecutionCostDoesNotGrow(t *testing.T) {
	typed, err := tooltest.New("echo", "Echo", func(tool.Context, struct{}) (tool.TextResult, error) {
		return tool.TextResult{Text: strings.Repeat("x", 1024)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := tool.Text(strings.Repeat("x", 1024))
	explicit := tooltest.Fixture{Spec: typed.Definition(), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return payload, nil }}
	for name, initial := range map[string]tool.Tool{"typed": typed, "explicit": explicit} {
		t.Run(name, func(t *testing.T) {
			registry, err := tool.NewRegistry([]tool.Tool{initial})
			if err != nil {
				t.Fatal(err)
			}
			registered, _ := registry.Lookup("echo")
			allocations := func(selected tool.Tool) float64 {
				return testing.AllocsPerRun(10, func() {
					data, err := selected.Execute(tool.Context{Context: t.Context()}, json.RawMessage(`{}`))
					if err != nil || string(data.Data) != string(payload) {
						t.Fatalf("data=%v err=%v", data, err)
					}
				})
			}
			before := allocations(registered)
			for range 100 {
				registry, err = tool.NewRegistry([]tool.Tool{registered})
				if err != nil {
					t.Fatal(err)
				}
				registered, _ = registry.Lookup("echo")
			}
			after := allocations(registered)
			if after > before+5 {
				t.Fatalf("allocations grew after registration: %.0f -> %.0f", before, after)
			}
		})
	}
}

type preparingTool struct{ tool.Tool }

func (preparingTool) ExecutionOptions() tool.ExecutionOptions {
	return tool.ExecutionOptions{Lifetime: work.RunLifetime, Timeout: time.Minute}
}
func (t preparingTool) PrepareArguments(raw json.RawMessage) (tool.PreparedCall, error) {
	return tool.PreparedCall{Arguments: json.RawMessage(`{"value":9007199254740993}`), Options: t.ExecutionOptions()}, nil
}

type foregroundTool struct{ tool.Tool }

func (foregroundTool) RequiresForeground() bool { return true }

type foregroundBaseTool struct{ foregroundTool }

func (t foregroundBaseTool) ExecutionBase() tool.Tool { return t.Tool }

func TestExecutionReplacementRetainsCustomForegroundRequirement(t *testing.T) {
	original := foregroundBaseTool{foregroundTool{executionBase()}}
	bound, err := tool.WithExecution(original, tool.ExecutionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []tool.ExecutionMode{tool.BackgroundOnly, tool.ModelChoice} {
		if _, err := tool.WithExecution(bound, tool.ExecutionOptions{Mode: mode}); err == nil {
			t.Fatalf("mode %v accepted after custom execution base lost foreground marker", mode)
		}
	}
}

type customBaseTool struct {
	tool.Tool
	base tool.Tool
}

func (t customBaseTool) ExecutionBase() tool.Tool { return t.base }

func TestRebindSeparatesCustomBaseSchemas(t *testing.T) {
	advertised := tool.Definition{Name: "check",
		Parameters:   map[string]any{"type": "object", "title": "advertised input"},
		OutputSchema: map[string]any{"type": "object", "title": "advertised output"},
	}
	base := tool.Definition{Name: "check",
		Parameters:   map[string]any{"type": "object", "description": "business input"},
		OutputSchema: map[string]any{"type": "object", "description": "business output"},
	}
	custom := customBaseTool{Tool: tooltest.Fixture{Spec: advertised}, base: tooltest.Fixture{Spec: base}}
	registry, err := tool.NewRegistry([]tool.Tool{custom})
	if err != nil {
		t.Fatal(err)
	}
	original, _ := registry.Lookup("check")
	bound, err := tool.Rebind(original, tooltest.Fixture{})
	if err != nil {
		t.Fatal(err)
	}
	if got := original.Definition(); !reflect.DeepEqual(got, advertised) {
		t.Errorf("original definition changed: got %+v, want %+v", got, advertised)
	}
	business, err := tool.WithExecution(bound, tool.ExecutionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := business.Definition(); !reflect.DeepEqual(got, base) {
		t.Errorf("base definition: got %+v, want %+v", got, base)
	}
}

func TestRebindPreservesSchemaAndCustomPreparation(t *testing.T) {
	original := preparingTool{executionBase()}
	replacement := tooltest.Fixture{Spec: tool.Definition{Name: "ignored"}, Fn: func(_ tool.Context, args json.RawMessage) (json.RawMessage, error) {
		if string(args) != `{"value":9007199254740993}` {
			t.Errorf("custom preparation lost: %s", args)
		}
		return tool.Text("bound"), nil
	}}
	bound, err := tool.Rebind(original, replacement)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := bound.Definition()
	snapshot.Parameters["properties"].(map[string]any)["value"] = map[string]any{"type": "string"}
	snapshot.OutputSchema["required"] = nil
	registry, err := tool.NewRegistry([]tool.Tool{bound})
	if err != nil {
		t.Fatal(err)
	}
	call := model.NewToolCall(model.ToolCallInput{Name: "check", Arguments: json.RawMessage(`{"value":1}`)})
	prepared, err := registry.PrepareCall(call)
	if err != nil || prepared.Background || prepared.Options != original.ExecutionOptions() {
		t.Fatalf("prepared=%+v err=%v", prepared, err)
	}
	data, err := registry.Invoke(tool.Context{Context: t.Context()}, call)
	if err != nil || string(data.Data) != `{"text":"bound"}` {
		t.Fatalf("data=%v err=%v", data, err)
	}
	if err = registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "check", Arguments: json.RawMessage(`{"value":"wrong"}`)})); err == nil {
		t.Fatal("original input schema lost")
	}
	for range 10 {
		bound, err = tool.Rebind(bound, replacement)
		if err != nil {
			t.Fatal(err)
		}
	}
	invalid := tooltest.Fixture{Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"other":true}`), nil
	}}
	bound, err = tool.Rebind(bound, invalid)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := bound.Execute(tool.Context{Context: t.Context()}, json.RawMessage(`{}`)); err == nil || data.Data != nil {
		t.Fatalf("original output schema lost: %v %v", data, err)
	}
	data, err = registry.Invoke(tool.Context{Context: t.Context()}, call)
	if err != nil || string(data.Data) != `{"text":"bound"}` {
		t.Fatalf("rebind changed the original registry: data=%v err=%v", data, err)
	}
}

func TestReboundExecutionPolicyCanBeReplaced(t *testing.T) {
	original, err := tool.WithExecution(executionBase(), tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	replacement := tooltest.Fixture{Fn: func(_ tool.Context, args json.RawMessage) (json.RawMessage, error) {
		if strings.Contains(string(args), "background") {
			t.Error("scheduling field reached implementation")
		}
		return tool.Text("replacement"), nil
	}}
	bound, err := tool.Rebind(original, replacement)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []tool.ExecutionMode{tool.ForegroundOnly, tool.ModelChoice, tool.ForegroundOnly} {
		bound, err = tool.WithExecution(bound, tool.ExecutionOptions{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		registry, err := tool.NewRegistry([]tool.Tool{bound})
		if err != nil {
			t.Fatal(err)
		}
		_, hasBackground := registry.Definitions()[0].Parameters["properties"].(map[string]any)["background"]
		if hasBackground != (mode == tool.ModelChoice) {
			t.Fatalf("mode=%v has background=%v", mode, hasBackground)
		}
		args := json.RawMessage(`{"value":1}`)
		if mode == tool.ModelChoice {
			args = json.RawMessage(`{"value":1,"background":false}`)
		}
		data, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "check", Arguments: args}))
		if err != nil || string(data.Data) != `{"text":"replacement"}` {
			t.Fatalf("data=%v err=%v", data, err)
		}
	}
}

func TestRebindRejectsInvalidTargetsAndRetainsForegroundRestriction(t *testing.T) {
	if _, err := tool.Rebind(nil, executionBase()); err == nil {
		t.Fatal("nil original accepted")
	}
	if _, err := tool.Rebind(executionBase(), nil); err == nil {
		t.Fatal("nil replacement accepted")
	}
	background, err := tool.WithExecution(executionBase(), tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Rebind(background, foregroundTool{executionBase()}); err == nil {
		t.Fatal("foreground replacement accepted in background")
	}
	wrappedForeground, err := tool.WithExecution(foregroundTool{executionBase()}, tool.ExecutionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Rebind(background, wrappedForeground); err == nil {
		t.Fatal("wrapped foreground replacement accepted in background")
	}
	bound, err := tool.Rebind(foregroundTool{executionBase()}, executionBase())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.WithExecution(bound, tool.ExecutionOptions{Mode: tool.ModelChoice}); err == nil {
		t.Fatal("original foreground requirement lost")
	}
}

type descriptionModel string

func (m descriptionModel) ModelID() string { return string(m) }
func (descriptionModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("unexpected generation")
}

func TestDescriptionContextsAreIndependent(t *testing.T) {
	agent := &agentctx.Agent{Name: "original", Session: &agentctx.Session{WorkingDir: "workspace"}, Subagents: []agentctx.SubagentInfo{{Name: "child"}}, BackgroundWork: []work.Info{{Name: "job"}}}
	tools := make([]tool.Tool, 0, 2)
	for _, name := range []string{"first", "second"} {
		tools = append(tools, tooltest.Fixture{Spec: tool.Definition{Name: name, Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), Callbacks: tool.Callbacks{Describe: func(c tool.DescriptionContext) (string, error) {
			if c.Agent.Name != "original" || c.Agent.Session.WorkingDir != "workspace" || c.Agent.Subagents[0].Name != "child" || c.Agent.BackgroundWork[0].Name != "job" {
				t.Errorf("shared callback context: %+v", c.Agent)
			}
			c.Agent.Name = "mutated"
			c.Agent.Session.WorkingDir = "mutated"
			c.Agent.Subagents[0].Name = "mutated"
			c.Agent.BackgroundWork[0].Name = "mutated"
			return name, nil
		}}}})
	}
	r, err := tool.NewRegistry(tools)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ResolveDefinitions(tool.DescriptionContext{Context: t.Context(), Agent: agent}); err != nil {
		t.Fatal(err)
	}
	if agent.Name != "original" || agent.Session.WorkingDir != "workspace" || agent.Subagents[0].Name != "child" || agent.BackgroundWork[0].Name != "job" {
		t.Fatal("caller context mutated")
	}
}

func TestDescriptionSnapshotsAndWrappers(t *testing.T) {
	calls := 0
	base, err := tooltest.New("dynamic", "static", func(tool.Context, struct{}) (tool.TextResult, error) { return tool.TextResult{Text: "ok"}, nil }, tooltest.WithDescriptionCallback(func(c tool.DescriptionContext) (string, error) {
		calls++
		id := c.Agent.Parameters.Model.ModelID()
		if c.Agent.Name != "original" || c.Agent.Session.WorkingDir != "workspace" {
			t.Errorf("snapshot leaked: %+v", c.Agent)
		}
		c.Agent.Name = "changed"
		c.Agent.Session.WorkingDir = "changed"
		return id, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := tool.WithExecution(base, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	r, err := tool.NewRegistry([]tool.Tool{wrapped})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("callback ran during registration")
	}
	c := tool.DescriptionContext{Context: t.Context(), Agent: &agentctx.Agent{Name: "original", Session: &agentctx.Session{WorkingDir: "workspace"}, Parameters: agentctx.AgentParameters{Model: descriptionModel("first")}}}
	for _, id := range []string{"first", "second"} {
		c.Agent.Parameters.Model = descriptionModel(id)
		defs, err := r.ResolveDefinitions(c)
		if err != nil {
			t.Fatal(err)
		}
		if len(defs) != 1 || defs[0].Description() != id {
			t.Fatalf("definitions: %+v", defs)
		}
		var parameters map[string]any
		if err := defs[0].Parameters().Decode(&parameters); err != nil {
			t.Fatal(err)
		}
		if _, ok := parameters["properties"].(map[string]any)["background"]; !ok {
			t.Fatal("execution arguments lost")
		}
		editable := defs[0].Input()
		editable.OutputSchema["type"] = "string"
		b, err := json.Marshal(defs)
		if err != nil {
			t.Fatal(err)
		}
		var wire []map[string]json.RawMessage
		if err := json.Unmarshal(b, &wire); err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(wire[0]))
		for key := range wire[0] {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if len(keys) != 4 || keys[0] != "description" || keys[1] != "name" || keys[2] != "output_schema" || keys[3] != "parameters" {
			t.Fatalf("unexpected wire fields: %v", keys)
		}
	}
	if calls != 2 || c.Agent.Name != "original" || r.Definitions()[0].OutputSchema["type"] != "object" {
		t.Fatal("resolution mutated state")
	}
}

func TestDescriptionFailureAndEmptyReplacement(t *testing.T) {
	failure := errors.New("description failed")
	for _, tc := range []struct {
		name     string
		callback tool.DescriptionCallback
		want     string
		err      error
	}{
		{"static", nil, "static", nil},
		{"empty", func(tool.DescriptionContext) (string, error) { return "", nil }, "", nil},
		{"error", func(tool.DescriptionContext) (string, error) { return "", failure }, "", failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "example", Description: "static", Callbacks: tool.Callbacks{Describe: tc.callback}, Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}}})
			if err != nil {
				t.Fatal(err)
			}
			defs, err := r.ResolveDefinitions(tool.DescriptionContext{Context: t.Context()})
			if !errors.Is(err, tc.err) {
				t.Fatalf("error=%v, want %v", err, tc.err)
			}
			if err == nil && defs[0].Description() != tc.want {
				t.Fatalf("description=%q", defs[0].Description())
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := r.ResolveDefinitions(tool.DescriptionContext{Context: ctx}); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation: %v", err)
			}
		})
	}
}

func TestRegistryOwnsResultBytesAndRecoversPanic(t *testing.T) {
	original := tool.Text("original")
	defined := tooltest.Fixture{Spec: tool.Definition{Name: "owned", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return original, nil }}
	r, err := tool.NewRegistry([]tool.Tool{defined})
	if err != nil {
		t.Fatal(err)
	}
	data, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "owned", Arguments: json.RawMessage(`{}`)}))
	if err != nil {
		t.Fatal(err)
	}
	original[0] = 'x'
	if string(data.Data) != `{"text":"original"}` {
		t.Fatal("returned data aliases implementation")
	}
	defined.Fn = func(tool.Context, json.RawMessage) (json.RawMessage, error) { panic("private panic payload") }
	r, err = tool.NewRegistry([]tool.Tool{defined})
	if err != nil {
		t.Fatal(err)
	}
	data, err = r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "owned", Arguments: json.RawMessage(`{}`)}))
	if err == nil || err.Error() != "tool panic" || data.Data != nil {
		t.Fatalf("panic leaked: %v %v", data, err)
	}
}
