package skill_test

import (
	"encoding/json"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/work"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func bundledScript() tooltest.Fixture {
	return tooltest.Fixture{Spec: tool.Definition{
		Name: "echo", Description: "Echo an integer.",
		Parameters:   map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "integer"}}, "required": []any{"value"}, "additionalProperties": false},
		OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "integer"}}, "required": []any{"value"}, "additionalProperties": false},
	}, Fn: func(_ tool.Context, raw json.RawMessage) (json.RawMessage, error) { return raw, nil }}
}

func TestBundledSkillLoadsMetadataWithoutReferenceBodies(t *testing.T) {
	script := bundledScript()
	catalog, err := skill.NewCatalog([]skill.Definition{{
		Name: "compiled", Description: "Compiled example", Instructions: "Follow COMPILED_INSTRUCTIONS.",
		Files:   fstest.MapFS{"references/guide.md": &fstest.MapFile{Data: []byte("REFERENCE_BODY_MUST_STAY_LAZY")}},
		Scripts: []tool.Tool{script},
	}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := catalog.LoadTool().Execute(skillContext(t, t.TempDir()), json.RawMessage(`{"name":"compiled"}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Name         string            `json:"name"`
		URI          string            `json:"uri"`
		Instructions string            `json:"instructions"`
		Scripts      []tool.Definition `json:"scripts"`
	}
	if err := json.Unmarshal(raw.Data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "compiled" || !strings.HasPrefix(got.URI, "skills://compiled/") || !strings.Contains(got.Instructions, "COMPILED_INSTRUCTIONS") {
		t.Fatalf("loaded skill metadata: %v", raw)
	}
	if len(got.Scripts) != 1 || got.Scripts[0].Name != "echo" || got.Scripts[0].Description != "Echo an integer." {
		t.Fatalf("script descriptions: %v", raw)
	}
	want := script.Definition()
	if !reflect.DeepEqual(got.Scripts[0].Parameters, want.Parameters) || !reflect.DeepEqual(got.Scripts[0].OutputSchema, want.OutputSchema) {
		t.Fatalf("script schemas: %+v", got.Scripts[0])
	}
	if !strings.Contains(string(raw.Data), "references/guide.md") || strings.Contains(string(raw.Data), "REFERENCE_BODY_MUST_STAY_LAZY") {
		t.Fatalf("references must be listed without reading their content: %v", raw)
	}
}

func TestBundledSkillDefinitionValidation(t *testing.T) {
	valid := skill.Definition{Name: "compiled", Description: "Compiled example", Instructions: "Do the task."}
	cases := map[string]skill.Definition{}
	both := valid
	both.Path = "compiled/SKILL.md"
	cases["both backing forms"] = both
	conflict := valid
	conflict.Files = fstest.MapFS{"SKILL.md": &fstest.MapFile{Data: []byte("conflicting instructions")}}
	cases["conflicting virtual skill file"] = conflict
	duplicate := valid
	duplicate.Scripts = []tool.Tool{bundledScript(), bundledScript()}
	cases["duplicate script name"] = duplicate
	diskFiles := valid
	diskFiles.Instructions = ""
	diskFiles.Path = "compiled/SKILL.md"
	diskFiles.Files = fstest.MapFS{}
	cases["files on disk form"] = diskFiles
	diskScripts := valid
	diskScripts.Instructions = ""
	diskScripts.Path = "compiled/SKILL.md"
	diskScripts.Scripts = []tool.Tool{bundledScript()}
	cases["compiled scripts on disk form"] = diskScripts
	for name, definition := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := skill.NewCatalog([]skill.Definition{definition}); err == nil {
				t.Fatal("invalid definition accepted")
			}
		})
	}
	if _, err := skill.NewCatalog([]skill.Definition{valid}); err != nil {
		t.Fatal(err)
	}
}

func TestBundledSkillSnapshotsScriptSchemas(t *testing.T) {
	script := bundledScript()
	definitions := []skill.Definition{{Name: "compiled", Description: "Original", Instructions: "Original instructions", Scripts: []tool.Tool{script}}}
	catalog, err := skill.NewCatalog(definitions)
	if err != nil {
		t.Fatal(err)
	}
	script.Spec.Parameters["properties"].(map[string]any)["value"].(map[string]any)["type"] = "string"
	script.Spec.OutputSchema["properties"].(map[string]any)["value"].(map[string]any)["type"] = "string"
	definitions[0].Instructions = "Mutated instructions"
	definitions[0].Scripts[0] = nil
	assertOriginal := func() {
		t.Helper()
		got := catalog.Skills()
		if got[0].Instructions != "Original instructions" || got[0].Scripts[0] == nil {
			t.Fatalf("caller mutation changed catalog: %+v", got[0])
		}
		spec := got[0].Scripts[0].Definition()
		for _, schema := range []map[string]any{spec.Parameters, spec.OutputSchema} {
			if schema["properties"].(map[string]any)["value"].(map[string]any)["type"] != "integer" {
				t.Fatalf("schema was not snapshotted: %+v", schema)
			}
		}
	}
	assertOriginal()
	snapshot := catalog.Skills()
	snapshot[0].Instructions = "Mutated snapshot"
	snapshot[0].Scripts[0].Definition().Parameters["properties"].(map[string]any)["value"].(map[string]any)["type"] = "boolean"
	snapshot[0].Scripts[0] = nil
	assertOriginal()
}

func TestBundledScriptMetadataUsesSymbolicPolicyAndDynamicDescription(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode tool.ExecutionMode
		want string
	}{{"foreground", tool.ForegroundOnly, "foreground_only"}, {"background", tool.BackgroundOnly, "background_only"}, {"choice", tool.ModelChoice, "model_choice"}} {
		t.Run(tc.name, func(t *testing.T) {
			callbackCalls := 0
			script := bundledScript()
			script.Spec.DescriptionCallback = func(c tool.DescriptionContext) (string, error) {
				callbackCalls++
				if c.Agent == nil || c.Agent.Name != "caller" {
					t.Errorf("description caller: %+v", c.Agent)
				}
				c.Agent.Name = "MUTATED"
				return "Dynamic script description", nil
			}
			wrapped, err := tool.WithExecution(script, tool.ExecutionOptions{Mode: tc.mode, Lifetime: work.TaskLifetime, Timeout: 3 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := skill.NewCatalog([]skill.Definition{{Name: "compiled", Description: "Compiled", Instructions: "Use echo", Scripts: []tool.Tool{wrapped}}})
			if err != nil {
				t.Fatal(err)
			}
			if callbackCalls != 0 {
				t.Fatal("registration eagerly invoked script description")
			}
			c := skillContext(t, t.TempDir())
			c.Agent = &agentctx.Agent{Name: "caller"}
			raw, err := catalog.LoadTool().Execute(c, json.RawMessage(`{"name":"compiled"}`))
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Scripts []struct {
					Description string
					Execution   struct{ Mode, Lifetime, Timeout string }
				}
			}
			if err := json.Unmarshal(raw.Data, &got); err != nil {
				t.Fatal(err)
			}
			if callbackCalls != 1 || c.Agent.Name != "caller" || len(got.Scripts) != 1 {
				t.Fatalf("description snapshot contract: calls=%d caller=%v metadata=%v", callbackCalls, c.Agent.Name, raw)
			}
			scriptMetadata := got.Scripts[0]
			if scriptMetadata.Description != "Dynamic script description" || scriptMetadata.Execution.Mode != tc.want || scriptMetadata.Execution.Lifetime != "task" || scriptMetadata.Execution.Timeout != "3s" {
				t.Fatalf("script metadata: %v", raw)
			}
		})
	}
}
