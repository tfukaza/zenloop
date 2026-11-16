package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

type descriptionModel string

func (m descriptionModel) ModelID() string { return string(m) }
func (descriptionModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("unexpected generation")
}

func TestDescriptionContextsAreIndependent(t *testing.T) {
	agent := &agentctx.Agent{Name: "original", Session: &agentctx.Session{WorkingDir: "workspace"}, Subagents: []agentctx.SubagentInfo{{Name: "child"}}, BackgroundWork: []work.Info{{Name: "job"}}}
	tools := make([]tool.Tool, 0, 2)
	for _, name := range []string{"first", "second"} {
		tools = append(tools, tooltest.Fixture{Spec: tool.Definition{Name: name, Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), DescriptionCallback: func(c tool.DescriptionContext) (string, error) {
			if c.Agent.Name != "original" || c.Agent.Session.WorkingDir != "workspace" || c.Agent.Subagents[0].Name != "child" || c.Agent.BackgroundWork[0].Name != "job" {
				t.Errorf("shared callback context: %+v", c.Agent)
			}
			c.Agent.Name = "mutated"
			c.Agent.Session.WorkingDir = "mutated"
			c.Agent.Subagents[0].Name = "mutated"
			c.Agent.BackgroundWork[0].Name = "mutated"
			return name, nil
		}}})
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
			r, err := tool.NewRegistry([]tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "example", Description: "static", DescriptionCallback: tc.callback, Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}}})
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
