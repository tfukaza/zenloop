package workspace_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestScopedWorkspaceExcludesManagedSourcesAndAliases(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const allowed = ".agents/skills/yes/SKILL.md"
	const hidden = ".agents/skills/no/SKILL.md"
	write(allowed, "visible")
	write(hidden, "private")
	write(".zenloop/config.yaml", "secret")
	write("normal.md", "normal")
	if err := os.Symlink(hidden, filepath.Join(dir, "symbolic.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, hidden), filepath.Join(dir, "hard.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".agents/skills/no", filepath.Join(dir, "hop")); err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	view := files.Scoped(workspace.Scope{Revision: 1, Rules: []workspace.Rule{
		{Path: ".agents/skills", Tree: true, Container: true},
		{Path: ".agents/skills/yes", Tree: true, Read: true},
		{Path: ".zenloop/config.yaml"},
	}})
	for _, path := range []string{hidden, filepath.Join(dir, hidden), "symbolic.md", "hard.md", "hop/../yes/SKILL.md", ".zenloop/config.yaml", "absent"} {
		if got, err := view.ReadText(t.Context(), path, 0); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("read %s = %q, %v", path, got, err)
		}
	}
	if got, err := view.ReadText(t.Context(), allowed, 0); err != nil || got != "visible" {
		t.Fatalf("assigned read = %q, %v", got, err)
	}
	entries, err := view.ReadDir(".agents/skills")
	if err != nil || len(entries) != 1 || entries[0].Name() != "yes" {
		t.Fatalf("catalog listing = %v, %v", entries, err)
	}
	entries, err = view.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{".agents", ".zenloop", "normal.md"}) {
		t.Fatalf("root listing = %v", names)
	}
	for _, path := range []string{allowed, hidden, "hard.md", "symbolic.md", ".agents/skills/yes/new.md", ".zenloop/config.yaml"} {
		if _, err := view.WriteText(t.Context(), path, "changed"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("write %s = %v", path, err)
		}
		if _, err := view.UpdateText(t.Context(), path, 0, func(string) (string, error) { return "changed", nil }); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("edit %s = %v", path, err)
		}
	}
	if got, err := files.ReadText(t.Context(), hidden, 0); err != nil || got != "private" {
		t.Fatalf("trusted read = %q, %v", got, err)
	}
	if _, err := view.WriteText(t.Context(), "new.md", "created"); err != nil {
		t.Fatal(err)
	}
	if _, err := view.UpdateText(t.Context(), "normal.md", 0, func(string) (string, error) { return "edited", nil }); err != nil {
		t.Fatal(err)
	}
}
