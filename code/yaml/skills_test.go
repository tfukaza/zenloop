package yaml_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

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

func discoveredCatalog(ctx context.Context, files *workspace.FS, roots []string) (*skill.Catalog, error) {
	definitions, err := codeyaml.DiscoverSkills(ctx, files, roots)
	if err != nil {
		return nil, err
	}
	return skill.NewCatalog(definitions)
}

func TestProgressiveLoading(t *testing.T) {
	root := t.TempDir()
	path := writeSkill(t, root, "example", "---\nname: example\ndescription: |\n  Example skill with multiline YAML.\nallowed-tools: Read\nmetadata:\n  author: developer\n---\nUNLOADED_BODY")
	ctx := skillContext(t, root)
	catalog, err := discoveredCatalog(ctx, ctx.Files, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Skills()) != 1 || !strings.Contains(catalog.Skills()[0].Description, "Example skill") || strings.Contains(catalog.Skills()[0].Description, "UNLOADED_BODY") {
		t.Fatalf("catalog: %+v", catalog.Skills())
	}
	if err := os.WriteFile(path, []byte("---\nname: example\ndescription: Example\n---\nNEW_BODY"), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"example"}`))
	if err != nil || !strings.Contains(string(output.Data), "NEW_BODY") || !strings.Contains(string(output.Data), `"directory":"example"`) {
		t.Fatalf("load: %v %v", output, err)
	}
	if _, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"missing"}`)); err == nil {
		t.Fatal("unknown skill accepted")
	}
	items := catalog.Skills()
	items[0].Name = "changed"
	if catalog.Skills()[0].Name != "example" {
		t.Fatal("mutable catalog exposed")
	}
}

func TestDiscoveryErrors(t *testing.T) {
	for _, text := range []string{
		"no frontmatter",
		"---\nname: example\ndescription: missing end",
		"---\nname: other\ndescription: mismatch\n---\n",
		"---\nname: EXAMPLE\ndescription: bad name\n---\n",
		"---\nname: example\ndescription: ''\n---\n",
		"---\nname: example\nname: example\ndescription: duplicate YAML\n---\n",
	} {
		t.Run(text, func(t *testing.T) {
			root := t.TempDir()
			writeSkill(t, root, "example", text)
			ctx := skillContext(t, root)
			if _, err := discoveredCatalog(ctx, ctx.Files, []string{"."}); err == nil {
				t.Fatal("invalid skill accepted")
			}
		})
	}
	base := t.TempDir()
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	for _, root := range []string{a, b} {
		writeSkill(t, root, "same", "---\nname: same\ndescription: duplicate\n---\n")
	}
	ctx := skillContext(t, base)
	if _, err := discoveredCatalog(ctx, ctx.Files, []string{"a", "b"}); err == nil || !strings.Contains(err.Error(), "duplicate skill") {
		t.Fatalf("duplicates: %v", err)
	}
	if _, err := discoveredCatalog(ctx, ctx.Files, []string{"missing"}); err == nil {
		t.Fatal("missing explicit root accepted")
	}
	empty, err := discoveredCatalog(ctx, ctx.Files, nil)
	if err != nil || len(empty.Skills()) != 0 {
		t.Fatalf("empty catalog: %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := discoveredCatalog(canceled, ctx.Files, []string{"a"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled discovery: %v", err)
	}
}

func TestDiscoveryAllowsExternalRootsAndSkillFiles(t *testing.T) {
	for _, mode := range []string{"absolute root", "parent root", "escaping root symlink", "escaping skill file", "skill directory symlink"} {
		t.Run(mode, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			outsidePath := writeSkill(t, outside, "example", "---\nname: example\ndescription: Outside\n---\nPRIVATE")
			roots := []string{"."}
			switch mode {
			case "absolute root":
				roots = []string{outside}
			case "parent root":
				relative, err := filepath.Rel(dir, outside)
				if err != nil {
					t.Fatal(err)
				}
				roots = []string{relative}
			case "escaping root symlink":
				relative, err := filepath.Rel(dir, outside)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(relative, filepath.Join(dir, "skills")); err != nil {
					t.Fatal(err)
				}
				roots = []string{"skills"}
			case "skill directory symlink":
				if err := os.Symlink(filepath.Dir(outsidePath), filepath.Join(dir, "example")); err != nil {
					t.Fatal(err)
				}
			case "escaping skill file":
				if err := os.Mkdir(filepath.Join(dir, "example"), 0700); err != nil {
					t.Fatal(err)
				}
				target, err := filepath.Rel(filepath.Join(dir, "example"), outsidePath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(dir, "example", "SKILL.md")); err != nil {
					t.Fatal(err)
				}
			}
			ctx := skillContext(t, dir)
			catalog, err := discoveredCatalog(ctx, ctx.Files, roots)
			if err != nil {
				t.Fatal(err)
			}
			body, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"example"}`))
			if mode == "escaping skill file" {
				if err == nil {
					t.Fatal("escaping skill file accepted")
				}
				return
			}
			if err != nil || !strings.Contains(string(body.Data), "PRIVATE") {
				t.Fatalf("external load: %v, %v", body, err)
			}
		})
	}
}

func TestDiscoveryPreservesOSPathResolution(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, filepath.Join(dir, "skills"), "example", "---\nname: example\ndescription: Expected skill\n---\nEXPECTED")
	writeSkill(t, filepath.Join(dir, "real", "skills"), "decoy", "---\nname: decoy\ndescription: Different directory\n---\nDECOY")
	if err := os.MkdirAll(filepath.Join(dir, "real", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/nested", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	ctx := skillContext(t, dir)
	catalog, err := discoveredCatalog(ctx, ctx.Files, []string{"link/../skills"})
	if err != nil {
		t.Fatal(err)
	}
	items := catalog.Skills()
	if len(items) != 1 || items[0].Name != "decoy" || items[0].Path != "link/../skills/decoy/SKILL.md" {
		t.Fatalf("configured root lost OS resolution semantics: %+v", items)
	}
	got, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"decoy"}`))
	if err != nil || !strings.Contains(string(got.Data), `DECOY"`) {
		t.Fatalf("loading selected a different directory: %v, %v", got, err)
	}
}
