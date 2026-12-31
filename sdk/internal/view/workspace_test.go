package view

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestWorkspaceViewRefreshesWhenWorkspaceRulesOrResourceVersionChanges(t *testing.T) {
	dir := t.TempDir()
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })

	const source = "agent.md"
	if err := os.WriteFile(filepath.Join(dir, source), []byte("instructions"), 0600); err != nil {
		t.Fatal(err)
	}
	var registry WorkspaceRegistry
	registry.Reserve(WorkspacePath{Path: source})
	readable := map[WorkspacePath]bool{{Path: source}: true}
	var view Workspace
	original := view.Files(files, &registry, readable, 1)
	if again := view.Files(files, &registry, readable, 1); again != original {
		t.Fatal("unchanged rules and resource version did not reuse the view")
	}
	if _, err := original.ReadText(t.Context(), source, 0); err != nil {
		t.Fatalf("source grant did not allow reading: %v", err)
	}

	registry.ReserveHost([]workspace.Rule{{Path: source}})
	restricted := view.Files(files, &registry, readable, 1)
	if restricted.Revision() == original.Revision() {
		t.Fatal("new host reservation reused the earlier view revision")
	}
	if _, err := restricted.ReadText(t.Context(), source, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("host reservation did not override source read access: %v", err)
	}

	refreshed := view.Files(files, &registry, readable, 2)
	if refreshed.Revision() == restricted.Revision() {
		t.Fatal("resource version change reused the earlier view revision")
	}

	other, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if scoped := view.Files(other, &registry, readable, 2); scoped.WorkingDir() != other.WorkingDir() {
		t.Fatalf("view points at the old workspace %q", scoped.WorkingDir())
	}
}
