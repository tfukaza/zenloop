package skill_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/work"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func writeSkill(t *testing.T, root, name, content string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func skillContext(t *testing.T, dir string) tool.Context {
	t.Helper()
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := files.Close(); err != nil {
			t.Error(err)
		}
	})
	return tool.Context{Context: t.Context(), Files: files}
}

func TestLoadSkillBoundsAndEncoding(t *testing.T) {
	const content = "---\nname: example\ndescription: Example\n---\né"
	for _, tc := range []struct {
		name, content, errorText string
		limit                    int64
	}{
		{name: "exact UTF-8 byte limit", content: content, limit: int64(len(content))},
		{name: "one byte over limit", content: content, limit: int64(len(content) - 1), errorText: "limit"},
		{name: "invalid UTF-8 body", content: content + "\xff", errorText: "UTF-8"},
		{name: "negative limit", content: content, limit: -1, errorText: "limit"},
		{name: "overflowing limit", content: content, limit: 1<<63 - 1, errorText: "limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeSkill(t, root, "example", tc.content)
			ctx := skillContext(t, root)
			catalog, err := skill.NewCatalog([]skill.Definition{{Name: "example", Description: "Example", Path: filepath.Join("example", "SKILL.md")}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := (skill.LoadSkill{Catalog: catalog, MaxBytes: tc.limit}).Execute(ctx, json.RawMessage(`{"name":"example"}`))
			if tc.errorText != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errorText) || len(got.Data) != 0 {
					t.Fatalf("load: content=%v error=%v; want %v error and no content", got, err, tc.errorText)
				}
			} else if err != nil || decodedSkill(t, got.Data).Instructions != tc.content {
				t.Fatalf("load: content=%v error=%v; want complete skill content", got, err)
			}
		})
	}
	t.Run("cancellation", func(t *testing.T) {
		root := t.TempDir()
		writeSkill(t, root, "example", content)
		ctx := skillContext(t, root)
		catalog, err := skill.NewCatalog([]skill.Definition{{Name: "example", Description: "Example", Path: filepath.Join("example", "SKILL.md")}})
		if err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		ctx.Context = canceled
		if _, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"example"}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled load: %v", err)
		}
	})
}

func TestLoadRechecksSkillPath(t *testing.T) {
	for _, outside := range []bool{false, true} {
		t.Run(map[bool]string{false: "internal symlink", true: "escaping symlink"}[outside], func(t *testing.T) {
			dir := t.TempDir()
			path := writeSkill(t, dir, "example", "---\nname: example\ndescription: Example\n---\nORIGINAL")
			ctx := skillContext(t, dir)
			catalog, err := skill.NewCatalog([]skill.Definition{{Name: "example", Description: "Example", Path: filepath.Join("example", "SKILL.md")}})
			if err != nil {
				t.Fatal(err)
			}
			targetDir := filepath.Dir(path)
			if outside {
				targetDir = t.TempDir()
			}
			target := filepath.Join(targetDir, "replacement.md")
			if err := os.WriteFile(target, []byte("REPLACEMENT"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			relative, err := filepath.Rel(filepath.Dir(path), target)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(relative, path); err != nil {
				t.Fatal(err)
			}
			got, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"example"}`))
			if outside {
				if err == nil {
					t.Fatalf("escaping symlink returned %v", got)
				}
				return
			}
			if err != nil || decodedSkill(t, got.Data).Instructions != "REPLACEMENT" {
				t.Fatalf("replacement not loaded: %v, %v", got, err)
			}
		})
	}
}

func TestCatalogMetadataAndLazyFiles(t *testing.T) {
	root := t.TempDir()
	definitions := []skill.Definition{{Name: "example", Description: "Original description", Path: filepath.Join("example", "SKILL.md")}}
	catalog, err := skill.NewCatalog(definitions)
	if err != nil {
		t.Fatal(err)
	}
	definitions[0] = skill.Definition{Name: "changed", Description: "Changed", Path: "changed/SKILL.md"}
	items := catalog.Skills()
	if len(items) != 1 || items[0].Name != "example" || items[0].Description != "Original description" || items[0].Path != filepath.Join("example", "SKILL.md") {
		t.Fatalf("catalog metadata: %+v", items)
	}
	items[0].Description = "changed snapshot"
	if catalog.Skills()[0].Description != "Original description" {
		t.Fatal("catalog exposes mutable metadata")
	}
	ctx := skillContext(t, root)
	if _, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"example"}`)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing skill file: %v", err)
	}
	const content = "---\nname: example\ndescription: Original description\n---\nInstructions loaded after catalog creation."
	writeSkill(t, root, "example", content)
	got, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"example"}`))
	want := skill.LoadResult{Name: "example", Directory: "example", Instructions: content}
	if err != nil || decodedSkill(t, got.Data) != want {
		t.Fatalf("load: %v, %v; want %v", got, err, want)
	}
	if _, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"missing"}`)); err == nil {
		t.Fatal("unknown skill accepted")
	}
}

func TestCatalogRejectsInvalidMetadata(t *testing.T) {
	valid := skill.Definition{Name: "example", Description: "Example", Path: "example/SKILL.md"}
	for name, definitions := range map[string][]skill.Definition{
		"duplicate name":            {valid, valid},
		"invalid name":              {{Name: "EXAMPLE", Description: "Example", Path: "example/SKILL.md"}},
		"long name":                 {{Name: strings.Repeat("x", 65), Description: "Example", Path: "example/SKILL.md"}},
		"blank description":         {{Name: "example", Description: " ", Path: "example/SKILL.md"}},
		"long description":          {{Name: "example", Description: strings.Repeat("é", 1025), Path: "example/SKILL.md"}},
		"invalid UTF-8 description": {{Name: "example", Description: "bad\xff", Path: "example/SKILL.md"}},
		"empty path":                {{Name: "example", Description: "Example"}},
		"other filename":            {{Name: "example", Description: "Example", Path: "example/prompt.md"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := skill.NewCatalog(definitions); err == nil {
				t.Fatal("invalid metadata accepted")
			}
		})
	}
	empty, err := skill.NewCatalog(nil)
	if err != nil || len(empty.Skills()) != 0 {
		t.Fatalf("empty catalog: %+v, %v", empty, err)
	}
}

func decodedSkill(t *testing.T, data json.RawMessage) skill.LoadResult {
	t.Helper()
	var result skill.LoadResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCatalogAllowsExternalPathsAndPreservesResolution(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	target := writeSkill(t, outside, "example", "EXTERNAL")
	if err := os.Mkdir(filepath.Join(dir, "real"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "example"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(dir, target)
	if err != nil {
		t.Fatal(err)
	}
	// The parent after link resolves in outside, not in dir.
	for _, name := range []string{target, relative, "link/../example/SKILL.md"} {
		catalog, err := skill.NewCatalog([]skill.Definition{{Name: "example", Description: "Example", Path: name}})
		if err != nil {
			t.Fatal(err)
		}
		if catalog.Skills()[0].Path != name {
			t.Fatal("path was rewritten")
		}
		got, err := catalog.LoadTool().Execute(skillContext(t, dir), json.RawMessage(`{"name":"example"}`))
		if err != nil || decodedSkill(t, got.Data).Instructions != "EXTERNAL" {
			t.Fatalf("%v: %v, %v", name, got, err)
		}
		wantDirectory := strings.TrimSuffix(name, string(filepath.Separator)+"SKILL.md")
		if directory := decodedSkill(t, got.Data).Directory; directory != wantDirectory {
			t.Fatalf("directory = %q, want raw resource base %q", directory, wantDirectory)
		}
	}
}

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

func TestDiscoverOptionalUsesExplicitWorkspaceRoot(t *testing.T) {
	project := t.TempDir()
	files, err := workspace.Open(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	ctx := t.Context()

	if skills, err := skill.DiscoverOptional(ctx, files, ".agents/skills"); err != nil || len(skills) != 0 {
		t.Fatalf("missing default directory: skills = %v, error = %v", skills, err)
	}
	if _, err := skill.Discover(ctx, files, ".agents/skills"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing explicit directory: %v", err)
	}

	root := filepath.Join(project, ".agents/skills")
	outside := t.TempDir()
	for _, path := range []string{filepath.Join(outside, "zulu"), filepath.Join(root, "alpha")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		body := "---\nname: " + filepath.Base(path) + "\ndescription: Skill fixture\n---\n"
		if err := os.WriteFile(filepath.Join(path, "SKILL.md"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "zulu"), filepath.Join(root, "zulu")); err != nil {
		t.Fatal(err)
	}
	skills, err := skill.DiscoverOptional(ctx, files, ".agents/skills")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(skills))
	for _, entry := range skills {
		names = append(names, entry.Name)
	}
	if !slices.Equal(names, []string{"alpha", "zulu"}) {
		t.Fatalf("project skills = %v, want [alpha zulu]", names)
	}
	if err := os.Symlink(filepath.Join(outside, "missing"), filepath.Join(root, "broken")); err != nil {
		t.Fatal(err)
	}
	if _, err := skill.DiscoverOptional(ctx, files, ".agents/skills"); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("dangling child is distinct from a missing default directory: %v", err)
	}
}

func TestToolSchemaContracts(t *testing.T) {
	tooltest.CheckSchemaContracts(t, "testdata/tool_schemas.json", skill.LoadSkill{})
}
