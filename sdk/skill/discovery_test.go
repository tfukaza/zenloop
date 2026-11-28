package skill_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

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
