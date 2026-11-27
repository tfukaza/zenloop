package skill_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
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
